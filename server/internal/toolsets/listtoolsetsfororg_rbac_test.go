package toolsets_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/toolsets"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestToolsetsService_ListToolsetsForOrg_RBAC(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	readable := createMinimalPrivateToolset(t, ctx, ti, "org-list-readable")
	hidden := createMinimalPrivateToolset(t, ctx, ti, "org-list-hidden")

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgID := authCtx.ActiveOrganizationID
	orgRead := authz.Grant{Scope: authz.ScopeOrgRead, Selector: authz.NewSelector(authz.ScopeOrgRead, orgID)}
	orgAdmin := authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, orgID)}
	readGrant := authz.Grant{Scope: authz.ScopeMCPRead, Selector: authz.NewSelector(authz.ScopeMCPRead, readable.ID)}
	connectGrant := authz.Grant{Scope: authz.ScopeMCPConnect, Selector: authz.NewSelector(authz.ScopeMCPConnect, readable.ID)}

	listIDs := func(t *testing.T, ctx context.Context) []string {
		t.Helper()
		result, err := ti.service.ListToolsetsForOrg(ctx, &gen.ListToolsetsForOrgPayload{SessionToken: nil, ApikeyToken: nil})
		require.NoError(t, err)
		ids := make([]string, 0, len(result.Toolsets))
		for _, ts := range result.Toolsets {
			ids = append(ids, ts.ID)
		}
		return ids
	}

	t.Run("organization reader without mcp:read lists nothing", func(t *testing.T) {
		t.Parallel()
		ctx := authztest.WithExactGrants(t, ctx, orgRead)
		require.Empty(t, listIDs(t, ctx))
	})

	t.Run("organization reader lists the toolsets it can read", func(t *testing.T) {
		t.Parallel()
		ctx := authztest.WithExactGrants(t, ctx, orgRead, readGrant)
		require.ElementsMatch(t, []string{readable.ID}, listIDs(t, ctx))
	})

	t.Run("organization reader lists the toolsets it can connect to", func(t *testing.T) {
		t.Parallel()
		ctx := authztest.WithExactGrants(t, ctx, orgRead, connectGrant)
		require.ElementsMatch(t, []string{readable.ID}, listIDs(t, ctx))
	})

	t.Run("organization admin lists every toolset", func(t *testing.T) {
		t.Parallel()
		ctx := authztest.WithExactGrants(t, ctx, orgAdmin, readGrant)
		require.ElementsMatch(t, []string{readable.ID, hidden.ID}, listIDs(t, ctx))
	})

	t.Run("admin of another organization lists only readable toolsets", func(t *testing.T) {
		t.Parallel()
		otherAdmin := authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, "org_other")}
		ctx := authztest.WithExactGrants(t, ctx, orgRead, otherAdmin, readGrant)
		require.ElementsMatch(t, []string{readable.ID}, listIDs(t, ctx))
	})

	t.Run("caller without org:read is refused", func(t *testing.T) {
		t.Parallel()
		ctx := authztest.WithExactGrants(t, ctx, readGrant)
		_, err := ti.service.ListToolsetsForOrg(ctx, &gen.ListToolsetsForOrgPayload{SessionToken: nil, ApikeyToken: nil})
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	})
}

func TestToolsetsService_ListToolsetsForOrg_ConnectOnlyTools(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	dep := createPetstoreDeployment(t, ctx, ti)
	tools, err := testrepo.New(ti.conn).ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(tools), 2)

	created, err := ti.service.CreateToolset(ctx, &gen.CreateToolsetPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		Name:                   "connect only tools",
		Description:            nil,
		ToolUrns:               []string{tools[0].ToolUrn.String(), tools[1].ToolUrn.String()},
		ResourceUrns:           nil,
		DefaultEnvironmentSlug: nil,
		ProjectSlugInput:       nil,
	})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgID := authCtx.ActiveOrganizationID

	toolNames := func(t *testing.T, ctx context.Context) []string {
		t.Helper()
		result, err := ti.service.ListToolsetsForOrg(ctx, &gen.ListToolsetsForOrgPayload{SessionToken: nil, ApikeyToken: nil})
		require.NoError(t, err)
		require.Len(t, result.Toolsets, 1)
		require.Equal(t, created.ID, result.Toolsets[0].ID)
		names := make([]string, 0, len(result.Toolsets[0].Tools))
		for _, tool := range result.Toolsets[0].Tools {
			names = append(names, tool.Name)
		}
		return names
	}

	orgRead := authz.Grant{Scope: authz.ScopeOrgRead, Selector: authz.NewSelector(authz.ScopeOrgRead, orgID)}
	all := toolNames(t, authztest.WithExactGrants(t, ctx, orgRead, authz.Grant{Scope: authz.ScopeMCPRead, Selector: authz.NewSelector(authz.ScopeMCPRead, created.ID)}))
	require.Len(t, all, 2)

	t.Run("connect grant limited to one tool lists the server without tools", func(t *testing.T) {
		t.Parallel()
		connectOne := authz.Grant{Scope: authz.ScopeMCPConnect, Selector: authz.Selector{"resource_kind": "mcp", "resource_id": created.ID, "tool": all[0]}}
		ctx := authztest.WithExactGrants(t, ctx, orgRead, connectOne)
		require.Empty(t, toolNames(t, ctx))
	})

	t.Run("connect grant limited by disposition lists the server without tools", func(t *testing.T) {
		t.Parallel()
		connectReadOnly := authz.Grant{Scope: authz.ScopeMCPConnect, Selector: authz.Selector{"resource_kind": "mcp", "resource_id": created.ID, "disposition": authz.DispositionReadOnly}}
		ctx := authztest.WithExactGrants(t, ctx, orgRead, connectReadOnly)
		require.Empty(t, toolNames(t, ctx))
	})

	t.Run("connect grant on the whole server lists every tool", func(t *testing.T) {
		t.Parallel()
		connectAll := authz.Grant{Scope: authz.ScopeMCPConnect, Selector: authz.NewSelector(authz.ScopeMCPConnect, created.ID)}
		ctx := authztest.WithExactGrants(t, ctx, orgRead, connectAll)
		require.ElementsMatch(t, all, toolNames(t, ctx))
	})
}
