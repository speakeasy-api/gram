package mcpapproval_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_approval"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/repo"
	shadowadmission "github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestApprovalMutationsRefuseSupportSession(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	requestID := seedRequest(t, ctx, ti, ti.projectID, seededRequest{targetKey: "", status: "requested", evidence: "", version: 0})

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)

	_, err := ti.service.StartResearch(supportCtx, &gen.StartResearchPayload{ID: requestID.String()})
	requireForbidden(t, err)
	require.ErrorContains(t, err, "while impersonating an organization")
	require.Empty(t, ti.research.started())

	payload := decisionPayload(requestID.String(), "approved")
	_, err = ti.service.RecordDecision(supportCtx, payload)
	requireForbidden(t, err)
	require.ErrorContains(t, err, "while impersonating an organization")
	require.Equal(t, "requested", requestStatus(t, ctx, ti, ti.projectID, requestID))
	require.Empty(t, decisionsFor(t, ctx, ti, ti.projectID, requestID))

	decision, err := ti.service.RecordDecision(ctx, payload)
	require.NoError(t, err)
	require.Equal(t, "approved", decision.Decision)
}

func TestCreateRequestRefusesImpersonatedSessions(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	const target = "https://mcp.example.test/reopen"
	requestID := seedRequest(t, ctx, ti, ti.projectID, seededRequest{targetKey: target, status: "denied", evidence: `{}`, version: 1})
	lookup := repo.GetApprovalRequestByTargetParams{ProjectID: ti.projectID, TargetKind: "server_url", TargetKey: target}
	before, err := ti.repo.GetApprovalRequestByTarget(ctx, lookup)
	require.NoError(t, err)

	supportAuth := *ti.authContext
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = ti.organizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
	legacyCtx := contextvalues.WithValidatedGramSession(ctx, ti.authContext, true)
	payload := createPayload("server_url", target, "new reason")
	_, err = ti.service.CreateRequest(supportCtx, payload)
	requireForbidden(t, err)
	require.ErrorContains(t, err, "while impersonating an organization")
	_, err = ti.service.CreateRequest(legacyCtx, payload)
	requireForbidden(t, err)
	require.ErrorContains(t, err, "while impersonating a user")

	after, err := ti.repo.GetApprovalRequestByTarget(ctx, lookup)
	require.NoError(t, err)
	require.Equal(t, before, after, "refused requests do not reopen the review, add a requester, or refresh evidence")

	memberCtx := authztest.WithExactGrants(t, ctx)
	reopened, err := ti.service.CreateRequest(memberCtx, payload)
	require.NoError(t, err)
	require.Equal(t, requestID.String(), reopened.ID)
	require.Equal(t, "requested", reopened.Status)
}

func TestApprovalPersistenceRefusesSupportSession(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	const target = "https://mcp.example.test/distribute"
	requestID := seedRequest(t, ctx, ti, ti.projectID, seededRequest{targetKey: target, status: "denied", evidence: `{}`, version: 1})
	lookup := repo.GetApprovalRequestByTargetParams{ProjectID: ti.projectID, TargetKind: "server_url", TargetKey: target}
	before, err := ti.repo.GetApprovalRequestByTarget(ctx, lookup)
	require.NoError(t, err)

	supportAuth := *ti.authContext
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = ti.organizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
	tx := testenv.BeginTx(t, ctx, ti.conn)
	err = ti.service.ApproveDirectRemote(supportCtx, tx, shadowadmission.ApproveDirectRemoteInput{
		OrganizationID: ti.organizationID, ProjectID: ti.projectID, CanonicalURL: target,
		PrincipalURNs: []string{urn.PrincipalWildcard}, ActorUserID: ti.authContext.UserID,
	})
	requireForbidden(t, err)
	_, err = ti.service.DecideInTransaction(supportCtx, tx, mcpapproval.DecisionCommandInput{
		OrganizationID: ti.organizationID, ProjectID: ti.projectID, RequestID: requestID,
		Decision: "approved", Rationale: "would widen access", ActorUserID: ti.authContext.UserID,
	})
	requireForbidden(t, err)
	// Commit to prove neither entry point has partially written the review.
	require.NoError(t, tx.Commit(ctx))

	after, err := ti.repo.GetApprovalRequestByTarget(ctx, lookup)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Empty(t, decisionsFor(t, ctx, ti, ti.projectID, requestID))
}
