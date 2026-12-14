package mcpendpoints_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestEndpointMutations_SupportSessionMarketplaceAttachments(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	serverID := seedMcpServerWithVisibility(t, ctx, ti.conn, *ac.ProjectID, "private")
	otherID := seedMcpServer(t, ctx, ti.conn, *ac.ProjectID)
	payload := &gen.CreateMcpEndpointPayload{McpServerID: new(serverID.String()), Slug: types.McpEndpointSlug(ac.OrganizationSlug + "-original")}
	endpoint, err := ti.service.CreateMcpEndpoint(ctx, payload)
	require.NoError(t, err)
	q := pluginsrepo.New(ti.conn)
	plugin, err := q.CreatePlugin(ctx, pluginsrepo.CreatePluginParams{OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID, Name: "Endpoint distribution", Slug: "endpoint-distribution"})
	require.NoError(t, err)
	_, err = q.AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{PluginID: plugin.ID, McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, DisplayName: "Endpoint", Policy: "required"})
	require.NoError(t, err)
	_, err = q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: *ac.ProjectID, OrganizationID: pgtype.Text{String: ac.ActiveOrganizationID, Valid: true},
		InstallationID: 1, RepoOwner: "owners", RepoName: "marketplace",
	})
	require.NoError(t, err)
	support := *ac
	support.IsAdmin = true
	support.SupportOrganizationID = ac.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
	payload.Slug = types.McpEndpointSlug(ac.OrganizationSlug + "-second")
	_, err = ti.service.CreateMcpEndpoint(supportCtx, payload)
	requireOopsCode(t, err, oops.CodeForbidden)
	update := &gen.UpdateMcpEndpointPayload{ID: endpoint.ID, McpServerID: new(otherID.String()), Slug: payload.Slug}
	_, err = ti.service.UpdateMcpEndpoint(supportCtx, update)
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, ti.service.DeleteMcpEndpoint(supportCtx, &gen.DeleteMcpEndpointPayload{ID: endpoint.ID}), oops.CodeForbidden)

	// Updating the attached address succeeds for the project user.
	updated, err := ti.service.UpdateMcpEndpoint(ctx, update)
	require.NoError(t, err)
	require.Equal(t, payload.Slug, updated.Slug)
	// Once rebound to an unattached server the same support session can delete it.
	require.NoError(t, ti.service.DeleteMcpEndpoint(supportCtx, &gen.DeleteMcpEndpointPayload{ID: endpoint.ID}))
}

func TestHostedEndpointMutations_SupportSessionMarketplaceAttachments(t *testing.T) {
	t.Parallel()
	ctx, f := newHostedAddressFixture(t, "pro")
	ac := f.authCtx
	q := pluginsrepo.New(f.ti.conn)
	_, err := q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: *ac.ProjectID, OrganizationID: pgtype.Text{String: ac.ActiveOrganizationID, Valid: true},
		InstallationID: 1, RepoOwner: "owners", RepoName: "marketplace",
	})
	require.NoError(t, err)
	attached, err := q.HasPluginMembershipForMCPServer(ctx, pluginsrepo.HasPluginMembershipForMCPServerParams{ProjectID: *ac.ProjectID, McpServerID: f.toolset.ID})
	require.NoError(t, err)
	require.True(t, attached)
	support := *ac
	support.IsAdmin = true
	support.SupportOrganizationID = ac.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
	_, err = f.ti.service.UpdateMcpEndpoint(supportCtx, f.payload(ac.OrganizationSlug+"-renamed", nil))
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Equal(t, f.endpoint.Slug, f.requireProjected(t, ctx).Slug)
}
