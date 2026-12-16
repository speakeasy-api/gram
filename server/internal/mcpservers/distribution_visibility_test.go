package mcpservers_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// Making a server public is governed by RBAC, not by Shadow MCP, so a
// remote-backed server may go public even while a block policy is on.
func TestUpdateMcpServer_DirectRemoteCanBecomePublicUnderABlockPolicy(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	created, remoteID := createDisabledRemoteServer(t, ctx, ti, *authCtx.ProjectID, "Private direct remote")
	_, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: created.ID, RemoteMcpServerID: &remoteID, Visibility: types.McpServerVisibility("private"),
	})
	require.NoError(t, err)
	seedBlockedDirectRemoteDistribution(t, ctx, ti, uuid.MustParse(created.ID))
	seedBlockingShadowMCPPolicy(t, ctx, ti)

	updated, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: created.ID, RemoteMcpServerID: &remoteID, Visibility: types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerVisibility("public"), updated.Visibility)
}

// Without a Shadow MCP block policy there is nothing to enforce, so a scoped
// direct-remote server may go public like any other server.
func TestUpdateMcpServer_DirectRemoteCanBecomePublicWithoutABlockPolicy(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	created, remoteID := createDisabledRemoteServer(t, ctx, ti, *authCtx.ProjectID, "Unpoliced direct remote")
	seedBlockedDirectRemoteDistribution(t, ctx, ti, uuid.MustParse(created.ID))

	updated, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: created.ID, RemoteMcpServerID: &remoteID, Visibility: types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerVisibility("public"), updated.Visibility)
}

func TestUpdateMcpServer_PublicDirectRemoteCanNarrowVisibility(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	created, remoteID := createDisabledRemoteServer(t, ctx, ti, *authCtx.ProjectID, "Public direct remote")
	_, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: created.ID, RemoteMcpServerID: &remoteID, Visibility: types.McpServerVisibility("public"),
	})
	require.NoError(t, err)
	seedBlockedDirectRemoteDistribution(t, ctx, ti, uuid.MustParse(created.ID))

	updated, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: created.ID, RemoteMcpServerID: &remoteID, Visibility: types.McpServerVisibility("private"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerVisibility("private"), updated.Visibility)
	updated, err = ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID: created.ID, RemoteMcpServerID: &remoteID, Visibility: types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	require.Equal(t, types.McpServerVisibility("disabled"), updated.Visibility)
}
