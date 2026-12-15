package risk

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	riskUnmaskRevealStateAvailable         = "available"
	riskUnmaskRevealStateEvidenceNotStored = "evidence_not_stored"
)

// unmaskRiskResultFromClickHouse serves the finding IDs used by dashboard
// listings. MCP rows read encrypted Postgres evidence. Chat-backed rows
// reconstruct plaintext from original chat data and reject mismatched bounds.
func (s *Service) unmaskRiskResultFromClickHouse(ctx context.Context, authCtx *contextvalues.AuthContext, id uuid.UUID) (*gen.RiskUnmaskResultResult, error) {
	projectID := *authCtx.ProjectID

	row, err := s.findingsCH.GetRiskFindingForUnmask(ctx, chrepo.GetRiskFindingForUnmaskParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      projectID.String(),
		ID:             id,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load risk finding").LogError(ctx, s.logger)
	}
	if row == nil {
		return nil, oops.E(oops.CodeNotFound, nil, "risk result not found")
	}

	// A deleted policy's rows linger in ClickHouse until TTL; they must not
	// be revealable.
	policyID, err := uuid.Parse(row.RiskPolicyID)
	if err != nil {
		return nil, oops.E(oops.CodeNotFound, err, "risk result not found")
	}
	visible, err := s.visiblePolicyIDs(ctx, projectID, uuid.NullUUID{UUID: policyID, Valid: true})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load risk policy").LogError(ctx, s.logger)
	}
	if len(visible) == 0 {
		return nil, oops.E(oops.CodeNotFound, nil, "risk result not found")
	}

	if row.MediationSurface != "" {
		chatID, err := uuid.Parse(row.ChatID)
		if err != nil {
			chatID = uuid.Nil
		}
		if err := s.requireFindingRead(ctx, authCtx, chatID); err != nil {
			return nil, err
		}
		if row.MatchLen == 0 {
			return nil, oops.E(oops.CodeNotFound, nil, "risk result has no revealable match content")
		}
		if s.findingEvidence == nil {
			return evidenceNotStoredResult(row.ID), nil
		}
		match, err := s.findingEvidence.Reveal(ctx, authCtx.ActiveOrganizationID, projectID, row.ID, time.Now().UTC())
		if errors.Is(err, ErrMCPFindingEvidenceNotStored) {
			return evidenceNotStoredResult(row.ID), nil
		}
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "load MCP finding evidence").LogError(ctx, s.logger)
		}
		return s.finishRiskResultUnmask(ctx, authCtx, row.ID, chatID, match)
	}

	reveal := NewRevealMatcher(s.logger, s.db, s.transcripts, s.assetStorage)
	anchor := reveal.LoadAnchor(ctx, projectID, row)

	// The chat gate runs on the ingest-stamped chat id, falling back to the
	// anchored Postgres row's chat. When neither resolves (attribution never
	// resolved and the anchor is gone) the check runs against the nil UUID,
	// so only a wildcard chat:read grant passes and no owner can answer. A
	// stamped id that disagrees with the anchor's chat is refused outright:
	// serving the anchor's content under the stamped chat's grant would hand
	// a caller another chat's transcript.
	chatID, attributed := ResolveChatID(row, anchor)
	if !attributed {
		s.logger.WarnContext(ctx, "risk finding chat id diverges from its anchor; refusing reveal",
			attr.SlogChatID(row.ChatID),
			attr.SlogValueString(row.ID.String()),
		)
		return nil, oops.E(oops.CodeNotFound, nil, "risk result not found")
	}

	if err := s.requireFindingRead(ctx, authCtx, chatID); err != nil {
		return nil, err
	}

	reveal.HydratePartContent(ctx, &anchor)

	if row.MatchLen == 0 {
		// Findings without match content (judge verdicts, dead-lettered
		// scans) have nothing to reveal; refusing beats returning "".
		return nil, oops.E(oops.CodeNotFound, nil, "risk result has no revealable match content")
	}
	match, ok := MatchingReconstruction(row.MatchLen, reveal.Candidates(ctx, chatID, row, anchor))
	if !ok {
		return nil, oops.E(oops.CodeNotFound, nil, "risk result content is no longer available")
	}

	return s.finishRiskResultUnmask(ctx, authCtx, row.ID, chatID, match)
}

// requireFindingRead gates a chat-bound finding with the rule the risk listings
// apply to the same finding (canReadRiskContentForChats): the content read
// rule first, then chat:read on the finding's chat. When the grant is missing
// for a human member, owning the session stands in: their own session, or an
// agent-only session of an agent they own. Editing the agent (agent:write) does
// not, since listings withhold that content too.
func (s *Service) requireFindingRead(ctx context.Context, authCtx *contextvalues.AuthContext, chatID uuid.UUID) error {
	readable, err := s.authz.CanReadContent(ctx)
	if err != nil {
		if _, ok := errors.AsType[*oops.ShareableError](err); ok {
			return err
		}
		return oops.E(oops.CodeUnexpected, err, "check risk content access").LogError(ctx, s.logger)
	}
	if !readable {
		return oops.E(oops.CodeForbidden, nil, "reading risk content requires an enforced RBAC grant")
	}

	// A finding with no recorded chat names none, so only an unrestricted
	// chat grant reads it.
	grantErr := s.authz.Require(ctx, findingChatCheck(chatID))
	if grantErr == nil {
		return nil
	}
	if chatID == uuid.Nil || s.sessionAccess == nil || !ownerPathCaller(ctx, authCtx) {
		return grantErr
	}
	owned, err := s.sessionAccess.OwnedSessions(ctx, []uuid.UUID{chatID})
	if err != nil {
		return fmt.Errorf("authorize risk match reveal by session owner: %w", err)
	}
	if !slices.Contains(owned, chatID) {
		return grantErr
	}
	return nil
}

// requireTranscriptRead gates a read of a whole chat transcript, such as a
// guardrail replay, on chat:read first. When that fails for a human member, the
// chat service's own transcript gate stands in (own the session, or own or edit
// its agent): the caller can already open the transcript itself. Finding reveal
// uses the narrower requireFindingRead.
func (s *Service) requireTranscriptRead(ctx context.Context, authCtx *contextvalues.AuthContext, chatID uuid.UUID) error {
	err := s.authz.Require(ctx, findingChatCheck(chatID))
	if err == nil {
		return nil
	}
	if chatID == uuid.Nil || s.sessionAccess == nil || !ownerPathCaller(ctx, authCtx) {
		return err
	}
	answers, accessErr := s.sessionAccess.CanAccess(ctx, chatID)
	if accessErr != nil {
		return fmt.Errorf("authorize chat transcript read by session owner: %w", accessErr)
	}
	if !answers {
		return err
	}
	return nil
}

// ownerPathCaller limits the owner path to human members. API keys, embedded
// chat-session tokens and the assistant runtime keep the plain grant check,
// the same caller split other owner-scoped reads use.
func ownerPathCaller(ctx context.Context, authCtx *contextvalues.AuthContext) bool {
	if _, isAssistantCall := contextvalues.GetAssistantPrincipal(ctx); isAssistantCall {
		return false
	}
	return authCtx.UserID != "" && authCtx.ExternalUserID == "" && authCtx.APIKeyID == ""
}

func evidenceNotStoredResult(id uuid.UUID) *gen.RiskUnmaskResultResult {
	return &gen.RiskUnmaskResultResult{
		ID:          id.String(),
		Match:       "",
		RevealState: riskUnmaskRevealStateEvidenceNotStored,
	}
}

func (s *Service) finishRiskResultUnmask(
	ctx context.Context,
	authCtx *contextvalues.AuthContext,
	id uuid.UUID,
	chatID uuid.UUID,
	match string,
) (*gen.RiskUnmaskResultResult, error) {
	projectID := *authCtx.ProjectID
	if err := s.audit.LogRiskResultUnmask(ctx, s.db, audit.LogRiskResultUnmaskEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        projectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		RiskResultID:     id,
		ChatID:           chatID,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "record risk result unmask audit log").LogError(ctx, s.logger)
	}

	return &gen.RiskUnmaskResultResult{
		ID:          id.String(),
		Match:       match,
		RevealState: riskUnmaskRevealStateAvailable,
	}, nil
}
