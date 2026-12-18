package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	repo "github.com/speakeasy-api/gram/server/internal/background/activities/repo"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usage"
)

const (
	meterOpenRouterCreditsAlertsSent   = "gram.openrouter.credits_alerts_sent"
	meterOpenRouterCreditsAlertsFailed = "gram.openrouter.credits_alerts_failed"

	// openRouterCreditsAlertRetryTTL is the reservation length while a
	// threshold's email has not been delivered yet. It is taken before any
	// recipient resolution, so it doubles as a retry backoff (a failed or
	// skipped send is reattempted only after it expires, not every 5-minute
	// tick) and as a crash bound (a worker killed between reserving and
	// sending delays the alert by at most this long instead of suppressing it
	// for the rest of the month).
	openRouterCreditsAlertRetryTTL = time.Hour
	// The pre-send recipient claim must expire before the org-level retry
	// reservation. If a worker crashes after claiming but before sending, the
	// next org retry must see the recipient as eligible instead of treating the
	// unfinished claim as a completed delivery.
	openRouterCreditsAlertRecipientRetryTTL = openRouterCreditsAlertRetryTTL / 2

	// openRouterCreditsAlertGrace extends a delivered threshold's reservation
	// past the calendar-month boundary. OpenRouter resets monthly usage at
	// month start but the first post-rollover polls can still report the old
	// month's usage; without the grace the fresh month would immediately
	// re-send the same threshold.
	openRouterCreditsAlertGrace = 48 * time.Hour
)

// highestCrossedOpenRouterCreditsThreshold returns the highest warning
// threshold that credit usage has crossed, as a percentage of the monthly cap:
// 50, 75, 90, then 100 (exhausted). Returns 0 while usage sits below the lowest
// threshold. Unlike the TUM alerts there is no beyond-100 continuation — once
// the cap is hit the key is exhausted and one notice is enough.
func highestCrossedOpenRouterCreditsThreshold(used float64, limit int64) int {
	if limit <= 0 {
		return 0
	}
	pct := int64(used / float64(limit) * 100)
	return int(highestCrossedAlertThreshold(pct, false))
}

// openRouterCreditsAlertConfig describes how one OpenRouter key type is
// alerted on. Adding threshold warnings for a new key type means adding an
// entry to openRouterCreditsAlertConfigs (plus a registered email template);
// candidate selection, dedup, backoff, and recipient resolution are all
// key-type agnostic.
type openRouterCreditsAlertConfig struct {
	// template builds the email for a crossed threshold of this key.
	template func(orgName string, thresholdPercent string, exhausted bool) email.Template
}

// openRouterCreditsAlertConfigs enumerates the key types that produce
// threshold warning emails.
var openRouterCreditsAlertConfigs = map[openrouter.KeyType]openRouterCreditsAlertConfig{
	openrouter.KeyTypeChat: {
		template: func(orgName string, thresholdPercent string, exhausted bool) email.Template {
			return email.OpenRouterChatCreditsThreshold{
				OrganizationName: orgName,
				ThresholdPercent: thresholdPercent,
				Exhausted:        exhausted,
			}
		},
	},
	openrouter.KeyTypeInternal: {
		template: func(orgName string, thresholdPercent string, exhausted bool) email.Template {
			return email.OpenRouterInternalCreditsThreshold{
				OrganizationName: orgName,
				ThresholdPercent: thresholdPercent,
				Exhausted:        exhausted,
			}
		},
	},
}

// MaybeSendOpenRouterCreditsAlerts emails an organization's billing alert
// contact when a platform-managed OpenRouter key crosses a monthly credit
// threshold (50/75/90/100%). It consumes the same per-org metrics the credits
// workflow already collected, so no extra upstream polling happens.
//
// Each key type carries its own email template — the 'chat' key's exhaustion
// 402s the customer's chat surfaces, while the 'internal' key's exhaustion
// pauses platform-side analysis (risk judges, titles, resolutions, memory) —
// and thresholds dedup independently per (org, key type). Disabled orgs and
// enterprise orgs without a configured billing alert email are filtered out
// at the SQL layer; PAYG orgs fall back to their effective administrators.
type MaybeSendOpenRouterCreditsAlerts struct {
	logger       *slog.Logger
	db           *pgxpool.Pool
	repo         *repo.Queries
	auditRepo    *auditrepo.Queries
	cache        cache.Cache
	emails       *email.Service
	alertsSent   metric.Int64Counter
	alertsFailed metric.Int64Counter
}

func NewMaybeSendOpenRouterCreditsAlerts(
	logger *slog.Logger,
	db *pgxpool.Pool,
	cacheAdapter cache.Cache,
	emails *email.Service,
	meterProvider metric.MeterProvider,
) *MaybeSendOpenRouterCreditsAlerts {
	ctx := context.Background()
	componentLogger := logger.With(attr.SlogComponent("openrouter_credits_alerts"))

	meter := meterProvider.Meter("github.com/speakeasy-api/gram/server/internal/background/activities/openrouter_credits_alerts")

	sent, err := meter.Int64Counter(
		meterOpenRouterCreditsAlertsSent,
		metric.WithDescription("OpenRouter credit threshold warning emails delivered."),
		metric.WithUnit("{email}"),
	)
	if err != nil {
		componentLogger.ErrorContext(ctx, "create metric",
			attr.SlogMetricName(meterOpenRouterCreditsAlertsSent), attr.SlogError(err))
	}

	failed, err := meter.Int64Counter(
		meterOpenRouterCreditsAlertsFailed,
		metric.WithDescription("OpenRouter credit threshold alert failures (recipient lookup or email send)."),
		metric.WithUnit("{failure}"),
	)
	if err != nil {
		componentLogger.ErrorContext(ctx, "create metric",
			attr.SlogMetricName(meterOpenRouterCreditsAlertsFailed), attr.SlogError(err))
	}

	return &MaybeSendOpenRouterCreditsAlerts{
		logger:       componentLogger,
		db:           db,
		repo:         repo.New(db),
		auditRepo:    auditrepo.New(db),
		cache:        cacheAdapter,
		emails:       emails,
		alertsSent:   sent,
		alertsFailed: failed,
	}
}

// openRouterCreditsAlertGenerationKey stores the explicit cap-change operation
// that owns the current alert ladder. Reconciliation never writes this key, so
// upstream/local limit flaps cannot re-arm alerts.
func openRouterCreditsAlertGenerationKey(orgID string, keyType openrouter.KeyType) string {
	return fmt.Sprintf("openrouter-credits-alert-generation:%s:%s", orgID, keyType)
}

// openRouterCreditsAlertKey is the Redis dedup key for one org's crossed
// threshold. The calendar month and the credit limit are deliberately NOT part
// of the key: monthly re-arming comes from the reservation's TTL expiring
// shortly after the cycle ends (see openRouterCreditsAlertGrace), and keying on
// the limit would let reconciliation flaps mint duplicate alerts. A successful
// explicit cap change rotates generation instead. The empty-generation shape
// is the legacy key, preserving reservations that predate generation tracking.
func openRouterCreditsAlertKey(orgID string, keyType openrouter.KeyType, threshold int, generation string) string {
	key := fmt.Sprintf("openrouter-credits-alert:%s:%s:%d", orgID, keyType, threshold)
	if generation != "" {
		key += ":" + generation
	}
	return key
}

// openRouterCreditsAlertCycle uses the collection month, never the delivery
// clock or Redis grace period, for provider idempotency and occurrence identity.
func openRouterCreditsAlertCycle(observedAt time.Time) string {
	return observedAt.UTC().Format("2006-01")
}

func openRouterCreditsAlertRecipientKey(idempotencyKey string) string {
	return "openrouter-credits-alert-recipient:" + idempotencyKey
}

// openRouterCreditsAlertCandidate is one (org, key type) pair that crossed a
// threshold this tick and holds a fresh dedup reservation.
type openRouterCreditsAlertCandidate struct {
	orgID                   string
	keyType                 openrouter.KeyType
	threshold               int
	generation              string
	generationAware         bool
	creditLimit             int64
	queuedAt                time.Time
	observedAt              time.Time
	suppressedAtObservation bool
}

type openRouterCreditsAlertGeneration struct {
	OperationID    string `json:"operation_id"`
	MonthlyCredits int64  `json:"monthly_credits"`
}

var errOpenRouterCreditsAlertGenerationChanged = errors.New("openrouter credits alert generation changed")

func (a *MaybeSendOpenRouterCreditsAlerts) readGeneration(
	ctx context.Context,
	orgID string,
	keyType openrouter.KeyType,
	restoreCache bool,
) (openRouterCreditsAlertGeneration, error) {
	var generation openRouterCreditsAlertGeneration
	err := a.cache.Get(ctx, openRouterCreditsAlertGenerationKey(orgID, keyType), &generation)
	// Before recording, Redis is only an optimization. A failed read must
	// still identify the durable cap generation, just like an evicted entry.
	if errors.Is(err, redisCache.ErrCacheMiss) || (err != nil && !restoreCache) {
		queries := a.auditRepo
		if db := email.Connection(ctx); db != nil {
			queries = auditrepo.New(db)
		}
		latest, err := queries.GetLatestOpenRouterSpendCapAuditOperation(ctx, auditrepo.GetLatestOpenRouterSpendCapAuditOperationParams{
			OrganizationID: orgID,
			SubjectID:      urn.NewOpenRouterAPIKey(orgID, string(keyType)).ID,
		})
		if err != nil {
			return openRouterCreditsAlertGeneration{OperationID: "", MonthlyCredits: 0}, fmt.Errorf("read durable OpenRouter credits alert generation: %w", err)
		}
		generation := openRouterCreditsAlertGeneration{
			OperationID:    latest.OperationID,
			MonthlyCredits: latest.MonthlyCredits,
		}
		if restoreCache {
			now := time.Now().UTC()
			_, cycleEnd := usage.CurrentBillingCycle(now, 1)
			if err := a.cache.Set(ctx, openRouterCreditsAlertGenerationKey(orgID, keyType), generation, cycleEnd.Sub(now)+openRouterCreditsAlertGrace); err != nil {
				return openRouterCreditsAlertGeneration{OperationID: "", MonthlyCredits: 0}, fmt.Errorf("restore OpenRouter credits alert generation cache: %w", err)
			}
		}
		return generation, nil
	}
	if err != nil {
		return openRouterCreditsAlertGeneration{OperationID: "", MonthlyCredits: 0}, fmt.Errorf("read OpenRouter credits alert generation: %w", err)
	}
	return generation, nil
}

func (a *MaybeSendOpenRouterCreditsAlerts) Do(ctx context.Context, metrics []OpenRouterCreditsMetric) error {
	now := time.Now().UTC()
	var failures []error
	// A failed target must not leave a reservation that hides its next retry.
	abandon := func(c openRouterCreditsAlertCandidate, err error) {
		// Deleted organizations are terminal skips, not retryable policy failures.
		if errors.Is(err, pgx.ErrNoRows) {
			err = nil
		}
		if err != nil {
			a.recordFailure(ctx, c.orgID, c.keyType)
		}
		if combined := errors.Join(err, a.releaseAlertReservation(ctx, c)); combined != nil {
			failures = append(failures, combined)
		}
	}
	// Collapse the tick's metrics down to the (org, key type) pairs that have
	// crossed a threshold on an alertable key. Everything below the lowest
	// threshold, every unconfigured key type, and every unprovisioned
	// (zero-limit) key drops out here.
	candidates := make([]openRouterCreditsAlertCandidate, 0, len(metrics))
	for _, m := range metrics {
		if !validCreditsObservation(m.ObservedAt, now) {
			a.recordFailure(ctx, m.OrganizationID, openrouter.KeyType(m.KeyType))
			continue
		}
		keyType := openrouter.KeyType(m.KeyType)
		if _, ok := openRouterCreditsAlertConfigs[keyType]; !ok {
			continue
		}
		threshold := highestCrossedOpenRouterCreditsThreshold(m.CreditsUsed, m.CreditLimit)
		if threshold == 0 {
			continue
		}

		generationAware := m.AccountType == string(billing.TierPayg)
		generation := openRouterCreditsAlertGeneration{OperationID: "", MonthlyCredits: 0}
		if generationAware {
			loadedGeneration, err := a.readGeneration(ctx, m.OrganizationID, keyType, false)
			if err != nil {
				a.logger.ErrorContext(ctx, "read openrouter credits alert generation",
					attr.SlogOrganizationID(m.OrganizationID), attr.SlogOpenRouterKeyType(string(keyType)), attr.SlogError(err))
				a.recordFailure(ctx, m.OrganizationID, keyType)
				continue
			}
			generation = loadedGeneration
		}
		candidates = append(candidates, openRouterCreditsAlertCandidate{
			orgID:                   m.OrganizationID,
			keyType:                 keyType,
			threshold:               threshold,
			generation:              generation.OperationID,
			generationAware:         generationAware,
			creditLimit:             m.CreditLimit,
			queuedAt:                time.Time{},
			observedAt:              m.ObservedAt,
			suppressedAtObservation: m.EmailSuppressed,
		})
	}
	if len(candidates) == 0 {
		return errors.Join(failures...)
	}

	// A reservation controls delivery, not whether an observed suppression is
	// durable. Never release or extend a reservation owned by a different poll.
	pending := make([]openRouterCreditsAlertCandidate, 0, len(candidates))
	for _, c := range candidates {
		won, err := a.cache.Add(ctx, openRouterCreditsAlertKey(c.orgID, c.keyType, c.threshold, c.generation), openRouterCreditsAlertRetryTTL)
		if err != nil {
			a.logger.ErrorContext(ctx, "failed to reserve openrouter credits alert",
				attr.SlogOrganizationID(c.orgID), attr.SlogOpenRouterKeyType(string(c.keyType)), attr.SlogError(err))
		}
		if err != nil || !won {
			if persistErr := a.retainUnreservedSuppression(ctx, c); persistErr != nil {
				a.recordFailure(ctx, c.orgID, c.keyType)
				failures = append(failures, persistErr)
			}
			continue
		}
		// Preserve the first observation across poll retries, including failures
		// before recipient resolution. A suppression cutoff must not be bypassed
		// by a later poll's wall clock.
		c.queuedAt, err = a.alertQueuedAt(ctx, c)
		if errors.Is(err, errOpenRouterCreditsAlertGenerationChanged) {
			abandon(c, nil)
			continue
		}
		if errors.Is(err, email.ErrSuppressed) {
			tmpl := openRouterCreditsAlertConfigs[c.keyType].template("", strconv.Itoa(c.threshold), c.threshold >= 100)
			email.LogSuppressed(ctx, a.logger, c.orgID, tmpl, err)
			if err := a.retireAlert(ctx, c, now); err != nil {
				abandon(c, err)
				continue
			}
			continue
		}
		if err != nil {
			abandon(c, err)
			continue
		}
		if err := a.checkAlertEligibility(ctx, c); err != nil {
			if errors.Is(err, email.ErrSuppressed) {
				if err := a.retireAlert(ctx, c, now); err != nil {
					abandon(c, err)
					continue
				}
				continue
			}
			abandon(c, err)
			continue
		}
		pending = append(pending, c)
	}
	if len(pending) == 0 {
		return errors.Join(failures...)
	}

	// Resolve billing routing metadata in one round-trip. Ineligible orgs keep
	// their reservations, so they are re-checked once per reservation TTL
	// rather than every tick.
	orgIDSet := make(map[string]struct{}, len(pending))
	orgIDs := make([]string, 0, len(pending))
	for _, c := range pending {
		if _, ok := orgIDSet[c.orgID]; !ok {
			orgIDSet[c.orgID] = struct{}{}
			orgIDs = append(orgIDs, c.orgID)
		}
	}
	recipients, err := a.repo.GetOpenRouterCreditsAlertRecipients(ctx, orgIDs)
	if err != nil {
		a.recordFailure(ctx, "", "")
		failures = append(failures, fmt.Errorf("get openrouter credits alert recipients: %w", err))
		for _, c := range pending {
			abandon(c, nil)
		}
		return errors.Join(failures...)
	}

	eligible := make(map[string]repo.GetOpenRouterCreditsAlertRecipientsRow, len(recipients))
	for _, r := range recipients {
		eligible[r.OrganizationID] = r
	}
	type resolvedAudience struct {
		recipients []string
		err        error
	}
	audiences := make(map[string]resolvedAudience, len(eligible))
	for _, c := range pending {
		logger := a.logger.With(
			attr.SlogOrganizationID(c.orgID),
			attr.SlogOpenRouterKeyType(string(c.keyType)),
			attr.SlogValueInt(c.threshold),
		)
		r, ok := eligible[c.orgID]
		if !ok {
			// A deletion after occurrence admission must not leave a phantom claim.
			if err := a.checkAlertEligibility(ctx, c); err != nil {
				if errors.Is(err, email.ErrSuppressed) {
					if retireErr := a.retireAlert(ctx, c, now); retireErr != nil {
						abandon(c, retireErr)
					}
				} else {
					abandon(c, err)
				}
				continue
			}
			// Naturally rate-limited to once per reservation TTL.
			logger.InfoContext(ctx, "skipping openrouter credits alert without eligible recipient")
			continue
		}

		audience, resolved := audiences[c.orgID]
		if !resolved {
			configuredEmail := conv.FromPGText[string](r.AlertEmail)
			audience.recipients, audience.err = resolveBillingNotificationRecipients(ctx, a.db, c.orgID, r.GramAccountType, configuredEmail)
			audiences[c.orgID] = audience
		}
		// Resolution can take remote work; suppression wins over its errors.
		if err := a.checkAlertEligibility(ctx, c); err != nil {
			if errors.Is(err, email.ErrSuppressed) {
				if err := a.retireAlert(ctx, c, now); err != nil {
					abandon(c, err)
					continue
				}
				continue
			}
			abandon(c, err)
			continue
		}
		if len(audience.recipients) == 0 {
			if audience.err != nil {
				logger.ErrorContext(ctx, "failed to resolve openrouter credits alert recipients", attr.SlogError(audience.err))
				abandon(c, audience.err)
			} else {
				logger.InfoContext(ctx, "skipping openrouter credits alert without eligible recipient")
			}
			continue
		}

		deliveryStarted := false
		retirementFailed := false
		deliver := func(ctx context.Context, queries *repo.Queries) error {
			if c.generationAware {
				if err := a.validateAlertGeneration(ctx, queries, c, true); err != nil {
					return err
				}
			}

			deliveryErrors := []error{audience.err}
			for _, recipient := range audience.recipients {
				deliveryStarted = true
				if err := a.sendOne(ctx, c, r.OrganizationName, recipient, now); err != nil {
					if errors.Is(err, email.ErrSuppressed) {
						err := a.retireAlert(ctx, c, now)
						retirementFailed = err != nil
						return err
					}
					deliveryErrors = append(deliveryErrors, err)
				}
			}
			if err := errors.Join(deliveryErrors...); err != nil {
				return err
			}

			// Finalize the org-level reservation only after the full audience has
			// accepted the send. Provider idempotency keys make a partial retry safe.
			_, cycleEnd := usage.CurrentBillingCycle(now, 1)
			ttl := cycleEnd.Sub(now) + openRouterCreditsAlertGrace
			expireCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := a.cache.Expire(expireCtx, openRouterCreditsAlertKey(c.orgID, c.keyType, c.threshold, c.generation), ttl); err != nil {
				logger.ErrorContext(expireCtx, "failed to extend openrouter credits alert reservation", attr.SlogError(err))
			}
			// A generation must outlive every reservation created beneath it. If it
			// expired first, the next poll would fall back to the legacy namespace
			// and could resend the same threshold during the current cycle.
			if c.generation != "" {
				if err := a.cache.Expire(expireCtx, openRouterCreditsAlertGenerationKey(c.orgID, c.keyType), ttl); err != nil {
					logger.ErrorContext(expireCtx, "failed to extend openrouter credits alert generation", attr.SlogError(err))
				}
			}
			return nil
		}

		var deliveryErr error
		if c.generationAware {
			deliveryErr = withOpenRouterKeyBillingConnectionLock(ctx, a.logger, a.db, c.orgID, c.keyType, func(conn *pgxpool.Conn, queries *repo.Queries) error {
				return deliver(email.WithConnection(ctx, conn), queries)
			})
		} else {
			deliveryErr = deliver(ctx, nil)
		}
		if errors.Is(deliveryErr, errOpenRouterCreditsAlertGenerationChanged) {
			logger.InfoContext(ctx, "skipping stale OpenRouter credits alert generation")
			abandon(c, nil)
			continue
		}
		if deliveryErr != nil {
			if !deliveryStarted || retirementFailed || errors.Is(deliveryErr, pgx.ErrNoRows) {
				abandon(c, deliveryErr)
				continue
			}
			logger.ErrorContext(ctx, "failed to deliver openrouter credits alert audience", attr.SlogError(deliveryErr))
			a.recordFailure(ctx, c.orgID, c.keyType)
			continue
		}
	}

	return errors.Join(failures...)
}

// sendOne dispatches one recipient's threshold alert. The caller holds the
// org-level reservation and only finalizes it after every recipient succeeds.
// Its recipient-specific provider key makes partial audience retries safe.
func (a *MaybeSendOpenRouterCreditsAlerts) sendOne(
	ctx context.Context,
	c openRouterCreditsAlertCandidate,
	orgName string,
	recipient string,
	now time.Time,
) error {
	logger := a.logger.With(attr.SlogOrganizationID(c.orgID), attr.SlogOpenRouterKeyType(string(c.keyType)))

	tmpl := openRouterCreditsAlertConfigs[c.keyType].template(
		conv.Default(orgName, "your organization"),
		strconv.Itoa(c.threshold),
		c.threshold >= 100,
	)
	idempotencyParts := []string{"openrouter-credits-alert", c.orgID, string(c.keyType), strconv.Itoa(c.threshold), openRouterCreditsAlertCycle(c.observedAt)}
	if c.generation != "" {
		idempotencyParts = append(idempotencyParts, c.generation)
	}
	idempotencyKey := recipientEmailIdempotencyKey(recipient, idempotencyParts...)
	recipientKey := openRouterCreditsAlertRecipientKey(idempotencyKey)
	won, err := a.cache.Add(ctx, recipientKey, openRouterCreditsAlertRecipientRetryTTL)
	if err != nil {
		return fmt.Errorf("reserve openrouter credits alert recipient: %w", err)
	}
	if !won {
		return nil
	}

	sendErr := a.emails.SendIdempotentForOrganization(email.WithQueuedAt(ctx, c.queuedAt), c.orgID, recipient, idempotencyKey, tmpl)
	suppressed := errors.Is(sendErr, email.ErrSuppressed)
	if err := sendErr; err != nil && !suppressed {
		sendErr := fmt.Errorf("send openrouter credits alert: %w", err)
		if deleteErr := a.cache.Delete(ctx, recipientKey); deleteErr != nil {
			return errors.Join(sendErr, fmt.Errorf("release openrouter credits alert recipient: %w", deleteErr))
		}
		return sendErr
	}

	_, cycleEnd := usage.CurrentBillingCycle(now, 1)
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	err = a.cache.Expire(persistCtx, recipientKey, cycleEnd.Sub(now)+openRouterCreditsAlertGrace)
	cancel()
	if err != nil {
		return fmt.Errorf("persist openrouter credits alert recipient delivery: %w", err)
	}

	if suppressed {
		return email.ErrSuppressed
	}
	if a.alertsSent != nil {
		a.alertsSent.Add(ctx, 1, metric.WithAttributes(
			attr.OrganizationID(c.orgID),
			attr.OpenRouterKeyType(string(c.keyType)),
		))
	}
	logger.InfoContext(ctx, "sent openrouter credits alert", attr.SlogValueInt(c.threshold))
	return nil
}

// recordFailure bumps the failure counter that stands in for workflow-level
// failure signal: the credits workflow deliberately swallows alert errors so
// metrics collection never fails on account of alerting, which would otherwise
// leave persistent alert breakage invisible to monitoring.
func (a *MaybeSendOpenRouterCreditsAlerts) recordFailure(ctx context.Context, orgID string, keyType openrouter.KeyType) {
	if a.alertsFailed == nil {
		return
	}
	attrs := []attribute.KeyValue{}
	if orgID != "" {
		attrs = append(attrs, attr.OrganizationID(orgID))
	}
	if keyType != "" {
		attrs = append(attrs, attr.OpenRouterKeyType(string(keyType)))
	}
	a.alertsFailed.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// retainUnreservedSuppression handles an unavailable cache or a reservation
// left by a previous poll (including the previous billing month's grace key).
// Keep healthy duplicates out of the ledger and never dispatch without a claim.
func (a *MaybeSendOpenRouterCreditsAlerts) retainUnreservedSuppression(ctx context.Context, c openRouterCreditsAlertCandidate) error {
	tmpl := openRouterCreditsAlertConfigs[c.keyType].template("", strconv.Itoa(c.threshold), c.threshold >= 100)
	if !c.suppressedAtObservation {
		err := email.NewDatabaseEligibility(a.db).Check(ctx, c.orgID, tmpl, c.observedAt)
		if err == nil || errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if !errors.Is(err, email.ErrSuppressed) {
			return fmt.Errorf("check unreserved credit alert: %w", err)
		}
		c.suppressedAtObservation = true
	}
	// Reuse the locked cap check and sticky SQL decision without writing Redis.
	_, err := a.alertQueuedAt(ctx, c)
	switch {
	case errors.Is(err, email.ErrSuppressed):
		email.LogSuppressed(ctx, a.logger, c.orgID, tmpl, err)
		return nil
	case errors.Is(err, errOpenRouterCreditsAlertGenerationChanged), errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("retain unreserved credit alert suppression: %w", err)
	default:
		return nil
	}
}

// validateAlertGeneration runs under the billing lock both before recording
// an occurrence and before delivery. A stale metric must not consume a later
// cap's threshold even when suppression prevents reaching the delivery check.
func (a *MaybeSendOpenRouterCreditsAlerts) validateAlertGeneration(ctx context.Context, queries *repo.Queries, c openRouterCreditsAlertCandidate, restoreCache bool) error {
	generation, err := a.readGeneration(ctx, c.orgID, c.keyType, restoreCache)
	if err != nil {
		return err
	}
	if generation.OperationID != c.generation {
		return errOpenRouterCreditsAlertGenerationChanged
	}
	if generation.OperationID != "" && generation.MonthlyCredits != c.creditLimit {
		currentLimit, err := queries.GetOpenRouterInferenceKeyLimit(ctx, repo.GetOpenRouterInferenceKeyLimitParams{
			OrganizationID: c.orgID,
			KeyType:        string(c.keyType),
		})
		if err != nil {
			return fmt.Errorf("read current OpenRouter inference cap: %w", err)
		}
		if currentLimit != c.creditLimit {
			return errOpenRouterCreditsAlertGenerationChanged
		}

		if !restoreCache {
			return nil
		}
		generation.MonthlyCredits = currentLimit
		now := time.Now().UTC()
		_, cycleEnd := usage.CurrentBillingCycle(now, 1)
		if err := a.cache.Set(ctx, openRouterCreditsAlertGenerationKey(c.orgID, c.keyType), generation, cycleEnd.Sub(now)+openRouterCreditsAlertGrace); err != nil {
			return fmt.Errorf("rebase OpenRouter credits alert generation: %w", err)
		}
	}
	return nil
}

func (a *MaybeSendOpenRouterCreditsAlerts) alertQueuedAt(ctx context.Context, c openRouterCreditsAlertCandidate) (time.Time, error) {
	record := func(ctx context.Context) (time.Time, error) {
		return email.NewDatabaseEligibility(a.db).RecordObservedOccurrence(ctx, c.orgID, openRouterCreditsAlertOccurrenceKey(c, c.observedAt), c.observedAt, c.suppressedAtObservation)
	}
	if !c.generationAware {
		return record(ctx)
	}
	var queuedAt time.Time
	err := withOpenRouterKeyBillingConnectionLock(ctx, a.logger, a.db, c.orgID, c.keyType, func(conn *pgxpool.Conn, queries *repo.Queries) error {
		lockedCtx := email.WithConnection(ctx, conn)
		if err := a.validateAlertGeneration(lockedCtx, queries, c, false); err != nil {
			return err
		}
		var err error
		queuedAt, err = record(lockedCtx)
		return err
	})
	return queuedAt, err
}

// A monthly threshold is a new occurrence even when its cap generation is unchanged.
// Redis reservations can delay polling through rollover grace, but do not define
// durable occurrence identity or make an old same-month threshold fresh again.
func openRouterCreditsAlertOccurrenceKey(c openRouterCreditsAlertCandidate, now time.Time) string {
	return openRouterCreditsAlertKey(c.orgID, c.keyType, c.threshold, c.generation) + ":billing-month:" + now.UTC().Format("2006-01")
}

func (a *MaybeSendOpenRouterCreditsAlerts) checkAlertEligibility(ctx context.Context, c openRouterCreditsAlertCandidate) error {
	tmpl := openRouterCreditsAlertConfigs[c.keyType].template("", strconv.Itoa(c.threshold), c.threshold >= 100)
	err := email.NewDatabaseEligibility(a.db).Check(ctx, c.orgID, tmpl, c.queuedAt)
	email.LogSuppressed(ctx, a.logger, c.orgID, tmpl, err)
	if err != nil {
		return fmt.Errorf("check credits alert eligibility: %w", err)
	}
	return nil
}

// retireAlert consumes the organization occurrence irrespective of its audience.
// It does not record successful delivery or mutate customer routing preferences.
func (a *MaybeSendOpenRouterCreditsAlerts) retireAlert(ctx context.Context, c openRouterCreditsAlertCandidate, now time.Time) error {
	if err := email.NewDatabaseEligibility(a.db).SuppressOccurrence(ctx, c.orgID, openRouterCreditsAlertOccurrenceKey(c, c.observedAt)); err != nil {
		return fmt.Errorf("persist suppressed credits alert occurrence: %w", err)
	}
	_, cycleEnd := usage.CurrentBillingCycle(now, 1)
	ttl := cycleEnd.Sub(now) + openRouterCreditsAlertGrace
	if err := a.cache.Set(ctx, openRouterCreditsAlertKey(c.orgID, c.keyType, c.threshold, c.generation), true, ttl); err != nil {
		return fmt.Errorf("retire suppressed credits alert: %w", err)
	}
	if c.generation != "" {
		if err := a.cache.Expire(ctx, openRouterCreditsAlertGenerationKey(c.orgID, c.keyType), ttl); err != nil {
			return fmt.Errorf("retain suppressed credits alert generation: %w", err)
		}
	}
	return nil
}

// validCreditsObservation refuses legacy payloads and prior-month replays rather
// than turning old usage into a fresh threshold occurrence after rollover.
func validCreditsObservation(observedAt, now time.Time) bool {
	return !observedAt.IsZero() && !observedAt.After(now) && observedAt.UTC().Format("2006-01") == now.UTC().Format("2006-01")
}

// Cleanup survives caller cancellation, but never waits indefinitely on Redis.
func (a *MaybeSendOpenRouterCreditsAlerts) releaseAlertReservation(ctx context.Context, c openRouterCreditsAlertCandidate) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := a.cache.Delete(cleanupCtx, openRouterCreditsAlertKey(c.orgID, c.keyType, c.threshold, c.generation)); err != nil {
		return fmt.Errorf("release abandoned credits alert reservation: %w", err)
	}
	return nil
}
