package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const remoteSessionRefreshKeepalive = 24 * time.Hour

type ClaimDueRemoteSessionRefreshCandidatesInput struct {
	Limit int32
}

type RemoteSessionRefreshCandidate struct {
	SessionID      uuid.UUID
	OrganizationID string
	ProviderKey    string
	// MemberRefreshRolloutAt is the member refresh policy the candidate was
	// claimed under; nil when the member rule was off.
	MemberRefreshRolloutAt *time.Time
}

type RefreshRemoteSessionInput struct {
	SessionID      uuid.UUID
	OrganizationID string
	// MemberRefreshRolloutAt carries the claim's member refresh policy, so the
	// refresh applies the rule the claim did even if the flag changed since.
	// Nil, including from workflows started before it existed, keeps the
	// member rule off.
	MemberRefreshRolloutAt *time.Time
}

// memberRefreshRolloutAt records policy on a claimed candidate.
func memberRefreshRolloutAt(policy remotesessions.BackgroundRefreshPolicy) *time.Time {
	if !policy.Enabled() {
		return nil
	}
	rolloutAt := policy.RolloutAt
	return &rolloutAt
}

// claimedPolicy is the member refresh policy a candidate was claimed under.
func claimedPolicy(rolloutAt *time.Time) remotesessions.BackgroundRefreshPolicy {
	if rolloutAt == nil {
		return remotesessions.BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	}
	return remotesessions.BackgroundRefreshPolicy{RolloutAt: *rolloutAt}
}

type RefreshRemoteSessionResult struct {
	RateLimited bool
}

type RemoteSessionRefresh struct {
	logger    *slog.Logger
	db        *pgxpool.Pool
	refresher *remotesessions.RefreshService
	policy    remotesessions.BackgroundRefreshPolicySource
}

func NewRemoteSessionRefresh(logger *slog.Logger, db *pgxpool.Pool, refresher *remotesessions.RefreshService, policy remotesessions.BackgroundRefreshPolicySource) *RemoteSessionRefresh {
	if policy == nil {
		policy = remotesessions.BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	}
	return &RemoteSessionRefresh{
		logger:    logger.With(attr.SlogComponent("remote-session-refresh")),
		db:        db,
		refresher: refresher,
		policy:    policy,
	}
}

func (r *RemoteSessionRefresh) ClaimDueCandidates(
	ctx context.Context,
	input ClaimDueRemoteSessionRefreshCandidatesInput,
) ([]RemoteSessionRefreshCandidate, error) {
	now := time.Now()
	policy := r.policy.Current(ctx)
	rows, err := remotesessions_repo.New(r.db).ClaimDueRemoteSessionRefreshCandidates(
		ctx,
		remotesessions_repo.ClaimDueRemoteSessionRefreshCandidatesParams{
			NowTs:                   conv.ToPGTimestamptz(now),
			KeepaliveCutoff:         conv.ToPGTimestamptz(now.Add(-remoteSessionRefreshKeepalive)),
			AttemptCutoff:           conv.ToPGTimestamptz(now.Add(-remoteSessionRefreshKeepalive)),
			LimitValue:              input.Limit,
			MemberRefreshRolloutAt:  policy.RolloutAtParam(),
			MemberRefreshIdleCutoff: policy.IdleCutoffParam(now),
		},
	)
	if err != nil {
		return nil, fmt.Errorf("claim due remote session refresh candidates: %w", err)
	}

	candidates := make([]RemoteSessionRefreshCandidate, 0, len(rows))
	for _, row := range rows {
		candidates = append(candidates, RemoteSessionRefreshCandidate{
			SessionID:              row.ID,
			OrganizationID:         row.OrganizationID,
			ProviderKey:            remoteSessionRefreshProviderKey(row.TokenEndpoint),
			MemberRefreshRolloutAt: memberRefreshRolloutAt(policy),
		})
	}
	return candidates, nil
}

func remoteSessionRefreshProviderKey(endpoint pgtype.Text) string {
	if !endpoint.Valid || endpoint.String == "" {
		return ""
	}

	parsed, err := url.Parse(endpoint.String)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Scheme + "://" + parsed.Host)
}

// Do re-checks that a claimed session is still due immediately before using
// its refresh grant. Post-attempt failures become outcomes rather than
// Temporal errors because retrying an ambiguous token POST can replay a
// rotating refresh token.
func (r *RemoteSessionRefresh) Do(ctx context.Context, input RefreshRemoteSessionInput) (RefreshRemoteSessionResult, error) {
	logger := r.logger.With(
		attr.SlogSessionID(input.SessionID.String()),
		attr.SlogOrganizationID(input.OrganizationID),
	)
	now := time.Now()
	// The claim's policy, not the flag's current value: a claim stamps the
	// grant's attempt time, so a refresh that applied a newer, narrower policy
	// could skip the grant and leave it unclaimable until the next window.
	policy := claimedPolicy(input.MemberRefreshRolloutAt)
	q := remotesessions_repo.New(r.db)
	params := remotesessions_repo.GetDueRemoteSessionRefreshCandidateParams{
		ID:                      input.SessionID,
		OrganizationID:          input.OrganizationID,
		NowTs:                   conv.ToPGTimestamptz(now),
		KeepaliveCutoff:         conv.ToPGTimestamptz(now.Add(-remoteSessionRefreshKeepalive)),
		MemberRefreshRolloutAt:  policy.RolloutAtParam(),
		MemberRefreshIdleCutoff: policy.IdleCutoffParam(now),
	}
	candidate, err := q.GetDueRemoteSessionRefreshCandidate(ctx, params)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return RefreshRemoteSessionResult{RateLimited: false}, nil
	case err != nil:
		return RefreshRemoteSessionResult{}, fmt.Errorf("load due remote session refresh candidate: %w", err)
	}
	sess := candidate.RemoteSession

	scope := mcpconnectionattempts.ProviderSessionScope(input.OrganizationID, candidate.ClientProjectID.UUID, mcpconnectionattempts.AppBackground)
	var eligibilityReadErr error
	attribution := remotesessions.RefreshIn(scope).WithScheduledEligibility(func(ctx context.Context, locked remotesessions_repo.RemoteSession) (remotesessions.ScheduledEligibility, error) {
		var none remotesessions.ScheduledEligibility
		recheckedAt := time.Now()
		params.NowTs = conv.ToPGTimestamptz(recheckedAt)
		params.MemberRefreshIdleCutoff = policy.IdleCutoffParam(recheckedAt)
		current, err := q.GetDueRemoteSessionRefreshCandidate(ctx, params)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return none, pgx.ErrNoRows
			}
			eligibilityReadErr = fmt.Errorf("reload scheduled grant in claimed organization: %w", err)
			return none, eligibilityReadErr
		}
		if locked.ID != current.RemoteSession.ID || locked.GrantGeneration != current.RemoteSession.GrantGeneration || !locked.UpdatedAt.Time.Equal(current.RemoteSession.UpdatedAt.Time) {
			return none, pgx.ErrNoRows
		}
		var sendBy time.Time
		if current.LifetimeDeadline.Valid {
			sendBy = current.LifetimeDeadline.Time
		}
		return remotesessions.ScheduledEligibility{Resources: current.Resources, SendBy: sendBy}, nil
	})
	result, err := r.refresher.RefreshNow(ctx, sess, "", remotesessionmetrics.RefreshTriggerScheduled, attribution)
	// The eligibility callback runs before the provider POST. Unlike a failed
	// POST, retrying this database read cannot replay a rotating token.
	if eligibilityReadErr != nil {
		return RefreshRemoteSessionResult{}, eligibilityReadErr
	}
	if err != nil {
		// The issuer URL and outcome are the ones the upstream-refresh metric
		// recorded, so these lines join to its series; the error code is the
		// one the upstream answered with when its body carried one; the user
		// id is what lets "how many users are affected" be answered, since a
		// client id is one row per provider connection, not per user.
		args := []any{
			attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
			attr.SlogUserSessionIssuerID(sess.UserSessionIssuerID.String()),
		}
		if failure, ok := errors.AsType[*remotesessions.RefreshError](err); ok {
			args = append(args, attr.SlogOAuthIssuer(failure.IssuerURL), attr.SlogOutcome(string(failure.Outcome)))
		}
		if tokenErr, ok := errors.AsType[*remotesessions.TokenRefreshError](err); ok {
			if code := tokenErr.UpstreamCode(); code != "" {
				args = append(args, attr.SlogOAuthError(code))
			}
		}
		if sess.SubjectUrn.Kind == urn.SessionSubjectKindUser {
			args = append(args, attr.SlogUserID(sess.SubjectUrn.ID))
		}
		if remotesessions.IsTokenRefreshRateLimited(err) {
			logger.WarnContext(ctx, "scheduled remote session refresh rate limited", args...)
			return RefreshRemoteSessionResult{RateLimited: true}, nil
		}
		logger.WarnContext(ctx, "scheduled remote session refresh failed", append(args, attr.SlogError(err))...)
		return RefreshRemoteSessionResult{RateLimited: false}, nil
	}

	logger.DebugContext(ctx, "scheduled remote session refresh completed",
		attr.SlogRemoteSessionClientID(sess.RemoteSessionClientID.String()),
		attr.SlogOutcome(string(result.Outcome)),
	)
	return RefreshRemoteSessionResult{RateLimited: false}, nil
}
