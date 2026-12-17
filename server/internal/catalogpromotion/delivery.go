package catalogpromotion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/catalogpromotion/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/setupguides"
	delivery "github.com/speakeasy-api/gram/server/internal/thirdparty/catalogpromotion"
)

const (
	// DiscoveryRecordTimeout bounds one telemetry observation, including its database work.
	DiscoveryRecordTimeout = 10 * time.Second
	// DocsRecordTimeout bounds one documentation factory request.
	DocsRecordTimeout = 45 * time.Second
	// BatchTimeout bounds each global activity irrespective of fleet size.
	BatchTimeout = 3 * time.Minute
	// receiptTimeout bounds cleanup even when the activity has been canceled.
	receiptTimeout = 5 * time.Second
	// maxDocsFailures parks repeatedly failing requests for staff review.
	maxDocsFailures = 5
	// guideReviewRecheck is how long delivery waits before checking an open
	// guide pull request again. Guide reviews take days, so a daily check keeps
	// the status current without repeatedly listing pull requests.
	guideReviewRecheck = 24 * time.Hour
	// guideReviewStallAfter parks a request for staff once this long has
	// passed since delivery first saw the guide pull request it waits on
	// open (docs_review_since), not since the pull request was opened. Two
	// weeks covers a normal review, so anything longer has probably been
	// forgotten.
	guideReviewStallAfter = 14 * 24 * time.Hour
	// codeGuideReviewStalled is the persisted delivery error for a stalled guide pull request.
	codeGuideReviewStalled = "docs_guide_pr_stalled"
	// settleBudget bounds settling parked requests within one delivery batch.
	settleBudget = 30 * time.Second
)

// DiscoveryBatch reports bounded progress; per-source failures have durable receipts.
type DiscoveryBatch struct {
	// More indicates due sources remain for the same weekly sweep.
	More bool
	// Failures counts observations unavailable in this batch.
	Failures int
}

// Discover processes at most one bounded batch for executions started before the weekly schedule.
// Due sources left by the page limit or batch deadline wait for a subsequent scheduled run.
func (s *Service) Discover(ctx context.Context) error {
	batch, err := s.DiscoverBatch(ctx)
	if err != nil {
		return err
	}
	if batch.Failures > 0 {
		return fmt.Errorf("refresh promotion discovery: %d candidates unavailable", batch.Failures)
	}
	return nil
}

// DiscoverBatch advances durable attempt ordering before observing each source, so failures cannot block subsequent batches.
func (s *Service) DiscoverBatch(ctx context.Context) (DiscoveryBatch, error) {
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, BatchTimeout)
	defer cancel()
	q := repo.New(s.db)
	targets, err := q.DiscoveryTargets(ctx, repo.DiscoveryTargetsParams{Now: conv.ToPGTimestamptz(s.now()), ExcludedOrganizationID: constants.DemoOrganizationID})
	if err != nil {
		return DiscoveryBatch{}, fmt.Errorf("select promotion discovery batch: %w", err)
	}
	failed := 0
	for _, target := range targets {
		if ctx.Err() != nil {
			if parent.Err() != nil {
				return DiscoveryBatch{}, fmt.Errorf("promotion discovery canceled: %w", parent.Err())
			}
			break
		}
		recordCtx, recordCancel := context.WithTimeout(ctx, DiscoveryRecordTimeout)
		now := s.now()
		// Leave a day of headroom so processing time cannot skip the next weekly tick.
		row, claimErr := q.ClaimDiscovery(recordCtx, repo.ClaimDiscoveryParams{Now: conv.ToPGTimestamptz(now), NextAttemptAt: conv.ToPGTimestamptz(now.Add(6 * 24 * time.Hour)), OrganizationID: target.OrganizationID, ProjectID: target.ProjectID, McpServerID: target.McpServerID})
		if errors.Is(claimErr, pgx.ErrNoRows) {
			recordCancel()
			continue
		}
		if claimErr != nil {
			recordCancel()
			if ctx.Err() != nil && parent.Err() == nil {
				break
			}
			return DiscoveryBatch{}, fmt.Errorf("claim promotion discovery: %w", claimErr)
		}
		result, observeErr := s.GetCandidate(recordCtx, Target{OrganizationID: target.OrganizationID, ProjectID: target.ProjectID, MCPServerID: target.McpServerID})
		recordCancel()
		failureReason := discoveryFailureReason(observeErr, result.Reason)
		unavailable := failureReason == "telemetry_unavailable"
		saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), receiptTimeout)
		saveErr := q.FinishDiscovery(saveCtx, repo.FinishDiscoveryParams{Failed: unavailable, FailureReason: failureReason, ID: row.ID, AttemptedAt: conv.ToPGTimestamptz(now), ProjectID: row.ProjectID})
		saveCancel()
		if unavailable || saveErr != nil {
			failed++
		}
	}
	remainingCtx, remainingCancel := context.WithTimeout(parent, DiscoveryRecordTimeout)
	remaining, err := q.DiscoveryTargets(remainingCtx, repo.DiscoveryTargetsParams{Now: conv.ToPGTimestamptz(s.now()), ExcludedOrganizationID: constants.DemoOrganizationID})
	remainingCancel()
	if err != nil {
		return DiscoveryBatch{}, fmt.Errorf("check remaining promotion discovery: %w", err)
	}
	return DiscoveryBatch{More: len(remaining) > 0, Failures: failed}, nil
}

// Dispatch claims each due job before HTTP, then records its outcome independently
// of activity cancellation. Leases bound crash recovery and tokens fence late replies.
func (s *Service) Dispatch(ctx context.Context) error {
	if s.delivery == nil {
		return errors.New("documentation delivery dependency is unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, BatchTimeout)
	defer cancel()
	settleErr := s.settlePublishedGuides(ctx)
	hold := s.holdForIntake()
	rows, err := repo.New(s.db).PendingDeliveries(ctx, repo.PendingDeliveriesParams{Now: conv.ToPGTimestamptz(s.now()), HoldForIntake: hold})
	if err != nil {
		return fmt.Errorf("select promotion deliveries: %w", err)
	}
	failed := 0
	for _, row := range rows {
		if ctx.Err() != nil {
			return fmt.Errorf("promotion delivery canceled: %w", ctx.Err())
		}
		if err := s.deliver(ctx, row, hold); err != nil {
			failed++
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("promotion delivery canceled: %w", ctx.Err())
	}
	if failed > 0 {
		return errors.Join(settleErr, fmt.Errorf("dispatch catalogue promotion: %d requests need retry or attention", failed))
	}
	return settleErr
}

// settlePublishedGuides records an existing guide for requests parked at
// docs_not_configured once the embedded setup guide export ships a guide with
// the request's approved slug. That is the evidence and outcome delivery uses
// when it finds a published guide. It reads only the embedded export, so it
// files, retries and replays nothing. A guide missing from the export proves
// nothing, and an endpoint match is only a suggestion, so other requests stay
// parked for staff. The export comes from the default guide repository, so it
// is no evidence when delivery targets another one.
func (s *Service) settlePublishedGuides(ctx context.Context) error {
	target, ok := s.delivery.(guideRepository)
	if !ok || target.GuideRepository() != delivery.DefaultGitHubRepository {
		return nil
	}
	published := setupguides.List()
	slugs := make([]string, 0, len(published))
	for _, guide := range published {
		slugs = append(slugs, guide.Slug)
	}
	// Settlement gets a slice of the batch so ordinary delivery always runs.
	ctx, cancel := context.WithTimeout(ctx, settleBudget)
	defer cancel()
	q := repo.New(s.db)
	listCtx, listCancel := context.WithTimeout(ctx, receiptTimeout)
	rows, err := q.UnconfiguredDocs(listCtx, repo.UnconfiguredDocsParams{Now: conv.ToPGTimestamptz(s.now()), Slugs: slugs})
	listCancel()
	if err != nil {
		return fmt.Errorf("select unconfigured documentation requests: %w", err)
	}
	var errs []error
	for _, row := range rows {
		if ctx.Err() != nil {
			return errors.Join(append(errs, fmt.Errorf("settle published guides canceled: %w", ctx.Err()))...)
		}
		var public publicSnapshot
		if json.Unmarshal(row.PublicMetadata, &public) != nil {
			continue
		}
		guide, ok := setupguides.Lookup(public.DocsSlug)
		if !ok {
			continue
		}
		saveCtx, saveCancel := context.WithTimeout(ctx, receiptTimeout)
		_, err := q.SettleDocsWithPublishedGuide(saveCtx, repo.SettleDocsWithPublishedGuideParams{
			DocsUrl:      publishedGuideURL(guide.Slug),
			Now:          conv.ToPGTimestamptz(s.now()),
			ID:           row.ID,
			ProjectID:    row.ProjectID,
			DocsRevision: row.DocsRevision,
		})
		saveCancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("settle documentation request with published guide: %w", err))
		}
	}
	return errors.Join(errs...)
}

// guideRepository is implemented by delivery clients that name the repository
// they deliver guides to.
type guideRepository interface {
	GuideRepository() string
}

// publishedGuideURL links a guide in the embedded export, which always comes
// from the default setup guide repository, in the form delivery records.
func publishedGuideURL(slug string) string {
	return "https://github.com/" + delivery.DefaultGitHubRepository + "/tree/HEAD/guides/" + slug
}

// holdForIntake reports whether guide requests not yet started wait for
// their intake ticket, which hands the guide to the factory. Without a
// configured intake client no ticket is filed, so promotion keeps every guide.
func (s *Service) holdForIntake() bool {
	return s.intake != nil && s.intake.Configured()
}

func (s *Service) deliver(ctx context.Context, target repo.RegistryPromotionCandidate, hold bool) error {
	id := target.ID
	now := s.now()
	token := uuid.New()
	claimCtx, claimCancel := context.WithTimeout(ctx, receiptTimeout)
	row, err := repo.New(s.db).ClaimDocs(claimCtx, repo.ClaimDocsParams{Now: conv.ToPGTimestamptz(now), LeaseUntil: conv.ToPGTimestamptz(now.Add(DocsRecordTimeout + 30*time.Second)), LeaseToken: token, ID: id, ProjectID: target.ProjectID, HoldForIntake: hold})
	claimCancel()
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("claim documentation request: %w", err)
	}
	effectCtx, effectCancel := context.WithTimeout(ctx, s.effectTimeout)
	var public publicSnapshot
	var guide delivery.GuideResult
	var effectErr error
	if row.DocsFailures > maxDocsFailures {
		effectErr = errors.New("documentation retry attempts exhausted")
	} else if err := json.Unmarshal(row.PublicMetadata, &public); err != nil {
		effectErr = &delivery.DeliveryError{Kind: delivery.ErrorPermanent, RetryAfter: 0, Code: "invalid_metadata"}
	} else if effectCtx.Err() != nil {
		effectErr = effectCtx.Err()
	} else {
		guide, effectErr = s.delivery.EnsureGuide(effectCtx, delivery.Guide{Slug: public.DocsSlug, Name: public.Title, Description: public.Description, RemoteURL: public.URL, DocumentationURL: public.DocumentationURL, AuthMode: public.AuthMode, AuthDiscovery: public.AuthDiscovery})
	}
	effectCancel()
	if effectErr == nil {
		switch guide.Outcome {
		case delivery.OutcomeRequested, delivery.OutcomeExistingGuide, delivery.OutcomeGuideInReview:
		default:
			effectErr = &delivery.DeliveryError{Kind: delivery.ErrorPermanent, RetryAfter: 0, Code: "invalid_outcome"}
		}
	}
	var result repo.FinishDocsParams
	result.ID = id
	result.LeaseToken = token
	result.ProjectID = row.ProjectID
	stalled := false
	switch {
	case effectErr == nil && guide.Outcome == delivery.OutcomeGuideInReview:
		// Waiting on an open guide pull request is progress, not a failure: it
		// resets the failure count and keeps the request out of the queued state
		// so a later check can see the pull request merge or close.
		since := now
		if row.DocsReviewSince.Valid {
			since = row.DocsReviewSince.Time
		}
		result.DocsUrl = conv.ToPGText(guide.URL)
		result.DocsOutcome = conv.ToPGText(string(guide.Outcome))
		result.DocsReviewSince = conv.ToPGTimestamptz(since)
		if s.now().Sub(since) >= guideReviewStallAfter {
			stalled = true
			result.NeedsAttention = true
			result.DeliveryError = conv.ToPGText(codeGuideReviewStalled)
		} else {
			result.NextAttemptAt = conv.ToPGTimestamptz(s.now().Add(guideReviewRecheck))
		}
	case effectErr == nil:
		result.DocsUrl = conv.ToPGText(guide.URL)
		result.DocsQueuedAt = conv.ToPGTimestamptz(s.now())
		result.DocsOutcome = conv.ToPGText(string(guide.Outcome))
	default:
		// A transient failure while waiting on a guide pull request must not
		// restart the stall clock.
		result.DocsReviewSince = row.DocsReviewSince
		kind, retryAfter := delivery.Classify(effectErr)
		result.Failures = min(row.DocsFailures, maxDocsFailures)
		code := "docs_transient"
		switch kind {
		case delivery.ErrorConfiguration:
			result.NeedsAttention = true
			code = "docs_not_configured"
		case delivery.ErrorPermanent:
			result.NeedsAttention = true
			code = "docs_permanent"
		case delivery.ErrorTransient, delivery.ErrorUnknown:
			if result.Failures >= maxDocsFailures {
				result.NeedsAttention = true
				code = "docs_attempts_exhausted"
			}
		}
		if !result.NeedsAttention || retryAfter > 0 {
			delay := time.Hour
			for i := int32(1); i < result.Failures; i++ {
				delay = min(delay*2, 24*time.Hour)
			}
			delay = max(delay, retryAfter)
			result.NextAttemptAt = conv.ToPGTimestamptz(s.now().Add(delay))
		}
		result.DeliveryError = conv.ToPGText(code)
	}
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), receiptTimeout)
	defer saveCancel()
	written, err := repo.New(s.db).FinishDocs(saveCtx, result)
	if err != nil {
		return fmt.Errorf("persist documentation outcome: %w", err)
	}
	if written == 0 {
		return ErrStale
	}
	if effectErr != nil || stalled {
		return errors.New("documentation request needs retry or attention")
	}
	return nil
}

// Status returns aggregate job health; LastDiscoveryAt records an attempted observation.
func (s *Service) Status(ctx context.Context) (JobStatus, error) {
	row, err := repo.New(s.db).JobStatus(ctx)
	if err != nil {
		return JobStatus{}, fmt.Errorf("read catalogue promotion job status: %w", err)
	}
	return JobStatus{PendingDocs: row.PendingDocs, NeedsAttention: row.NeedsAttention, OldestPendingAt: row.OldestPendingAt.Time, GuideInReview: row.GuideInReview, LastDiscoveryAt: row.LastDiscoveryAt.Time, DiscoveryFailures: row.DiscoveryFailures, PendingIntake: row.PendingIntake, IntakeNeedsAttention: row.IntakeNeedsAttention}, nil
}

// Source edits and deletion are expected races, not telemetry outages.
func discoveryFailureReason(err error, reason string) string {
	if errors.Is(err, ErrStale) || errors.Is(err, ErrNotFound) {
		return "source_changed"
	}
	if err != nil || reason == "telemetry_unavailable" {
		return "telemetry_unavailable"
	}
	return ""
}
