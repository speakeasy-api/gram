package risk

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// defaultAckGrace is the minimum window an acknowledgement keeps re-challenge
// suppressed. Even a "don't remember" ack needs enough grace for the agent to
// retry the same call once and have it pass.
const defaultAckGrace = 5 * time.Minute

// toChallengeToolName maps the hook's tool name ("" for non-tool events) to the
// nullable tool_name column.
func toChallengeToolName(toolName string) pgtype.Text {
	if toolName == "" {
		return pgtype.Text{String: "", Valid: false}
	}
	return pgtype.Text{String: toolName, Valid: true}
}

// challengeFingerprints is the ack lookup's list for one stored fingerprint.
// An empty fingerprint is an empty list, which matches only rows without one.
func challengeFingerprints(v string) []string {
	if v == "" {
		return []string{}
	}
	return []string{v}
}

func toChallengeText(v string) pgtype.Text {
	if v == "" {
		return pgtype.Text{String: "", Valid: false}
	}
	return pgtype.Text{String: v, Valid: true}
}

// HasAcknowledgedChallenge reports whether a live acknowledgement exists for
// this (user, policy, tool) and any of callFingerprints. The agent retries a
// warn-challenged call with NO token, so this DB lookup — not the ack link's
// cache token — is what lets the retry through. Fail-closed: any error
// (including an unreachable DB) returns false so a warn never silently allows on
// infra failure.
func (s *Scanner) HasAcknowledgedChallenge(ctx context.Context, projectID uuid.UUID, userID, policyID, toolName string, callFingerprints []string) bool {
	pid, err := uuid.Parse(policyID)
	if err != nil {
		return false
	}
	if userID == "" {
		return false
	}
	_, err = s.repo.GetActiveRiskPolicyAck(ctx, repo.GetActiveRiskPolicyAckParams{
		ProjectID:        projectID,
		UserID:           userID,
		RiskPolicyID:     pid,
		ToolName:         toChallengeToolName(toolName),
		CallFingerprints: nonNilStrings(callFingerprints),
	})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.logger.WarnContext(ctx, "risk policy ack lookup failed; treating as unacknowledged",
				attr.SlogError(err), attr.SlogRiskPolicyID(policyID))
		}
		return false
	}
	return true
}

// RecordPolicyChallenge upserts the challenged-state row for a warn match.
// Log-safe only: it never receives or stores the raw matched value. Best-effort
// — a failure to record must not change the enforcement decision.
func (s *Scanner) RecordPolicyChallenge(ctx context.Context, organizationID string, projectID uuid.UUID, userID, policyID, toolName, policyName, entity, ruleID, callFingerprint string) {
	pid, err := uuid.Parse(policyID)
	if err != nil || userID == "" || organizationID == "" {
		return
	}
	if _, err := s.repo.UpsertRiskPolicyChallenge(ctx, repo.UpsertRiskPolicyChallengeParams{
		ID:              uuid.New(),
		OrganizationID:  organizationID,
		ProjectID:       projectID,
		RiskPolicyID:    pid,
		UserID:          userID,
		ToolName:        toChallengeToolName(toolName),
		CallFingerprint: toChallengeText(callFingerprint),
		PolicyName:      toChallengeText(policyName),
		Entity:          toChallengeText(entity),
		RuleID:          toChallengeText(ruleID),
	}); err != nil {
		s.logger.WarnContext(ctx, "failed to record risk policy challenge",
			attr.SlogError(err), attr.SlogRiskPolicyID(policyID))
	}
}

// AcknowledgeRiskPolicyChallenge redeems a warn/challenge ack link. Self-service:
// the same user who was warned confirms and the challenge is recorded as
// acknowledged, so the retried action proceeds. No admin approval, no RBAC grant.
func (s *Service) AcknowledgeRiskPolicyChallenge(ctx context.Context, payload *gen.AcknowledgeRiskPolicyChallengePayload) (*gen.AcknowledgeRiskPolicyChallengeResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	record, err := lookupPolicyAckRecord(ctx, s.cache, payload.AckToken)
	if err != nil {
		// Cache unreachable is an infra failure, not a bad link.
		if errors.Is(err, errPolicyAckStoreUnavailable) {
			return nil, oops.E(oops.CodeUnexpected, err, "load risk policy challenge").LogError(ctx, s.logger)
		}
		return nil, errPolicyAckInvalid(err)
	}

	// Bind redemption to the caller: the token is a bearer reference, so a
	// leaked link cannot be cashed by another org or user.
	if !policyAckBelongsTo(record, authCtx) {
		return nil, errPolicyAckNotYours()
	}

	projectID, err := uuid.Parse(record.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid risk policy challenge project id")
	}
	policyID, err := uuid.Parse(record.RiskPolicyID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid risk policy challenge policy id")
	}

	window := record.RememberFor
	if window <= 0 {
		window = defaultAckGrace
	}
	expiresAt := time.Now().Add(window)

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin risk policy challenge ack").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if _, err := projectsrepo.New(dbtx).GetProjectByIDAndOrganizationID(ctx, projectsrepo.GetProjectByIDAndOrganizationIDParams{
		ID:             projectID,
		OrganizationID: record.OrganizationID,
	}); err != nil {
		return nil, oops.E(oops.CodeNotFound, err, "project not found").LogError(ctx, s.logger)
	}

	q := repo.New(dbtx)
	row, err := q.MarkRiskPolicyChallengeAcknowledged(ctx, repo.MarkRiskPolicyChallengeAcknowledgedParams{
		ID:              uuid.New(),
		OrganizationID:  record.OrganizationID,
		ProjectID:       projectID,
		RiskPolicyID:    policyID,
		UserID:          record.UserID,
		ToolName:        toChallengeToolName(ptrValOr(record.ToolName)),
		CallFingerprint: toChallengeText(record.CallFingerprint),
		PolicyName:      toChallengeText(record.PolicyName),
		ExpiresAt:       pgtype.Timestamptz{Time: expiresAt, InfinityModifier: pgtype.Finite, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// The upsert's WHERE guard refused to overwrite a declined row: the user
		// already declined this challenge, so the link can no longer be approved.
		return nil, oops.E(oops.CodeInvalid, err, "this risk policy challenge was declined and can no longer be acknowledged")
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "acknowledge risk policy challenge").LogError(ctx, s.logger)
	}

	// Audit within the same transaction as the mark, so the acknowledgement and
	// its audit record commit atomically. Log-safe fields only.
	if err := s.audit.LogRiskPolicyChallengeAcknowledge(ctx, dbtx, audit.LogRiskPolicyChallengeAcknowledgeEvent{
		OrganizationID:   record.OrganizationID,
		ProjectID:        projectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		RiskPolicyID:     policyID,
		RiskPolicyName:   row.PolicyName.String,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log risk policy challenge acknowledge").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit risk policy challenge ack").LogError(ctx, s.logger)
	}

	// One-shot: drop the cache token so the link can't be replayed (TTL also bounds it).
	invalidatePolicyAckToken(ctx, s.cache, payload.AckToken)

	s.logger.InfoContext(ctx, "risk policy challenge acknowledged",
		attr.SlogRiskPolicyID(policyID.String()),
		attr.SlogUserID(authCtx.UserID),
	)

	name := row.PolicyName.String
	exp := expiresAt.UTC().Format(time.RFC3339)
	return &gen.AcknowledgeRiskPolicyChallengeResult{
		Acknowledged: true,
		PolicyName:   &name,
		ExpiresAt:    &exp,
	}, nil
}

// GetRiskPolicyChallenge returns a warn/challenge's details from its ack link
// WITHOUT redeeming it, so the approval page can show what was flagged before
// the operator chooses Approve or Deny. Binds to the session org+user like the
// redeem path — a leaked link reveals nothing to anyone else.
func (s *Service) GetRiskPolicyChallenge(ctx context.Context, payload *gen.GetRiskPolicyChallengePayload) (*gen.GetRiskPolicyChallengeResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	record, err := lookupPolicyAckRecord(ctx, s.cache, payload.AckToken)
	if err != nil {
		if errors.Is(err, errPolicyAckStoreUnavailable) {
			return nil, oops.E(oops.CodeUnexpected, err, "load risk policy challenge").LogError(ctx, s.logger)
		}
		return nil, errPolicyAckInvalid(err)
	}
	if !policyAckBelongsTo(record, authCtx) {
		return nil, errPolicyAckNotYours()
	}

	// Best-effort: surface whether it was already acknowledged (e.g. the link
	// was opened twice) so the page can reflect it instead of re-approving.
	acknowledged := false
	if projectID, perr := uuid.Parse(record.ProjectID); perr == nil {
		if policyID, perr2 := uuid.Parse(record.RiskPolicyID); perr2 == nil {
			if _, gerr := repo.New(s.db).GetActiveRiskPolicyAck(ctx, repo.GetActiveRiskPolicyAckParams{
				ProjectID:        projectID,
				UserID:           record.UserID,
				RiskPolicyID:     policyID,
				ToolName:         toChallengeToolName(ptrValOr(record.ToolName)),
				CallFingerprints: challengeFingerprints(record.CallFingerprint),
			}); gerr == nil {
				acknowledged = true
			}
		}
	}

	exp := record.ExpiresAt.UTC().Format(time.RFC3339)
	res := &gen.GetRiskPolicyChallengeResult{
		PolicyName:   nil,
		ToolName:     nil,
		Message:      "",
		ExpiresAt:    &exp,
		Acknowledged: acknowledged,

		ContentWithheld: new(true),
	}
	// The message can quote the matched value, which the warned user may read
	// and a session impersonating them may not.
	if authz.CheckSensitiveContentAccess(ctx) == nil {
		res.Message = record.ChallengeMessage
		res.ContentWithheld = new(false)
	}
	if record.PolicyName != "" {
		res.PolicyName = &record.PolicyName
	}
	if record.ToolName != nil && *record.ToolName != "" {
		res.ToolName = record.ToolName
	}
	return res, nil
}

// DeclineRiskPolicyChallenge marks a warn/challenge declined and invalidates the
// link so it can't later be approved. The blocked action stays blocked.
func (s *Service) DeclineRiskPolicyChallenge(ctx context.Context, payload *gen.DeclineRiskPolicyChallengePayload) (*gen.DeclineRiskPolicyChallengeResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	record, err := lookupPolicyAckRecord(ctx, s.cache, payload.AckToken)
	if err != nil {
		if errors.Is(err, errPolicyAckStoreUnavailable) {
			return nil, oops.E(oops.CodeUnexpected, err, "load risk policy challenge").LogError(ctx, s.logger)
		}
		return nil, errPolicyAckInvalid(err)
	}
	if !policyAckBelongsTo(record, authCtx) {
		return nil, errPolicyAckNotYours()
	}
	projectID, err := uuid.Parse(record.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid risk policy challenge project id")
	}
	policyID, err := uuid.Parse(record.RiskPolicyID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid risk policy challenge policy id")
	}

	if _, err := repo.New(s.db).MarkRiskPolicyChallengeDeclined(ctx, repo.MarkRiskPolicyChallengeDeclinedParams{
		ID:              uuid.New(),
		OrganizationID:  record.OrganizationID,
		ProjectID:       projectID,
		RiskPolicyID:    policyID,
		UserID:          record.UserID,
		ToolName:        toChallengeToolName(ptrValOr(record.ToolName)),
		CallFingerprint: toChallengeText(record.CallFingerprint),
		PolicyName:      toChallengeText(record.PolicyName),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "decline risk policy challenge").LogError(ctx, s.logger)
	}

	// One-shot: drop the cache token so the declined link can't be approved.
	invalidatePolicyAckToken(ctx, s.cache, payload.AckToken)

	s.logger.InfoContext(ctx, "risk policy challenge declined",
		attr.SlogRiskPolicyID(policyID.String()),
		attr.SlogUserID(authCtx.UserID),
	)
	return &gen.DeclineRiskPolicyChallengeResult{Declined: true}, nil
}

func ptrValOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// policyAckBelongsTo reports whether the caller is the warned user, in the
// warned user's org.
func policyAckBelongsTo(record *policyAckRecord, authCtx *contextvalues.AuthContext) bool {
	return record.OrganizationID == authCtx.ActiveOrganizationID && record.UserID == authCtx.UserID
}

// errPolicyAckNotYours answers a token issued to someone else exactly like an
// unknown or expired one. Short-link ids are short enough to probe, so the
// response must not reveal that a live challenge exists for another user.
func errPolicyAckNotYours() error {
	return errPolicyAckInvalid(errors.New("risk policy ack belongs to another user"))
}

// errPolicyAckInvalid is the one public answer for a token that cannot be
// used: unknown, expired, malformed, or issued to someone else.
func errPolicyAckInvalid(cause error) error {
	return oops.E(oops.CodeInvalid, cause, "invalid or expired risk policy challenge token")
}
