package risk

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk/repo"
)

// GetRiskBlock returns a durable tool call block by its ID. Blocks are recorded
// at hook-time deny into tool_call_blocks, carrying the exact reason shown to
// the agent.
//
// Org membership is the floor: a block is loadable by an active member of the
// owning org. authorizeBlockView then enforces RBAC and access rules: the owner
// may view their own block with any organization active. With the block's
// organization active, a project admin (project:write) may view another
// member's block (with reason gated on chat:read and sensitive content access),
// and an organization admin holding chat:read may view an unowned block (empty
// user_id).
func (s *Service) GetRiskBlock(ctx context.Context, payload *gen.GetRiskBlockPayload) (*gen.RiskBlock, error) {
	authCtx, err := s.authorizeBlockAccess(ctx)
	if err != nil {
		return nil, err
	}

	blockID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid block id")
	}

	row, err := s.repo.GetToolCallBlock(ctx, repo.GetToolCallBlockParams{
		ID:           blockID,
		ViewerUserID: authCtx.UserID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "load block").LogError(ctx, s.logger)
	}

	contentVisible, err := s.authorizeBlockView(ctx, authCtx, row.OrganizationID, row.ProjectID, row.ChatID, row.UserID)
	if err != nil {
		return nil, err
	}

	reason := ""
	if contentVisible {
		reason = blockReason(row.Reason)
	}

	return &gen.RiskBlock{
		ID:              row.ID.String(),
		ProjectID:       row.ProjectID.String(),
		Reason:          reason,
		PolicyName:      row.PolicyName.String,
		ToolName:        conv.FromPGText[string](row.ToolName),
		Provider:        conv.PtrEmpty(row.Provider),
		CreatedAt:       row.CreatedAt.Time.Format(time.RFC3339),
		Feedback:        blockFeedbackSentiment(row.Feedback),
		ContentWithheld: new(!contentVisible),
	}, nil
}

// SubmitRiskBlockFeedback records feedback on a tool call block and returns
// the refreshed block so the page reflects the vote.
func (s *Service) SubmitRiskBlockFeedback(ctx context.Context, payload *gen.SubmitRiskBlockFeedbackPayload) (*gen.RiskBlock, error) {
	authCtx, err := s.authorizeBlockAccess(ctx)
	if err != nil {
		return nil, err
	}
	if err := authz.RequireWritable(ctx); err != nil {
		return nil, err
	}

	switch payload.Sentiment {
	case "up", "down":
	default:
		return nil, oops.E(oops.CodeInvalid, nil, "invalid feedback sentiment")
	}

	blockID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid block id")
	}

	block, err := s.repo.GetToolCallBlock(ctx, repo.GetToolCallBlockParams{
		ID:           blockID,
		ViewerUserID: authCtx.UserID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "load block").LogError(ctx, s.logger)
	}

	contentVisible, err := s.authorizeBlockView(ctx, authCtx, block.OrganizationID, block.ProjectID, block.ChatID, block.UserID)
	if err != nil {
		return nil, err
	}

	row, err := s.repo.UpdateToolCallBlockFeedback(ctx, repo.UpdateToolCallBlockFeedbackParams{
		Feedback:       conv.ToPGTextEmpty(payload.Sentiment),
		FeedbackUserID: conv.ToPGTextEmpty(authCtx.UserID),
		ID:             blockID,
		ViewerUserID:   authCtx.UserID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "record block feedback").LogError(ctx, s.logger)
	}

	reason := ""
	if contentVisible {
		reason = blockReason(row.Reason)
	}

	return &gen.RiskBlock{
		ID:              row.ID.String(),
		ProjectID:       row.ProjectID.String(),
		Reason:          reason,
		PolicyName:      row.PolicyName,
		ToolName:        conv.FromPGText[string](row.ToolName),
		Provider:        conv.PtrEmpty(row.Provider),
		CreatedAt:       row.CreatedAt.Time.Format(time.RFC3339),
		Feedback:        blockFeedbackSentiment(row.Feedback),
		ContentWithheld: new(!contentVisible),
	}, nil
}

// authorizeBlockAccess requires an authenticated caller. Organization
// membership is checked by the block queries, and authorizeBlockView enforces
// owner, admin, and content read rules.
func (s *Service) authorizeBlockAccess(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	return authCtx, nil
}

// authorizeBlockView enforces block access and reports whether the block's
// reason may be returned. Callers for whom RBAC is not enforced are refused.
//
// Grants are loaded for the active organization, so every path except the
// owner's refuses a block of another organization.
//
// An unowned block (empty user_id) requires org:admin on the block's
// organization and chat:read (for the block's chat when recorded, or
// unrestricted otherwise). Sensitive content access determines whether reason is
// returned.
//
// An owned block is readable by its human owner (with reason visible when
// sensitive content access passes) or by a project admin (project:write), with
// reason visible when chat:read and sensitive content access also pass.
func (s *Service) authorizeBlockView(
	ctx context.Context,
	authCtx *contextvalues.AuthContext,
	blockOrgID string,
	projectID uuid.UUID,
	chatID uuid.NullUUID,
	blockUserID string,
) (bool, error) {
	if err := s.requireRBACEnforced(ctx); err != nil {
		return false, err
	}
	owned := strings.TrimSpace(blockUserID) != ""
	if owned && ownerPathCaller(ctx, authCtx) && blockUserID == authCtx.UserID {
		return authz.CheckSensitiveContentAccess(ctx) == nil, nil
	}
	if authCtx.ActiveOrganizationID != blockOrgID {
		return false, oops.E(oops.CodeForbidden, nil, "switch to the organization that owns this block to view it")
	}
	if !owned {
		if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(blockOrgID)).Admin()); err != nil {
			return false, err
		}
		if err := s.authz.Require(ctx, findingChatCheck(chatID.UUID)); err != nil {
			return false, err
		}
		return authz.CheckSensitiveContentAccess(ctx) == nil, nil
	}
	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(projectID)).Write()); err != nil {
		return false, err
	}
	// Grant only: owning the session does not make a non-owner of the block
	// the person it was shown to.
	return s.canReadRiskContent(ctx, findingChatCheck(chatID.UUID))
}

func blockReason(reason string) string {
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		return trimmed
	}
	return "This tool call was blocked by a Speakeasy risk policy."
}

// blockFeedbackSentiment normalizes the stored feedback to the API sentiment
// ("up"/"down"), or nil when none has been recorded.
func blockFeedbackSentiment(feedback pgtype.Text) *string {
	switch feedback.String {
	case "up", "down":
		return conv.PtrEmpty(feedback.String)
	}
	return nil
}
