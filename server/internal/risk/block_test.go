package risk_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	hooksrepo "github.com/speakeasy-api/gram/server/internal/hooks/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// seedToolCallBlock inserts a durable block row (the same write the hook deny
// path performs) so the risk block endpoints have something to read. The block
// has no recorded owner (empty user_id), so access falls back to org membership.
func seedToolCallBlock(t *testing.T, ti *testInstance, orgID string, projectID uuid.UUID, reason, toolName string) uuid.UUID {
	t.Helper()
	return seedToolCallBlockOwnedBy(t, ti, orgID, projectID, "", reason, toolName)
}

// seedToolCallBlockOwnedBy inserts a durable block row whose user_id records the
// owning user, exercising the owner-or-project-admin authorization path.
func seedToolCallBlockOwnedBy(t *testing.T, ti *testInstance, orgID string, projectID uuid.UUID, userID, reason, toolName string) uuid.UUID {
	t.Helper()

	id, err := uuid.NewV7()
	require.NoError(t, err)

	require.NoError(t, hooksrepo.New(ti.conn).InsertToolCallBlock(t.Context(), hooksrepo.InsertToolCallBlockParams{
		ID:             id,
		OrganizationID: orgID,
		ProjectID:      projectID,
		Provider:       "claude",
		Reason:         reason,
		ToolName:       pgtype.Text{String: toolName, Valid: toolName != ""},
		UserID:         userID,
		RiskPolicyID:   uuid.NullUUID{},
		RiskResultID:   uuid.NullUUID{},
		ChatID:         uuid.NullUUID{},
		ChatMessageID:  uuid.NullUUID{},
	}))

	return id
}

// TestGetRiskBlock_OwnerCanRead: the user whose agent was blocked can always
// open their own block page — no admin grant needed. This is the primary use
// case (the AI user clicking their block link).
func TestGetRiskBlock_OwnerCanRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	// Block owned by the viewer themselves.
	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID, "blocked", "Bash")

	// Enterprise account with zero grants: the owner must still get through
	// purely on the owner match, without any project grant.
	ctx = withExactAccessGrants(t, ctx, ti.conn)

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)
	require.Equal(t, blockID.String(), block.ID)
}

// TestRiskBlock_OwnerOpensBlockLinkWithDashboardSession models the path a
// blocked user takes: the hook deny message links to /blocks/<id>, which the
// dashboard opens with the user's own session, without a project slug and
// possibly with another organization active. The owner holds no grants, reads
// the reason, and records feedback. Another member of the same organization
// with no grants is refused on both endpoints.
func TestRiskBlock_OwnerOpensBlockLinkWithDashboardSession(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	require.NotNil(t, authCtx.SessionID, "the block page is reached with a dashboard session")

	const reason = `Speakeasy blocked this tool call: matched policy "Block Secrets"`
	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID, reason, "Bash")

	ctx = withExactAccessGrants(t, ctx, ti.conn)
	linkAuth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	pageCtx := *linkAuth
	pageCtx.ProjectID = nil
	pageCtx.ProjectSlug = nil
	pageCtx.ActiveOrganizationID = uuid.NewString()
	ownerCtx := contextvalues.SetAuthContext(ctx, &pageCtx)

	got, err := ti.service.GetRiskBlock(ownerCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)
	require.Equal(t, reason, got.Reason)
	require.Equal(t, new(false), got.ContentWithheld)

	fb, err := ti.service.SubmitRiskBlockFeedback(ownerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "down"})
	require.NoError(t, err)
	require.Equal(t, reason, fb.Reason)
	require.Equal(t, new(false), fb.ContentWithheld)
	require.NotNil(t, fb.Feedback)
	require.Equal(t, "down", *fb.Feedback)

	otherBlockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), reason, "Bash")

	other, err := ti.service.GetRiskBlock(ownerCtx, &gen.GetRiskBlockPayload{ID: otherBlockID.String()})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Nil(t, other)

	otherFb, err := ti.service.SubmitRiskBlockFeedback(ownerCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: otherBlockID.String(), Sentiment: "up"})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Nil(t, otherFb)
}

// TestGetRiskBlock_NonOwnerMemberDenied: when the block has an owner, a plain
// org member who is neither that owner nor a project admin is refused, even
// though bare membership would otherwise grant access.
func TestGetRiskBlock_NonOwnerMemberDenied(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	// Block owned by a different user; viewer is a member but not the owner.
	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), "blocked", "Bash")

	// Enterprise account with zero grants: no project:write, so the owner-or-
	// admin gate must refuse.
	ctx = withExactAccessGrants(t, ctx, ti.conn)

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// TestGetRiskBlock_ProjectAdminCanRead: a non-owner who holds project:write
// (project admin) on the block's project can read it.
func TestGetRiskBlock_ProjectAdminCanRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), "blocked", "Bash")

	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.Grant{Scope: authz.ScopeProjectWrite, Selector: authz.NewSelector(authz.ScopeProjectWrite, authCtx.ProjectID.String())},
	)

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)
	require.Equal(t, blockID.String(), block.ID)
}

// TestSubmitRiskBlockFeedback_NonOwnerMemberDenied: the mutate path enforces the
// same owner-or-project-admin rule as the read path.
func TestSubmitRiskBlockFeedback_NonOwnerMemberDenied(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.NewString(), "blocked", "Bash")

	ctx = withExactAccessGrants(t, ctx, ti.conn)

	block, err := ti.service.SubmitRiskBlockFeedback(ctx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// orgAdminContext grants org:admin and unrestricted chat:read on the active
// organization so tests exercising unowned blocks hold the required scopes.
func orgAdminContext(t *testing.T, ctx context.Context, ti *testInstance) (context.Context, *contextvalues.AuthContext) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID)},
		authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
	)

	return ctx, authCtx
}

func TestGetRiskBlock_ReturnsBlock(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, authCtx := orgAdminContext(t, ctx, ti)

	blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID,
		`Speakeasy blocked this tool call: matched policy "Block Secrets"`, "Bash")

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)

	require.Equal(t, blockID.String(), block.ID)
	require.Equal(t, authCtx.ProjectID.String(), block.ProjectID)
	require.Contains(t, block.Reason, "Block Secrets")
	require.NotNil(t, block.ToolName)
	require.Equal(t, "Bash", *block.ToolName)
	require.NotEmpty(t, block.CreatedAt)
	require.Nil(t, block.Feedback, "a fresh block has no feedback recorded")
}

// TestGetRiskBlock_NonAdminMemberCanRead verifies that an owning org member can
// open their own durable block page without an org-admin grant.
func TestGetRiskBlock_NonAdminMemberCanRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID,
		`Speakeasy blocked this tool call: matched policy "Block Secrets"`, "Bash")

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)
	require.Equal(t, blockID.String(), block.ID)
	require.Contains(t, block.Reason, "Block Secrets")
}

// TestGetRiskBlock_MemberWithDifferentActiveOrgCanRead verifies that an owning
// member of the block's org can read their own block when their active org is
// a different organization.
func TestGetRiskBlock_MemberWithDifferentActiveOrgCanRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	blockID := seedToolCallBlockOwnedBy(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID,
		`Speakeasy blocked this tool call: matched policy "Block Secrets"`, "Bash")

	// Same member, with a different active org on the session.
	switched := *authCtx
	switched.ActiveOrganizationID = uuid.NewString()
	switchedCtx := contextvalues.SetAuthContext(ctx, &switched)

	block, err := ti.service.GetRiskBlock(switchedCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)
	require.Equal(t, blockID.String(), block.ID)
}

// TestGetRiskBlock_NonMemberDenied confirms a signed-in user who is NOT a member
// of the block's org cannot read it — the plain-UUID link is not usable by
// authenticated outsiders.
func TestGetRiskBlock_NonMemberDenied(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)

	blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "blocked", "Bash")

	// A different user with no membership in the block's org.
	outsider := *authCtx
	outsider.UserID = uuid.NewString()
	outsiderCtx := contextvalues.SetAuthContext(ctx, &outsider)

	block, err := ti.service.GetRiskBlock(outsiderCtx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestGetRiskBlock_InvalidID(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, _ = orgAdminContext(t, ctx, ti)

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: "not-a-uuid"})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeInvalid, oopsErr.Code)
}

func TestGetRiskBlock_NotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, _ = orgAdminContext(t, ctx, ti)

	missing, err := uuid.NewV7()
	require.NoError(t, err)

	block, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: missing.String()})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestGetRiskBlock_Unauthenticated(t *testing.T) {
	t.Parallel()
	_, ti := newTestRiskService(t)

	missing, err := uuid.NewV7()
	require.NoError(t, err)

	// t.Context() carries no auth context (no session): the block page must be
	// refused before any row is read, so the plain-UUID URL is not public.
	block, err := ti.service.GetRiskBlock(t.Context(), &gen.GetRiskBlockPayload{ID: missing.String()})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
}

func TestSubmitRiskBlockFeedback_RecordsVote(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, authCtx := orgAdminContext(t, ctx, ti)

	blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "blocked", "Bash")

	up, err := ti.service.SubmitRiskBlockFeedback(ctx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
	require.NoError(t, err)
	require.NotNil(t, up.Feedback)
	require.Equal(t, "up", *up.Feedback)

	// A second vote overwrites the first.
	down, err := ti.service.SubmitRiskBlockFeedback(ctx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "down"})
	require.NoError(t, err)
	require.NotNil(t, down.Feedback)
	require.Equal(t, "down", *down.Feedback)

	// And it persists for the next reader.
	got, err := ti.service.GetRiskBlock(ctx, &gen.GetRiskBlockPayload{ID: blockID.String()})
	require.NoError(t, err)
	require.NotNil(t, got.Feedback)
	require.Equal(t, "down", *got.Feedback)
}

// Any block viewer may vote without a write scope, so the read-only demo
// organization must refuse it by organization.
func TestSubmitRiskBlockFeedback_RefusedInDemoOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, authCtx := orgAdminContext(t, ctx, ti)

	blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "blocked", "Bash")

	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	demoCtx := contextvalues.SetAuthContext(ctx, &demo)
	block, err := ti.service.SubmitRiskBlockFeedback(demoCtx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "up"})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorContains(t, err, "read-only")
}

func TestSubmitRiskBlockFeedback_InvalidSentiment(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, authCtx := orgAdminContext(t, ctx, ti)

	blockID := seedToolCallBlock(t, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "blocked", "Bash")

	block, err := ti.service.SubmitRiskBlockFeedback(ctx, &gen.SubmitRiskBlockFeedbackPayload{ID: blockID.String(), Sentiment: "sideways"})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeInvalid, oopsErr.Code)
}

func TestSubmitRiskBlockFeedback_NotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	ctx, _ = orgAdminContext(t, ctx, ti)

	missing, err := uuid.NewV7()
	require.NoError(t, err)

	block, err := ti.service.SubmitRiskBlockFeedback(ctx, &gen.SubmitRiskBlockFeedbackPayload{ID: missing.String(), Sentiment: "up"})
	require.Nil(t, block)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}
