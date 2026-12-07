package risk_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk"
)

const (
	revealRBACMCPSecret  = "mcp-stored-credential-value"
	revealRBACMCPPayload = `{"token":"mcp-stored-credential-value"}`
)

// producerAPIKeyContext returns ctx shaped like an ordinary producer API key
// for the same organization and project: no session, transport scopes, and
// RBAC enforcement disabled.
func producerAPIKeyContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

// unenforcedSessionlessContext returns ctx with no dashboard session and no
// enforced acting surface, so authz.Engine.ShouldEnforce reports false.
func unenforcedSessionlessContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	sessionless := *authCtx
	sessionless.SessionID = nil

	return contextvalues.SetAuthContext(ctx, &sessionless)
}

func seedRevealFixtures(t *testing.T, ctx context.Context, ti *testInstance) (uuid.UUID, uuid.UUID) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID
	orgID := authCtx.ActiveOrganizationID

	_, chatRowID := seedContentFinding(t, ctx, ti, authCtx.UserID)

	executionID := uuid.NewString()
	mcpRowID := insertUnmaskFinding(t, ti, unmaskFinding{
		orgID:            orgID,
		projectID:        projectID.String(),
		chatID:           uuid.NewString(),
		startPos:         10,
		endPos:           int32(10 + len(revealRBACMCPSecret)),
		matchLen:         uint32(len(revealRBACMCPSecret)),
		matchRedacted:    "<redacted len=27>",
		mediationSurface: "hosted_mcp",
		executionID:      executionID,
		phase:            "request",
	})
	require.NoError(t, ti.findingEvidence.Store(ctx, risk.MCPFindingEvidenceBatch{
		OrganizationID: orgID,
		ProjectID:      projectID,
		CreatedAt:      time.Now().UTC(),
		Findings:       []risk.MCPFindingEvidence{{ID: mcpRowID, Match: revealRBACMCPSecret}},
		Execution:      &risk.MCPExecutionPayload{ExecutionID: executionID, Phase: "request", Payload: revealRBACMCPPayload},
	}))

	return chatRowID, mcpRowID
}

func TestRiskContentReveal_RefusesUnenforcedCallers(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		callerCtx func(t *testing.T, ctx context.Context) context.Context
	}{
		{name: "producer_api_key", callerCtx: producerAPIKeyContext},
		{name: "sessionless", callerCtx: unenforcedSessionlessContext},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestRiskService(t)
			chatRowID, mcpRowID := seedRevealFixtures(t, ctx, ti)
			callerCtx := tc.callerCtx(t, ctx)

			unmaskBefore, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, audit.ActionRiskResultUnmask)
			require.NoError(t, err)
			payloadBefore, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, audit.ActionRiskResultRevealPayload)
			require.NoError(t, err)

			chatRes, err := ti.service.UnmaskRiskResult(callerCtx, &gen.UnmaskRiskResultPayload{ID: chatRowID.String()})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, chatRes)

			mcpRes, err := ti.service.UnmaskRiskResult(callerCtx, &gen.UnmaskRiskResultPayload{ID: mcpRowID.String()})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, mcpRes)

			payloadRes, err := ti.service.RevealRiskResultPayload(callerCtx, &gen.RevealRiskResultPayloadPayload{ID: mcpRowID.String()})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, payloadRes)

			missingID := uuid.NewString()
			missingUnmaskRes, err := ti.service.UnmaskRiskResult(callerCtx, &gen.UnmaskRiskResultPayload{ID: missingID})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, missingUnmaskRes)

			missingPayloadRes, err := ti.service.RevealRiskResultPayload(callerCtx, &gen.RevealRiskResultPayloadPayload{ID: missingID})
			requireOopsCode(t, err, oops.CodeForbidden)
			require.Nil(t, missingPayloadRes)

			unmaskAfter, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, audit.ActionRiskResultUnmask)
			require.NoError(t, err)
			require.Equal(t, unmaskBefore, unmaskAfter)

			payloadAfter, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, audit.ActionRiskResultRevealPayload)
			require.NoError(t, err)
			require.Equal(t, payloadBefore, payloadAfter)
		})
	}
}

func TestRiskContentReveal_AllowsSessionWithChatRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	chatRowID, mcpRowID := seedRevealFixtures(t, ctx, ti)

	grantedCtx := withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
	)

	chatRes, err := ti.service.UnmaskRiskResult(grantedCtx, &gen.UnmaskRiskResultPayload{ID: chatRowID.String()})
	require.NoError(t, err)
	require.Equal(t, ownerPathSecret, chatRes.Match)
	require.Equal(t, "available", chatRes.RevealState)

	mcpRes, err := ti.service.UnmaskRiskResult(grantedCtx, &gen.UnmaskRiskResultPayload{ID: mcpRowID.String()})
	require.NoError(t, err)
	require.Equal(t, revealRBACMCPSecret, mcpRes.Match)
	require.Equal(t, "available", mcpRes.RevealState)

	payloadRes, err := ti.service.RevealRiskResultPayload(grantedCtx, &gen.RevealRiskResultPayloadPayload{ID: mcpRowID.String()})
	require.NoError(t, err)
	require.JSONEq(t, revealRBACMCPPayload, payloadRes.Payload)
	require.Equal(t, "available", payloadRes.RevealState)
}
