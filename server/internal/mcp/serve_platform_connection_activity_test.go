package mcp_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assistant_platform_mcp_adapter"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/platformmcp"
	"github.com/speakeasy-api/gram/server/internal/platformtools"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func grantProjectServerWrite(t *testing.T, ti *testInstance, authCtx *contextvalues.AuthContext) {
	t.Helper()
	require.NoError(t, authz.PatchPrincipalGrants(
		t.Context(), ti.conn, authCtx.ActiveOrganizationID,
		urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		[]*authz.RoleGrant{{Scope: string(authz.ScopeMCPWrite), Selectors: []authz.Selector{{authz.SelectorKeyResourceKind: authz.ResourceKindMCP, authz.SelectorKeyResourceID: authz.WildcardResource, authz.SelectorKeyProjectID: authCtx.ProjectID.String()}}}},
		nil,
	))
}

// mcp:write never opens the tool-log tools, in the list or on a call.
func TestServePlatformToolset_ServerWriteDoesNotOfferLogReadTools(t *testing.T) {
	t.Parallel()

	ctx, ti, _ := newTestMCPServiceWithPlatformMCPReadTools(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	managedID, agentID := managedAssistantWithAgent(t, ti, authCtx)
	grantProjectRead(t, ti, authCtx)
	grantProjectServerWrite(t, ti, authCtx)
	grantLiveOrgAdmin(t, ti, authCtx)
	token := mintAgentTurnCredential(t, ti, authCtx, managedID, agentID)

	listed, err := servePlatformHTTP(t, ti, platformtools.PlatformMCPReadToolsetSlug, toolsListBody(), token)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, listed.Code, listed.Body.String())
	require.Contains(t, listed.Body.String(), `"list_projects"`)
	require.NotContains(t, listed.Body.String(), `"query_mcp_traces"`)
	called, err := servePlatformHTTP(t, ti, platformtools.PlatformMCPReadToolsetSlug, platformToolCallBody(t, "query_mcp_traces"), token)
	require.True(t, err != nil || called.Code >= http.StatusBadRequest || jsonRPCError(called.Body.Bytes()), "query_mcp_traces must not be callable: %s", called.Body.String())
}

// The Project Assistant acts with its person's live grants, its agent policy set
// aside, so a turn for someone who manages every server reads connection
// activity, but not tool logs.
func TestAssistantActingContext_ReadsConnectionActivityWithThePersonsGrants(t *testing.T) {
	t.Parallel()

	ctx, ti, _ := newTestMCPServiceWithPlatformMCPReadTools(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	managedID, agentID := managedAssistantWithAgent(t, ti, authCtx)
	grantProjectRead(t, ti, authCtx)
	grantProjectServerWrite(t, ti, authCtx)
	token := mintAgentTurnCredential(t, ti, authCtx, managedID, agentID)

	turnCtx, err := ti.principalCredentials.Authenticate(t.Context(), token)
	require.NoError(t, err)
	turnCtx = contextvalues.SetAssistantPrincipal(turnCtx, contextvalues.AssistantPrincipal{AssistantID: managedID, ThreadID: managedID})

	acting, err := assistant_platform_mcp_adapter.ActingContext(platformmcp.NewLiveOrgAdminAuthorizer(ti.conn, ti.authzEngine))(turnCtx)
	require.NoError(t, err)

	project := authz.ProjectIDOf(*authCtx.ProjectID)
	scope, err := ti.authzEngine.ResolveConnectionReadScope(acting, project, nil)
	require.NoError(t, err)
	require.True(t, scope.Unrestricted(), "the person's grant decides, though the agent holds no grants")

	_, err = ti.authzEngine.ResolveReadScope(acting, authz.ScopeLogRead, authCtx.ProjectID.String())
	require.Error(t, err, "mcp:write never opens tool logs")

	// The same turn's own credential, before acting for its person, needs log:read.
	_, err = ti.authzEngine.ResolveConnectionReadScope(turnCtx, project, nil)
	require.Error(t, err)
}
