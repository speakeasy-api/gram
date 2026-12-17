// Keepalive re-check: idle grants with no refresh token are presented to their upstream on a slow cadence (AIM-261).

package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

const (
	// DefaultRemoteSessionRecheckInterval is how long an idle grant goes between re-checks unless configured otherwise.
	DefaultRemoteSessionRecheckInterval = 24 * time.Hour

	// RemoteSessionRecheckProbeBudgetCap bounds one re-check end to end; it must stay under the server's probe drain timeout.
	RemoteSessionRecheckProbeBudgetCap = 18 * time.Second

	// RemoteSessionRecheckLeaseReleaseBudget bounds cleanup after in-flight probes drain.
	// The server drain must cover both budgets, plus bookkeeping headroom.
	RemoteSessionRecheckLeaseReleaseBudget = time.Second

	// remoteSessionRecheckTick is how often one replica looks for due grants; the jitter keeps a fleet from claiming together.
	remoteSessionRecheckTick       = 5 * time.Minute
	remoteSessionRecheckTickJitter = 2 * time.Minute

	// remoteSessionRecheckBatch bounds one claim; a pass claims again while batches come back full and the budget holds.
	remoteSessionRecheckBatch = int32(20)

	// remoteSessionRecheckSlots bounds the probes one replica runs at once.
	remoteSessionRecheckSlots = 2

	// remoteSessionRecheckPassBudget stops a pass claiming more before the next tick would.
	remoteSessionRecheckPassBudget = 3 * time.Minute

	// remoteSessionRecheckPlacementBudget is what one re-check may spend on the re-read and endpoint resolution before the probe's own timeout.
	remoteSessionRecheckPlacementBudget = 3 * time.Second
)

// remoteSessionRecheckHostRate caps probes per issuer host fleet-wide (the limiter is Redis-shared), so one provider is never swept in a burst.
// A Redis outage fails open, bounded by the two slots per replica and the DB claim lease.
var remoteSessionRecheckHostRate = ratelimit.PerMinute(10)

// recheckOutcome is what one claimed row did with its claim.
type recheckOutcome int

const (
	recheckSkipped recheckOutcome = iota
	recheckProbed
	recheckRateLimited
)

// remoteSessionRecheck runs the sweep on the server process: the probe needs endpoint
// routing and the proxy builders, and no worker-to-server credential exists to call it remotely.
type remoteSessionRecheck struct {
	// interval is the re-check cadence; zero or negative disables the sweep.
	interval time.Duration
	batch    int32
	// policy decides whether members' grants stay due without a live MCP sign-in.
	policy remotesessions.BackgroundRefreshPolicySource
	// limiter paces probes per issuer host; nil without Redis.
	limiter      *ratelimit.Limiter
	limiterStore ratelimit.Store
	slots        chan struct{}
	// mu guards closed and every wg.Add, so a probe is never admitted after the drain has started.
	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
	stop   chan struct{}
}

func newRemoteSessionRecheck(interval time.Duration, policy remotesessions.BackgroundRefreshPolicySource, redisClient *redis.Client, meterProvider metric.MeterProvider) *remoteSessionRecheck {
	if policy == nil {
		policy = remotesessions.BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	}
	var limiter *ratelimit.Limiter
	var store ratelimit.Store
	if redisClient != nil {
		store = ratelimit.NewRedisStore(redisClient)
		limiter = ratelimit.New(store, "remote_session_recheck_host", remoteSessionRecheckHostRate, ratelimit.WithMetrics(meterProvider))
	}
	return &remoteSessionRecheck{
		interval:     interval,
		batch:        remoteSessionRecheckBatch,
		policy:       policy,
		limiter:      limiter,
		limiterStore: store,
		slots:        make(chan struct{}, remoteSessionRecheckSlots),
		mu:           sync.Mutex{},
		closed:       false,
		wg:           sync.WaitGroup{},
		stop:         make(chan struct{}),
	}
}

// probeBudget is what one re-check may take end to end, capped under the drain timeout.
func (r *remoteSessionRecheck) probeBudget(validationTimeout time.Duration) time.Duration {
	return min(remoteSessionRecheckPlacementBudget+validationTimeout, RemoteSessionRecheckProbeBudgetCap)
}

// sleepUnlessStopped waits d; false when ctx ended first.
func sleepUnlessStopped(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// admit registers fn under the drain; false once shutdown has started.
func (r *remoteSessionRecheck) admit(fn func()) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.wg.Go(fn)
	return true
}

// shutdown stops the loop and waits for the pass and probes in flight, or ctx.
func (r *remoteSessionRecheck) shutdown(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.stop)
	}
	r.mu.Unlock()
	drained := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(drained)
	}()
	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err() //nolint:wrapcheck // the caller names the drain
	}
}

// StartRemoteSessionRecheck runs the keepalive re-check loop until Shutdown or
// ctx ends. The first pass waits a random fraction of a tick so replicas that
// boot together do not sweep together. A non-positive interval disables it.
func (s *Service) StartRemoteSessionRecheck(ctx context.Context) {
	r := s.remoteSessionRecheck
	logger := s.logger.With(attr.SlogComponent("remote_session_recheck"))
	if r.interval <= 0 {
		logger.InfoContext(ctx, "outbound session re-check disabled by configuration")
		return
	}
	admitted := r.admit(func() {
		loopCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			select {
			case <-r.stop:
				cancel()
			case <-loopCtx.Done():
			}
		}()
		wait := randomDuration(remoteSessionRecheckTick)
		for sleepUnlessStopped(loopCtx, wait) {
			checked, err := s.SweepRemoteSessionRechecks(loopCtx)
			if err != nil && loopCtx.Err() == nil {
				logger.ErrorContext(loopCtx, "outbound session re-check pass failed", attr.SlogError(err))
			}
			if checked > 0 {
				logger.InfoContext(loopCtx, "outbound session re-check pass finished", attr.SlogRemoteSessionRecheckCount(checked))
			}
			wait = remoteSessionRecheckTick - remoteSessionRecheckTickJitter + randomDuration(2*remoteSessionRecheckTickJitter)
		}
	})
	if !admitted {
		logger.InfoContext(ctx, "outbound session re-check not started: shutting down")
	}
}

func randomDuration(limit time.Duration) time.Duration {
	if limit <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(limit))) // #nosec G404 -- sweep jitter is not security-sensitive
}

// SweepRemoteSessionRechecks runs one pass: claim due grants in batches and
// probe each under the slot cap, until a batch comes back short, the pass
// budget runs out, or the loop is stopped. A rate-limited issuer host is left
// for the next tick while the pass goes on with every other host. Returns how
// many grants were actually probed.
func (s *Service) SweepRemoteSessionRechecks(ctx context.Context) (int, error) {
	r := s.remoteSessionRecheck
	logger := s.logger.With(attr.SlogComponent("remote_session_recheck"))
	startedAt := time.Now()
	var probed atomic.Int32
	limited := &limitedIssuerHosts{mu: sync.Mutex{}, hosts: map[string]struct{}{}}
	for {
		now := time.Now()
		// One policy per claimed batch: the probes and the release of unprobed
		// leases apply the rule the claim did, and no flag read runs inside a
		// probe or cleanup budget.
		policy := r.policy.Current(ctx)
		rows, err := remotesessions_repo.New(s.db).ClaimDueRemoteSessionRecheckCandidates(ctx, remotesessions_repo.ClaimDueRemoteSessionRecheckCandidatesParams{
			NowTs:         conv.ToPGTimestamptz(now),
			RecheckCutoff: conv.ToPGTimestamptz(now.Add(-r.interval)),
			// A claimed row that was skipped or left inconclusive comes back well before it is due again.
			AttemptCutoff:           conv.ToPGTimestamptz(now.Add(-remotesessions.RecheckLease(r.interval))),
			ExcludedHosts:           limited.list(),
			LimitValue:              r.batch,
			MemberRefreshRolloutAt:  policy.RolloutAtParam(),
			MemberRefreshIdleCutoff: policy.IdleCutoffParam(now),
		})
		if err != nil {
			return int(probed.Load()), fmt.Errorf("claim due outbound session re-check candidates: %w", err)
		}
		var wg sync.WaitGroup
		for i, row := range rows {
			if !r.acquireSlot(ctx) {
				wg.Wait()
				s.releaseRemoteSessionRecheckLeases(ctx, logger, rows[i:], policy)
				return int(probed.Load()), nil
			}
			// Claimed beside a row that just exhausted its host: give the lease back rather than burn it on a refusal.
			if limited.has(issuerHost(row.IssuerUrl)) {
				<-r.slots
				s.releaseRemoteSessionRecheckLeases(ctx, logger, rows[i:i+1], policy)
				continue
			}
			wg.Go(func() {
				defer func() { <-r.slots }()
				switch s.recheckRemoteSession(ctx, logger, row, policy) {
				case recheckProbed:
					probed.Add(1)
				case recheckRateLimited:
					limited.add(issuerHost(row.IssuerUrl))
				case recheckSkipped:
				}
			})
		}
		wg.Wait()
		if len(rows) < int(r.batch) || time.Since(startedAt) >= remoteSessionRecheckPassBudget || ctx.Err() != nil {
			return int(probed.Load()), nil
		}
	}
}

// limitedIssuerHosts is the set of issuer hosts one pass found rate limited; later claims skip their rows.
type limitedIssuerHosts struct {
	mu    sync.Mutex
	hosts map[string]struct{}
}

func (l *limitedIssuerHosts) add(host string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hosts[host] = struct{}{}
}

func (l *limitedIssuerHosts) has(host string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.hosts[host]
	return ok
}

// list is never nil: a NULL array would exclude every row.
func (l *limitedIssuerHosts) list() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.hosts))
	for host := range l.hosts {
		out = append(out, host)
	}
	return out
}

// acquireSlot never starts a detached probe if cancellation won while waiting.
func (r *remoteSessionRecheck) acquireSlot(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case r.slots <- struct{}{}:
		if ctx.Err() != nil {
			<-r.slots
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

// releaseRemoteSessionRecheckLeases clears the claim on rows a cancelled pass never probed, best effort under its own short budget.
func (s *Service) releaseRemoteSessionRecheckLeases(ctx context.Context, logger *slog.Logger, rows []remotesessions_repo.ClaimDueRemoteSessionRecheckCandidatesRow, policy remotesessions.BackgroundRefreshPolicy) {
	detached, cancel := context.WithTimeout(trace.ContextWithSpanContext(context.Background(), trace.SpanContextFromContext(ctx)), RemoteSessionRecheckLeaseReleaseBudget)
	defer cancel()
	for _, row := range rows {
		releasedAt := time.Now()
		if _, err := remotesessions_repo.New(s.db).ClearRemoteSessionRecheckLease(detached, remotesessions_repo.ClearRemoteSessionRecheckLeaseParams{
			ID:              row.ID,
			OrganizationIds: row.OrganizationIds,
			ClaimedAt:       row.ClaimedAt,
			NowTs:           conv.ToPGTimestamptz(releasedAt),
			// Same eligibility as the claim, except that the member rule's
			// inactivity window may have closed since: an unused lease is
			// still released.
			MemberRefreshRolloutAt:  policy.RolloutAtParam(),
			MemberRefreshIdleCutoff: policy.LeaseReleaseIdleCutoffParam(),
		}); err != nil {
			logger.WarnContext(detached, "release unprobed outbound session re-check lease", attr.SlogRemoteSessionID(row.ID.String()), attr.SlogError(err))
			return
		}
	}
}

// recheckRemoteSession re-reads one claimed grant, places it on an endpoint it
// still serves, and runs the probe. Every refusal is logged and leaves the
// row for the next attempt window; nothing here writes a rejection.
func (s *Service) recheckRemoteSession(ctx context.Context, logger *slog.Logger, row remotesessions_repo.ClaimDueRemoteSessionRecheckCandidatesRow, policy remotesessions.BackgroundRefreshPolicy) (outcome recheckOutcome) {
	logger = logger.With(attr.SlogRemoteSessionID(row.ID.String()), attr.SlogOAuthIssuer(row.IssuerUrl))
	detached := trace.ContextWithSpanContext(context.Background(), trace.SpanContextFromContext(ctx))
	ctx, cancel := context.WithTimeout(detached, s.remoteSessionRecheck.probeBudget(s.metaRuntime.ValidationTimeout))
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			outcome = recheckSkipped
			logger.ErrorContext(ctx, "outbound session re-check panicked", attr.SlogError(fmt.Errorf("%v", recovered)))
		}
	}()

	now := time.Now()
	candidate, err := remotesessions_repo.New(s.db).GetDueRemoteSessionRecheckCandidate(ctx, remotesessions_repo.GetDueRemoteSessionRecheckCandidateParams{
		ID:              row.ID,
		NowTs:           conv.ToPGTimestamptz(now),
		RecheckCutoff:   conv.ToPGTimestamptz(now.Add(-s.remoteSessionRecheck.interval)),
		OrganizationIds: row.OrganizationIds,
		// Same eligibility as the claim.
		MemberRefreshRolloutAt:  policy.RolloutAtParam(),
		MemberRefreshIdleCutoff: policy.IdleCutoffParam(now),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.InfoContext(ctx, "outbound session re-check skipped: no longer due")
		return recheckSkipped
	case err != nil:
		logger.ErrorContext(ctx, "reload outbound session for re-check", attr.SlogError(err))
		return recheckSkipped
	}
	sess := candidate.RemoteSession
	logger = logger.With(attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()))

	q := remotesessions_repo.New(s.db)
	placementParams := remotesessions_repo.GetRemoteSessionRecheckEndpointsParams{
		ID: sess.ID, UserSessionIssuerID: sess.UserSessionIssuerID, UpdatedAt: sess.UpdatedAt, GrantGeneration: sess.GrantGeneration,
		OrganizationIds: row.OrganizationIds, NowTs: conv.ToPGTimestamptz(now),
		MemberRefreshRolloutAt:  policy.RolloutAtParam(),
		MemberRefreshIdleCutoff: policy.IdleCutoffParam(now),
	}
	placements, err := q.GetRemoteSessionRecheckEndpoints(ctx, placementParams)
	if err != nil {
		logger.ErrorContext(ctx, "find endpoint for outbound session re-check", attr.SlogError(err))
		return recheckSkipped
	}
	for _, placement := range placements {
		logger := logger.With(attr.SlogOrganizationID(placement.OrganizationID))
		ref, endpoint := s.placeRemoteSessionRecheck(ctx, logger, placement.OrganizationID, placement)
		if endpoint == nil || endpoint.OrganizationID != placement.OrganizationID || (!placement.OrganizationGateway && endpoint.ProjectID != placement.ReachProjectID) {
			logger.InfoContext(ctx, "outbound session re-check skipped: no endpoint serves this grant")
			continue
		}
		subject := sess.SubjectUrn
		// A synthetic first-party state: the probe reads only the subject, the id it keys its session on, and the endpoint.
		state := AuthnChallengeState{CodeReconnect: nil, WorkloadReconnect: nil, FederatedBinding: nil, DelegationRetryUsed: false,
			Browser:                  nil,
			Federation:               nil,
			ID:                       "keepalive:" + sess.ID.String(),
			FlowID:                   "",
			UserSessionIssuerID:      endpoint.UserSessionIssuerID,
			AuthorizerUserID:         "",
			AuthorizerImpersonated:   nil,
			SignInID:                 nil,
			FreshLoginForced:         false,
			AccountSwitches:          0,
			AgentAuthorizationTarget: nil,
			Endpoint:                 ref,
			ClientID:                 "",
			RedirectURI:              "",
			State:                    "",
			CodeChallenge:            "",
			CodeChallengeMethod:      "",
			CSRFToken:                "",
			Subject:                  &subject,
			CreatedAt:                now,
			FirstParty:               true,
			BindingRefreshAttemptID:  "",
			ReauthenticateClientID:   uuid.Nil,
			AutoConnectDone:          false,
			FocusServer:              "",
		}
		hosted, probeErr := s.recheckHostedRemoteSession(ctx, logger, endpoint, state, sess, row.OrganizationIds, policy)
		if probeErr != nil && !errors.Is(probeErr, pgx.ErrNoRows) && !errors.Is(probeErr, errRemoteSessionUnroutable) && !errors.Is(probeErr, remotesessions.ErrRemoteSessionMisconfigured) && !errors.Is(probeErr, errRemoteSessionRecheckRateLimited) && !errors.Is(probeErr, errRemoteSessionVerdictNotRecorded) && !errors.Is(probeErr, errHostedValidationPlacementChanged) {
			logger.ErrorContext(ctx, "check exact hosted placement for outbound session re-check", attr.SlogError(probeErr))
			continue
		}
		if !hosted && probeErr == nil {
			clients, err := s.remoteChallengeMgr.ListAuthClientRegistrations(ctx, placement.ReachProjectID, placement.OrganizationID, []uuid.UUID{sess.RemoteSessionClientID})
			if err != nil || len(clients) != 1 || clients[0].CredentialOwner != remotesessions.CredentialOwnerSubject {
				if err != nil {
					logger.ErrorContext(ctx, "load registration for outbound session re-check", attr.SlogError(err))
				}
				continue
			}
			client := clients[0]
			entry, err := s.remoteChallengeMgr.OpenRecheckToken(ctx, sess)
			if err != nil {
				logger.InfoContext(ctx, "outbound session re-check skipped: exact grant is unusable", attr.SlogError(err))
				return recheckSkipped
			}
			tokens := map[uuid.UUID]remotesessions.UpstreamToken{client.RemoteSessionIssuerID: entry}
			memberTokens := func(context.Context, metaMember) (map[uuid.UUID]remotesessions.UpstreamToken, error) {
				return tokens, nil
			}
			scope := recheckMemberScope{projectID: placement.ReachProjectID, typedOffer: placement.TypedOffer, serverID: placement.ServerID, registrationID: sess.RemoteSessionClientID}
			probeCtx, target, err := s.resolveValidationTarget(ctx, logger, endpoint, state, client, tokens, memberTokens, &scope)
			if err != nil {
				logger.InfoContext(ctx, "outbound session re-check endpoint cannot present this grant", attr.SlogError(err))
				continue
			}
			// Recheck exact generation and the placement's live reach after target
			// authorization and immediately before the grant can go to the wire.
			recheckedAt := time.Now()
			placementParams.NowTs = conv.ToPGTimestamptz(recheckedAt)
			placementParams.MemberRefreshIdleCutoff = policy.IdleCutoffParam(recheckedAt)
			current, err := q.GetRemoteSessionRecheckEndpoints(ctx, placementParams)
			if err != nil {
				logger.ErrorContext(ctx, "revalidate outbound session re-check placement", attr.SlogError(err))
				return recheckSkipped
			}
			if !slices.Contains(current, placement) {
				continue
			}
			probeErr = s.runRemoteSessionProbe(ctx, probeCtx, logger, mcpconnectionattempts.FromRequest(nil), endpoint, state, client, entry, placement.ReachProjectID, target, remotesessionmetrics.ValidationTriggerKeepalive)
		}
		switch {
		case errors.Is(probeErr, errRemoteSessionRecheckRateLimited):
			// Stay inside this probe's budget; a detached cleanup would extend the shutdown drain.
			releasedAt := time.Now()
			if _, err := remotesessions_repo.New(s.db).ClearRemoteSessionRecheckLease(ctx, remotesessions_repo.ClearRemoteSessionRecheckLeaseParams{
				ID:              row.ID,
				OrganizationIds: row.OrganizationIds,
				ClaimedAt:       row.ClaimedAt,
				NowTs:           conv.ToPGTimestamptz(releasedAt),
				// Same eligibility as the claim, except the member rule's inactivity window.
				MemberRefreshRolloutAt:  policy.RolloutAtParam(),
				MemberRefreshIdleCutoff: policy.LeaseReleaseIdleCutoffParam(),
			}); err != nil {
				logger.ErrorContext(ctx, "release outbound session re-check lease", attr.SlogError(err))
			}
			return recheckRateLimited
		case errors.Is(probeErr, errRemoteSessionVerdictNotRecorded):
			logger.InfoContext(ctx, "outbound session re-check did not record a verdict", attr.SlogError(probeErr))
			return recheckProbed
		case probeErr != nil:
			// Nothing was dialled or written: this endpoint cannot route, reach, or authorize the grant; a sibling may. The claim lease paces the retry.
			logger.InfoContext(ctx, "outbound session re-check endpoint cannot present this grant", attr.SlogError(probeErr))
			continue
		}
		return recheckProbed
	}
	return recheckSkipped
}

// recheckHostedRemoteSession uses the pinned, non-refreshable grant the
// worker claimed, not the browser inventory or the token resolver (which
// could refresh a newly replaced grant). Enrichment opens that exact row.
func (s *Service) recheckHostedRemoteSession(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, sess remotesessions_repo.RemoteSession, organizationIDs []string, policy remotesessions.BackgroundRefreshPolicy) (bool, error) {
	placement, err := s.hostedValidationPlacement(ctx, logger, endpoint, state, sess.RemoteSessionClientID, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
	if err != nil {
		return false, err
	}
	if placement.serverID == uuid.Nil || sess.Resource.String != "" {
		// A qualified grant may still reach a proxied member on this gateway,
		// but must not be presented through a hosted assignment.
		if isDirectHostedValidation(endpoint) {
			return true, errRemoteSessionUnroutable
		}
		return false, nil
	}
	clients, err := s.hostedSignInClients(ctx, endpoint.OrganizationID, placement.projectID, placement.serverID)
	if err != nil {
		return true, err
	}
	if len(clients) != 1 || clients[0].ID != sess.RemoteSessionClientID || clients[0].CredentialOwner != remotesessions.CredentialOwnerSubject {
		return true, errRemoteSessionUnroutable
	}
	client := clients[0]
	now := time.Now()
	q := remotesessions_repo.New(s.db)
	current, err := q.GetDueRemoteSessionRecheckCandidate(ctx, remotesessions_repo.GetDueRemoteSessionRecheckCandidateParams{
		ID: sess.ID, NowTs: conv.ToPGTimestamptz(now), RecheckCutoff: conv.ToPGTimestamptz(now.Add(-s.remoteSessionRecheck.interval)), OrganizationIds: organizationIDs,
		MemberRefreshRolloutAt:  policy.RolloutAtParam(),
		MemberRefreshIdleCutoff: policy.IdleCutoffParam(now),
	})
	if err != nil {
		return true, fmt.Errorf("revalidate claimed hosted grant: %w", err)
	}
	if current.RemoteSession.GrantGeneration != sess.GrantGeneration || !current.RemoteSession.UpdatedAt.Time.Equal(sess.UpdatedAt.Time) {
		return true, errRemoteSessionUnroutable
	}
	grant, err := q.GetTenantUserRemoteSessionForClient(ctx, remotesessions_repo.GetTenantUserRemoteSessionForClientParams{
		ProjectID: placement.projectID, OrganizationID: endpoint.OrganizationID, SubjectUrn: sess.SubjectUrn, RemoteSessionClientID: sess.RemoteSessionClientID,
	})
	if err != nil {
		return true, fmt.Errorf("revalidate hosted grant tenant: %w", err)
	}
	if grant.ID != sess.ID || grant.GrantGeneration != sess.GrantGeneration || !grant.UpdatedAt.Time.Equal(sess.UpdatedAt.Time) || grant.Resource.String != "" {
		return true, errRemoteSessionUnroutable
	}
	ref := remotesessions.RemoteSessionRef{
		ID: sess.ID, Subject: sess.SubjectUrn, ClientID: sess.RemoteSessionClientID, UpdatedAt: sess.UpdatedAt.Time,
		ProjectID: placement.projectID, OrganizationID: endpoint.OrganizationID,
	}
	if err := s.admitRemoteSessionRecheck(ctx, logger, client.IssuerURL); err != nil {
		return true, err
	}
	return true, s.verifyHostedRemoteSession(ctx, logger, mcpconnectionattempts.FromRequest(nil), endpoint, state, client, placement, ref, remotesessionmetrics.ValidationTriggerKeepalive)
}

// placeRemoteSessionRecheck resolves one endpoint the runtime still serves, trying the private surface when the public one is policy-refused.
func (s *Service) placeRemoteSessionRecheck(ctx context.Context, logger *slog.Logger, organizationID string, placement remotesessions_repo.GetRemoteSessionRecheckEndpointsRow) (EndpointRef, *ResolvedMcpEndpoint) {
	// The runtime resolver re-applies visibility, network access and the issuer gate from the ref, as the callback does.
	var publicAuthority networkingress.Authority
	ref := EndpointRef{
		CustomDomainID:  placement.CustomDomainID,
		Authority:       publicAuthority,
		BaseURL:         "",
		McpServerID:     placement.McpServerID,
		MetaMcpServerID: placement.MetaMcpServerID,
		IsPublic:        nil,
		ToolsetID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		McpSlug:         placement.Slug,
		RouteBase:       mcproute.MCP,

		SharedAuthorizationServer: false,
		UseAuthenticationHost:     nil,
	}
	if placement.OrganizationGateway {
		// Addressed by organization slug; the synthetic id is what the
		// resolver checks the ref against.
		ref.RouteBase = mcproute.OrganizationGateway
		ref.MetaMcpServerID = uuid.NullUUID{UUID: orggateway.GatewayID(organizationID), Valid: true}
	}
	endpoint, err := s.loadResolvedMcpEndpointByRef(ctx, ref)
	if errors.Is(err, mcpendpoints.ErrPolicyDenied) {
		// A private-only endpoint refuses the public surface; present it through the organization's own.
		ref.Authority = networkingress.Authority{
			Surface:          requestorigin.SurfacePrivateNetwork,
			BaseURL:          "",
			OrganizationID:   organizationID,
			NetworkIngressID: uuid.Nil,
			NamespaceKind:    "",
			CustomDomainID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		}
		endpoint, err = s.loadResolvedMcpEndpointByRef(ctx, ref)
	}
	if err != nil {
		logger.InfoContext(ctx, "outbound session re-check endpoint not resolved", attr.SlogError(err))
		return EndpointRef{}, nil //nolint:exhaustruct_v5 // no placement
	}
	return ref, endpoint
}

// errRemoteSessionRecheckRateLimited is a pre-probe refusal: the caller releases the lease.
var errRemoteSessionRecheckRateLimited = errors.New("outbound session re-check issuer host rate limited")

func (s *Service) admitRemoteSessionRecheck(ctx context.Context, logger *slog.Logger, issuerURL string) error {
	if s.remoteSessionRecheck.limiter == nil {
		return nil
	}
	res, err := s.remoteSessionRecheck.limiter.Allow(ctx, issuerHost(issuerURL))
	if err != nil {
		logger.WarnContext(ctx, "outbound session re-check limiter unavailable; allowing", attr.SlogError(err))
		return nil
	}
	if !res.Allowed {
		return errRemoteSessionRecheckRateLimited
	}
	return nil
}

// issuerHost keys the per-host limiter; an unparseable issuer shares one bucket.
func issuerHost(issuerURL string) string {
	parsed, err := url.Parse(issuerURL)
	if err != nil || parsed.Host == "" {
		return "unknown"
	}
	return strings.ToLower(parsed.Host)
}
