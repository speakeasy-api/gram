package mcpendpoints_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestListMcpEndpoints_Empty(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	result, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Empty(t, result.McpEndpoints)
}

func TestListMcpEndpoints_Multiple(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServerID := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	for _, name := range []string{"alpha", "beta"} {
		_, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
			CustomDomainID:   nil,
			McpServerID:      conv.PtrEmpty(mcpServerID),
			Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-" + name),
		})
		require.NoError(t, err)
	}

	result, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, result.McpEndpoints, 2)
}

func TestListMcpEndpoints_FilteredByFrontend(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	frontendA := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	frontendB := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	for _, tc := range []struct {
		frontend, suffix string
	}{
		{frontendA, "a-one"},
		{frontendA, "a-two"},
		{frontendB, "b-one"},
	} {
		_, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
			CustomDomainID:   nil,
			McpServerID:      conv.PtrEmpty(tc.frontend),
			Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-" + tc.suffix),
		})
		require.NoError(t, err)
	}

	// Filter to frontend A: expect only its two slugs.
	result, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      &frontendA,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, result.McpEndpoints, 2)
	for _, s := range result.McpEndpoints {
		require.NotNil(t, s.McpServerID)
		require.Equal(t, frontendA, *s.McpServerID)
	}
}

func TestListMcpEndpoints_FilteredByFrontend_Empty(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// Frontend exists but has no slugs; filter returns empty without error.
	mcpServerID := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()

	result, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      &mcpServerID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Empty(t, result.McpEndpoints)
}

func TestListMcpEndpoints_FilteredByFrontend_InvalidID(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	bad := "not-a-uuid"
	_, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      &bad,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestListMcpEndpoints_NoGrantsListsNothing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	serverID := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	_, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		CustomDomainID:   nil,
		McpServerID:      conv.PtrEmpty(serverID),
		Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-hidden"),
	})
	require.NoError(t, err)

	ctx = withExactAuthzGrants(t, ctx, ti.conn)

	result, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Empty(t, result.McpEndpoints)

	_, err = ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      &serverID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestListMcpEndpoints_ReadOnOneServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	readable := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	other := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	for _, tc := range []struct{ server, suffix string }{
		{readable, "readable"},
		{other, "other"},
	} {
		_, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
			CustomDomainID:   nil,
			McpServerID:      conv.PtrEmpty(tc.server),
			Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-" + tc.suffix),
		})
		require.NoError(t, err)
	}

	readCtx := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   readable,
		authz.SelectorKeyProjectID:    authCtx.ProjectID.String(),
	}))

	filtered, err := ti.service.ListMcpEndpoints(readCtx, &gen.ListMcpEndpointsPayload{
		McpServerID:      &readable,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, filtered.McpEndpoints, 1)
	require.Equal(t, readable, *filtered.McpEndpoints[0].McpServerID)

	_, err = ti.service.ListMcpEndpoints(readCtx, &gen.ListMcpEndpointsPayload{
		McpServerID:      &other,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	all, err := ti.service.ListMcpEndpoints(readCtx, &gen.ListMcpEndpointsPayload{
		McpServerID:      nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, all.McpEndpoints, 1)
	require.Equal(t, readable, *all.McpEndpoints[0].McpServerID)
}
