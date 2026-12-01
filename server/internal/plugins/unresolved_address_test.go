package plugins_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestPluginReadsReportServerWithNoUsableAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		unproxied    bool
		dropEndpoint bool
		mode         string
		wantReason   string
	}{
		{name: "private-only without a private address", mode: "private_only", wantReason: "This server is private-only and has no private address. Give it a private endpoint or allow public access."},
		{name: "no public endpoint", dropEndpoint: true, mode: "public_only", wantReason: "This server has no public address. Give it an endpoint."},
		{name: "unproxied set to private-only", unproxied: true, mode: "private_only", wantReason: "This server connects straight to its vendor, so it cannot be private-only. Allow public access."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := &mockGitHubPublisher{}
			ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)

			plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Mixed addresses"})
			require.NoError(t, err)
			good := createTestMcpServer(t, ctx, ti.conn, "Good API", mcpservers.VisibilityPublic)
			bad := createTestMcpServer(t, ctx, ti.conn, "Bad API", mcpservers.VisibilityPublic)
			if tc.unproxied {
				bad = createTestUnproxiedMcpServer(t, ctx, ti.conn, "Bad API", mcpservers.VisibilityPublic)
			}
			_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(good.idStr), Policy: "required"})
			require.NoError(t, err)
			badMember, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, McpServerID: conv.PtrEmpty(bad.idStr), Policy: "optional"})
			require.NoError(t, err)
			if tc.dropEndpoint {
				endpoints, err := mcpendpointsrepo.New(ti.conn).ListMCPEndpointsByMCPServerID(ctx, mcpendpointsrepo.ListMCPEndpointsByMCPServerIDParams{
					ProjectID: *ac.ProjectID, McpServerID: bad.id,
				})
				require.NoError(t, err)
				for _, e := range endpoints {
					_, err = mcpendpointsrepo.New(ti.conn).DeleteMCPEndpoint(ctx, mcpendpointsrepo.DeleteMCPEndpointParams{ID: e.ID, ProjectID: *ac.ProjectID})
					require.NoError(t, err)
				}
			}
			rows, err := testrepo.New(ti.conn).SetMCPServerNetworkAccessModeFixture(ctx, testrepo.SetMCPServerNetworkAccessModeFixtureParams{
				NetworkAccessMode: pgtype.Text{String: tc.mode, Valid: true}, ID: bad.id, ProjectID: *ac.ProjectID,
			})
			require.NoError(t, err)
			require.EqualValues(t, 1, rows)

			list, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
			require.NoError(t, err)
			var listed *gen.Plugin
			for _, p := range list.Plugins {
				if p.ID == plugin.ID {
					listed = p
				}
			}
			require.NotNil(t, listed)
			require.False(t, listed.AgentPluginsV1Compatible)
			requireAddressIssues(t, listed, badMember.ID, tc.wantReason)
			for _, srv := range listed.Servers {
				dump := fmt.Sprintf("%#v", *srv)
				require.NotContains(t, dump, "/mcp/")
				if bad.endpointSlug != "" {
					require.NotContains(t, dump, bad.endpointSlug)
				}
			}

			got, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
			require.NoError(t, err)
			requireAddressIssues(t, got, badMember.ID, tc.wantReason)

			_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
			var publishErr *oops.ShareableError
			require.ErrorAs(t, err, &publishErr)
			require.Equal(t, oops.CodeUnexpected, publishErr.Code)
			require.Nil(t, mock.lastPushedFiles)

			_, _, err = ti.service.DownloadPluginPackage(ctx, &gen.DownloadPluginPackagePayload{PluginID: plugin.ID, Platform: "claude"})
			var downloadErr *oops.ShareableError
			require.ErrorAs(t, err, &downloadErr)
			require.Equal(t, oops.CodeUnexpected, downloadErr.Code)
		})
	}
}

func requireAddressIssues(t *testing.T, plugin *gen.Plugin, badMemberID, wantReason string) {
	t.Helper()
	require.Len(t, plugin.Servers, 2)
	for _, srv := range plugin.Servers {
		if srv.ID == badMemberID {
			require.NotNil(t, srv.AddressIssue)
			require.Equal(t, wantReason, *srv.AddressIssue)
			continue
		}
		require.Nil(t, srv.AddressIssue)
	}
}
