package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestCreateMcpServer_CreateGrantAddsServerAndGivesCreatorManage(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	createOnly := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String())))
	created, err := createRemoteBacked(createOnly, ti, backendID)
	require.NoError(t, err)

	own := creatorGrants(t, ctx, ti, authCtx)
	require.True(t, grantsAllow(own, authz.MCPServer(authz.MCPServerIDFrom(created.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()))
}

func TestCreateMcpServer_WithoutCreateOrManageIsRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	other := createRemoteServerFixture(t, ctx, ti, "someone else's")
	manageOne := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPWrite, other.server.ID)))

	_, err := createRemoteBacked(manageOne, ti, backendID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestCreateMcpServer_CreateOnlyCannotFrontABackendInUse(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	existing := createRemoteServerFixture(t, ctx, ti, "existing")

	createOnly := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String())))
	_, err := createRemoteBacked(createOnly, ti, existing.remoteMcpServerID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestCreateMcpServer_ManagingEveryServerGivesNoCreatorGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	existing := createRemoteServerFixture(t, ctx, ti, "existing")

	manageAll := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrantWithSelector(authz.ScopeMCPWrite, projectRow(authz.ScopeMCPWrite, authCtx.ProjectID.String()))))
	_, err := createRemoteBacked(manageAll, ti, existing.remoteMcpServerID)
	require.NoError(t, err)

	require.Empty(t, creatorGrants(t, ctx, ti, authCtx))
}

func TestCreateMcpServer_RoleBlockOnManagingEveryServerRefusesCreate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	roleBlocked := signedIn(withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, projectRow(authz.ScopeMCPBlockedWrite, authCtx.ProjectID.String())),
	))
	_, err := createRemoteBacked(roleBlocked, ti, backendID)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Empty(t, creatorGrants(t, ctx, ti, authCtx))
}

func TestCreateMcpServer_OwnProjectRowGrantDoesNotLiftBlockOnNewServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	roleBlocked := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, projectRow(authz.ScopeMCPBlockedWrite, authCtx.ProjectID.String())),
	)
	grants, ok := authz.GrantsFromContext(roleBlocked)
	require.True(t, ok)
	ownProjectRow := authz.NewGrant(authz.ScopeMCPWrite, authCtx.ProjectID.String())
	ownProjectRow.PrincipalUrn = urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID).String()
	caller := signedIn(authz.GrantsToContext(roleBlocked, append(grants, ownProjectRow)))

	_, err := createRemoteBacked(caller, ti, backendID)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestCreateMcpServer_ProjectIDOnlyWriteStillGetsCreatorGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	projectIDRow := signedIn(withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeMCPWrite, authCtx.ProjectID.String()),
	))
	created, err := createRemoteBacked(projectIDRow, ti, backendID)
	require.NoError(t, err)

	own := creatorGrants(t, ctx, ti, authCtx)
	require.True(t, grantsAllow(own, authz.MCPServer(authz.MCPServerIDFrom(created.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()))
}

func TestCreateMcpServer_BlockInAnotherProjectLetsCreate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	otherProject := uuid.New().String()
	blockedElsewhere := signedIn(withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedRead, projectRow(authz.ScopeMCPBlockedRead, otherProject)),
	))
	_, err := createRemoteBacked(blockedElsewhere, ti, backendID)
	require.NoError(t, err)
	require.Len(t, creatorGrants(t, ctx, ti, authCtx), 1)
}

func TestCreateMcpServer_OwnBlockOnManagingEveryServerRefusesCreate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	withCreate := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()))
	grants, ok := authz.GrantsFromContext(withCreate)
	require.True(t, ok)
	ownBlock := authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, projectRow(authz.ScopeMCPBlockedWrite, authCtx.ProjectID.String()))
	ownBlock.PrincipalUrn = urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID).String()
	blocked := signedIn(authz.GrantsToContext(withCreate, append(grants, ownBlock)))

	_, err := createRemoteBacked(blocked, ti, backendID)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Empty(t, creatorGrants(t, ctx, ti, authCtx))
}

func TestCreateMcpServer_OwnBlockOnSomeServersStillLetsCreate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	other := createRemoteServerFixture(t, ctx, ti, "blocked one")

	withCreate := withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()))
	grants, ok := authz.GrantsFromContext(withCreate)
	require.True(t, ok)
	ownBlock := authz.NewGrant(authz.ScopeMCPBlockedWrite, other.server.ID)
	ownBlock.PrincipalUrn = urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID).String()
	blockedOnOne := signedIn(authz.GrantsToContext(withCreate, append(grants, ownBlock)))

	created, err := createRemoteBacked(blockedOnOne, ti, backendID)
	require.NoError(t, err)
	own := creatorGrants(t, ctx, ti, authCtx)
	require.True(t, grantsAllow(own, authz.MCPServer(authz.MCPServerIDFrom(created.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()))
}

func TestUpdateMcpServer_CreatorCannotRepointTheirServerAtABackendInUse(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	existing := createRemoteServerFixture(t, ctx, ti, "existing")

	createOnly := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String())))
	created, err := createRemoteBacked(createOnly, ti, backendID)
	require.NoError(t, err)

	withCreatorGrant := signedIn(withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeMCPWrite, created.ID),
	))
	_, err = ti.service.UpdateMcpServer(withCreatorGrant, newBackendUpdatePayload(created.ID, "created", &existing.remoteMcpServerID, nil))
	require.ErrorContains(t, err, "already uses this source")
	requireOopsCode(t, err, oops.CodeForbidden)
}

func requireAuthCtx(t *testing.T, ctx context.Context) *contextvalues.AuthContext {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	return authCtx
}

func TestCreateMcpServer_CreatorGetsNoConnectUnlessAsked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	createOnly := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String())))
	_, err := createRemoteBacked(createOnly, ti, backendID)
	require.NoError(t, err)

	require.Len(t, creatorGrants(t, ctx, ti, authCtx), 1)
	require.Empty(t, creatorGrantsOf(t, ctx, ti, authCtx, authz.ScopeMCPConnect))
}

func TestCreateMcpServer_CreatorWhoAsksGetsConnectOnTheirServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	createOnly := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String())))
	created, err := createRemoteBackedConnecting(createOnly, ti, backendID, true)
	require.NoError(t, err)

	server := authz.MCPServer(authz.MCPServerIDFrom(created.ID), authz.ProjectIDOf(*authCtx.ProjectID))
	require.True(t, grantsAllow(creatorGrants(t, ctx, ti, authCtx), server.Write()))
	require.True(t, grantsAllow(creatorGrantsOf(t, ctx, ti, authCtx, authz.ScopeMCPConnect), server.Connect()))
}

func TestCreateMcpServer_ManagingEveryServerAndAskingGetsOnlyConnect(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	manageAll := signedIn(withExactAuthzGrants(t, ctx, ti.conn, authz.NewGrantWithSelector(authz.ScopeMCPWrite, projectRow(authz.ScopeMCPWrite, authCtx.ProjectID.String()))))
	created, err := createRemoteBackedConnecting(manageAll, ti, backendID, true)
	require.NoError(t, err)

	require.Empty(t, creatorGrants(t, ctx, ti, authCtx))
	connects := creatorGrantsOf(t, ctx, ti, authCtx, authz.ScopeMCPConnect)
	require.True(t, grantsAllow(connects, authz.MCPServer(authz.MCPServerIDFrom(created.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Connect()))
}

func TestCreateMcpServer_RoleConnectBlockRefusesAskingToConnect(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	connectBlocked := signedIn(withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedConnect, projectRow(authz.ScopeMCPBlockedConnect, authCtx.ProjectID.String())),
	))
	_, err := createRemoteBackedConnecting(connectBlocked, ti, backendID, true)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Empty(t, creatorGrants(t, ctx, ti, authCtx))

	_, err = createRemoteBacked(connectBlocked, ti, backendID)
	require.NoError(t, err)
}

func signedIn(ctx context.Context) context.Context {
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	return contextvalues.WithValidatedGramSession(ctx, authCtx, false)
}

func createRemoteBacked(ctx context.Context, ti *testInstance, backendID string) (*types.McpServer, error) {
	return createRemoteBackedConnecting(ctx, ti, backendID, false)
}

func createRemoteBackedConnecting(ctx context.Context, ti *testInstance, backendID string, connects bool) (*types.McpServer, error) {
	//nolint:wrapcheck // tests inspect the handler's own error
	return ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
		Name:                  "created",
		EnvironmentID:         nil,
		RemoteMcpServerID:     &backendID,
		TunneledMcpServerID:   nil,
		ToolsetID:             nil,
		UnproxiedMcpServerID:  nil,
		ToolVariationsGroupID: nil,
		Visibility:            types.McpServerVisibility("private"),
		CreatorConnects:       &connects,
	})
}

func creatorGrants(t *testing.T, ctx context.Context, ti *testInstance, authCtx *contextvalues.AuthContext) []authz.Grant {
	t.Helper()
	return creatorGrantsOf(t, ctx, ti, authCtx, authz.ScopeMCPWrite)
}

func creatorGrantsOf(t *testing.T, ctx context.Context, ti *testInstance, authCtx *contextvalues.AuthContext, scope authz.Scope) []authz.Grant {
	t.Helper()
	grants, err := authz.LoadGrants(ctx, ti.conn, authCtx.ActiveOrganizationID, []urn.Principal{urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)})
	require.NoError(t, err)
	mcpWrites := make([]authz.Grant, 0, len(grants))
	for _, grant := range grants {
		if grant.Scope == scope {
			mcpWrites = append(mcpWrites, grant)
		}
	}
	return mcpWrites
}

func grantsAllow(grants []authz.Grant, check authz.Check) bool {
	for _, grant := range grants {
		if authz.GrantAllows(grant, check) {
			return true
		}
	}
	return false
}

func projectRow(scope authz.Scope, projectID string) authz.Selector {
	selector := authz.NewSelector(scope, authz.WildcardResource)
	selector[authz.SelectorKeyProjectID] = projectID
	return selector
}

func TestCreateMcpServer_ToolConnectBlockRefusesAskingToConnect(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	backendID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	toolBlock := projectRow(authz.ScopeMCPBlockedConnect, authCtx.ProjectID.String())
	toolBlock[authz.SelectorKeyTool] = "delete_everything"
	roleBlocksTool := signedIn(withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedConnect, toolBlock),
	))
	_, err := createRemoteBackedConnecting(roleBlocksTool, ti, backendID, true)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Empty(t, creatorGrants(t, ctx, ti, authCtx))
}

func TestCreateMcpServer_AskingToConnectOverAnExistingToolsetIsRejected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	toolsetID := uuid.NewString()
	connects := true
	_, err := ti.service.CreateMcpServer(signedIn(ctx), &gen.CreateMcpServerPayload{
		Name:            "wrapper",
		ToolsetID:       &toolsetID,
		Visibility:      "private",
		CreatorConnects: &connects,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestCreateMcpServer_AskingToConnectOverAnExistingToolsetIsIgnoredForAnAPIKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	apiKey := contextvalues.WithLegacyAPIKeyAuthorization(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID: authCtx.ActiveOrganizationID,
		UserID:               authCtx.UserID,
		APIKeyID:             uuid.NewString(),
		ProjectID:            authCtx.ProjectID,
		OrganizationSlug:     authCtx.OrganizationSlug,
		ProjectSlug:          authCtx.ProjectSlug,
		APIKeyScopes:         []string{"producer"},
	})
	toolsetID := uuid.NewString()
	connects := true
	_, err := ti.service.CreateMcpServer(apiKey, &gen.CreateMcpServerPayload{
		Name:            "wrapper",
		ToolsetID:       &toolsetID,
		Visibility:      "private",
		CreatorConnects: &connects,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.NotEqual(t, oops.CodeBadRequest, oopsErr.Code, err.Error())
}

func TestUpdateMcpServer_OwnManageOnTheServerRepointsPastARoleBlockOnEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx := requireAuthCtx(t, ctx)
	existing := createRemoteServerFixture(t, ctx, ti, "existing")
	unused := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	roleBlocked := withExactAuthzGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeMCPCreate, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeMCPBlockedWrite, projectRow(authz.ScopeMCPBlockedWrite, authCtx.ProjectID.String())),
	)
	grants, ok := authz.GrantsFromContext(roleBlocked)
	require.True(t, ok)
	ownManage := authz.NewGrant(authz.ScopeMCPWrite, existing.server.ID)
	ownManage.PrincipalUrn = urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID).String()
	managesThisOne := signedIn(authz.GrantsToContext(roleBlocked, append(grants, ownManage)))

	_, err := ti.service.UpdateMcpServer(managesThisOne, newBackendUpdatePayload(existing.server.ID, "existing", &unused, nil))
	require.NoError(t, err)
}
