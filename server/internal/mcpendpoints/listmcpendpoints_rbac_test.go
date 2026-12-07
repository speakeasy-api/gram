package mcpendpoints_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestListMcpEndpoints_ToolsetBackedServerIsKeyedByItsToolset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := seedToolset(t, ctx, ti.conn, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "keyed-"+uuid.NewString()[:8])
	serverID := seedToolsetBackedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID, toolset.ID)
	require.NotEqual(t, toolset.ID, serverID)
	other := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	createEndpoint(t, ctx, ti, &serverID, nil, "toolset")
	createEndpoint(t, ctx, ti, &other, nil, "other")

	server := serverID.String()
	for name, grantID := range map[string]string{"toolset id": toolset.ID.String(), "server id": server} {
		readCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, grantID))

		filtered, filterErr := listEndpoints(readCtx, ti, &server, nil)
		all, listErr := listEndpoints(readCtx, ti, nil, nil)
		if name == "server id" {
			requireOopsCode(t, filterErr, oops.CodeForbidden)
			require.NoError(t, listErr)
			require.Empty(t, all.McpEndpoints, "grants name a toolset-backed server by its toolset")
			continue
		}
		require.NoError(t, filterErr)
		require.Len(t, filtered.McpEndpoints, 1)
		require.NoError(t, listErr)
		require.Len(t, all.McpEndpoints, 1)
		require.Equal(t, server, *all.McpEndpoints[0].McpServerID)
	}
}

func TestListMcpEndpoints_MetaEndpointsFollowTheMetaServerGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	readableMeta := seedMetaMcpServer(t, ctx, ti, *authCtx.ProjectID)
	otherMeta := seedMetaMcpServer(t, ctx, ti, *authCtx.ProjectID)
	createEndpoint(t, ctx, ti, nil, &readableMeta, "meta-readable")
	createEndpoint(t, ctx, ti, nil, &otherMeta, "meta-other")

	readCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, readableMeta.String()))

	meta := readableMeta.String()
	filtered, err := listEndpoints(readCtx, ti, nil, &meta)
	require.NoError(t, err)
	require.Len(t, filtered.McpEndpoints, 1)

	otherID := otherMeta.String()
	_, err = listEndpoints(readCtx, ti, nil, &otherID)
	requireOopsCode(t, err, oops.CodeForbidden)

	all, err := listEndpoints(readCtx, ti, nil, nil)
	require.NoError(t, err)
	require.Len(t, all.McpEndpoints, 1)
	require.Equal(t, meta, *all.McpEndpoints[0].MetaMcpServerID)
}

func TestListMcpEndpoints_UnknownServerAsksForEveryServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	readable := seedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID)
	otherProject := seedOtherProjectMcpFrontend(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()
	unknown := uuid.NewString()

	scoped := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPRead, readable.String()))
	projectWide := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeMCPRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   authz.WildcardResource,
		authz.SelectorKeyProjectID:    authCtx.ProjectID.String(),
	}))

	for _, id := range []string{otherProject, unknown} {
		_, err := listEndpoints(scoped, ti, &id, nil)
		requireOopsCode(t, err, oops.CodeForbidden)

		result, err := listEndpoints(projectWide, ti, &id, nil)
		require.NoError(t, err)
		require.Empty(t, result.McpEndpoints)
	}
}

func createEndpoint(t *testing.T, ctx context.Context, ti *testInstance, serverID *uuid.UUID, metaID *uuid.UUID, suffix string) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	var server, meta *string
	if serverID != nil {
		server = conv.PtrEmpty(serverID.String())
	}
	if metaID != nil {
		meta = conv.PtrEmpty(metaID.String())
	}
	_, err := ti.service.CreateMcpEndpoint(ctx, &gen.CreateMcpEndpointPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
		CustomDomainID:   nil,
		McpServerID:      server,
		MetaMcpServerID:  meta,
		Slug:             types.McpEndpointSlug(authCtx.OrganizationSlug + "-" + suffix + "-" + uuid.NewString()[:6]),
	})
	require.NoError(t, err)
}

func listEndpoints(ctx context.Context, ti *testInstance, serverID *string, metaID *string) (*gen.ListMcpEndpointsResult, error) {
	result, err := ti.service.ListMcpEndpoints(ctx, &gen.ListMcpEndpointsPayload{
		McpServerID:      serverID,
		MetaMcpServerID:  metaID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("list mcp endpoints: %w", err)
	}
	return result, nil
}
