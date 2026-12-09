package access

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestService_ListResourceAudience_NewServerListsOnlyEveryServerRules(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := seedMCPServer(t, ctx, ti.conn, authCtx.ActiveOrganizationID)
	projectID := mcpServerProjectID(t, ctx, ti.conn, authCtx.ActiveOrganizationID, serverID)
	rolePrincipal := seedAudienceRole(t, ctx, ti, "engineering")
	seedGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, rolePrincipal, authz.ScopeMCPConnect, authz.WildcardResource)
	seedGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, rolePrincipal, authz.ScopeMCPWrite, serverID)

	createOnly := signedInWith(ctx, authCtx,
		authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeMCPCreate, projectID),
	)
	result, err := listNewServerAudience(createOnly, ti, projectID)
	require.NoError(t, err)

	require.Len(t, result.Entries, 1)
	require.Equal(t, rolePrincipal.String(), result.Entries[0].PrincipalUrn)
	require.Equal(t, "all_resources", result.Entries[0].AppliesTo)
	require.Equal(t, &gen.ResourceAudienceCreatorBlocks{Manage: false, Connect: false}, result.CreatorBlocks)
}

func TestService_ListResourceAudience_NewServerReportsCreatorBlocks(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	projectID := seedProject(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()
	everyServer := func(scope authz.Scope) authz.Grant {
		grant := authz.NewGrant(scope, authz.WildcardResource)
		grant.Selector[authz.SelectorKeyProjectID] = projectID
		return grant
	}

	manageBlocked := signedInWith(ctx, authCtx,
		authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeMCPCreate, projectID),
		everyServer(authz.ScopeMCPBlockedWrite),
	)
	result, err := listNewServerAudience(manageBlocked, ti, projectID)
	require.NoError(t, err)
	require.Equal(t, &gen.ResourceAudienceCreatorBlocks{Manage: true, Connect: false}, result.CreatorBlocks)

	connectBlocked := signedInWith(ctx, authCtx,
		authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeMCPCreate, projectID),
		everyServer(authz.ScopeMCPBlockedConnect),
	)
	result, err = listNewServerAudience(connectBlocked, ti, projectID)
	require.NoError(t, err)
	require.Equal(t, &gen.ResourceAudienceCreatorBlocks{Manage: false, Connect: true}, result.CreatorBlocks)
}

func TestService_ListResourceAudience_NewServerReportsManageBlockButNoRulesPastAReadBlock(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	projectID := seedProject(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()
	rolePrincipal := seedAudienceRole(t, ctx, ti, "engineering")
	seedGrant(t, ctx, ti.conn, authCtx.ActiveOrganizationID, rolePrincipal, authz.ScopeMCPConnect, authz.WildcardResource)
	readBlock := authz.NewGrant(authz.ScopeMCPBlockedRead, authz.WildcardResource)
	readBlock.Selector[authz.SelectorKeyProjectID] = projectID

	readBlocked := signedInWith(ctx, authCtx,
		authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID),
		authz.NewGrant(authz.ScopeMCPCreate, projectID),
		readBlock,
	)
	result, err := listNewServerAudience(readBlocked, ti, projectID)
	require.NoError(t, err)
	require.True(t, result.CreatorBlocks.Manage)
	require.Empty(t, result.Entries)
}

func TestService_ListResourceAudience_NewServerNeedsAccessToTheProjectsServers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	projectID := seedProject(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()
	orgReadOnly := signedInWith(ctx, authCtx, authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID))

	_, err := listNewServerAudience(orgReadOnly, ti, projectID)
	requireAudienceCode(t, err, oops.CodeForbidden)
}

func TestService_ListResourceAudience_NewServerInAnotherOrganizationIsNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)

	_, err := listNewServerAudience(ctx, ti, uuid.NewString())
	requireAudienceCode(t, err, oops.CodeNotFound)
}

func TestService_ListResourceAudience_NamesEitherAResourceOrAProject(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAccessService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	serverID := seedMCPServer(t, ctx, ti.conn, authCtx.ActiveOrganizationID)
	projectID := mcpServerProjectID(t, ctx, ti.conn, authCtx.ActiveOrganizationID, serverID)

	_, err := ti.service.ListResourceAudience(ctx, &gen.ListResourceAudiencePayload{
		ResourceKind: "mcp",
		ResourceID:   &serverID,
		ProjectID:    &projectID,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	requireAudienceCode(t, err, oops.CodeBadRequest)

	_, err = ti.service.ListResourceAudience(ctx, &gen.ListResourceAudiencePayload{
		ResourceKind: "mcp",
		ResourceID:   nil,
		ProjectID:    nil,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
	requireAudienceCode(t, err, oops.CodeBadRequest)
}

func listNewServerAudience(ctx context.Context, ti *testInstance, projectID string) (*gen.ResourceAudienceResult, error) {
	return ti.service.ListResourceAudience(ctx, &gen.ListResourceAudiencePayload{
		ResourceKind: "mcp",
		ResourceID:   nil,
		ProjectID:    &projectID,
		SessionToken: nil,
		ApikeyToken:  nil,
	})
}

func signedInWith(ctx context.Context, authCtx *contextvalues.AuthContext, grants ...authz.Grant) context.Context {
	ctx = contextvalues.WithValidatedGramSession(contextvalues.SetAuthContext(ctx, authCtx), authCtx, false)
	return authz.GrantsToContext(ctx, grants)
}

func seedAudienceRole(t *testing.T, ctx context.Context, ti *testInstance, slug string) urn.Principal {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	seedRole(t, ctx, ti.conn, authCtx.ActiveOrganizationID, workos.Role{
		ID:          uuid.NewString(),
		Name:        slug,
		Slug:        slug,
		Description: "",
		Type:        "OrganizationRole",
		CreatedAt:   "2026-01-01T00:00:00Z",
		UpdatedAt:   "2026-01-01T00:00:00Z",
	})
	return seededRolePrincipal(t, ctx, ti.conn, authCtx.ActiveOrganizationID, slug)
}

func requireAudienceCode(t *testing.T, err error, code oops.Code) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
}
