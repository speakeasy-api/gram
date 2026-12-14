package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestUpdateMcpServer_SupportSessionMarketplaceAttachments(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.service.WithPublicationRequests(true)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)

	create := func(name string) gen.UpdateMcpServerPayload {
		backendID := seedUnproxiedMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
		server, err := ti.service.CreateMcpServer(withStaffEmail(t, ctx), &gen.CreateMcpServerPayload{
			Name: name, UnproxiedMcpServerID: &backendID, Visibility: types.McpServerVisibility("private"),
		})
		require.NoError(t, err)
		return gen.UpdateMcpServerPayload{
			ID: server.ID, UnproxiedMcpServerID: &backendID, Visibility: server.Visibility,
		}
	}
	attached, unattached := create("Attached server"), create("Unattached server")
	tx := testenv.BeginTx(t, ctx, ti.conn)
	attachment, err := plugins.AttachToDefaultPlugin(ctx, tx, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID, ProjectID: *authCtx.ProjectID,
		McpServerID: uuid.NullUUID{UUID: uuid.MustParse(attached.ID), Valid: true}, DisplayName: "Attached server",
	})
	require.NoError(t, err)
	require.NotNil(t, attachment)
	require.NoError(t, tx.Commit(ctx))

	q := pluginsrepo.New(ti.conn)
	connect := func() {
		_, err := q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
			ProjectID: *authCtx.ProjectID, OrganizationID: pgtype.Text{String: authCtx.ActiveOrganizationID, Valid: true},
			InstallationID: 1, RepoOwner: "owners", RepoName: "marketplace",
		})
		require.NoError(t, err)
	}
	publicationCount := func() int64 {
		count, err := testrepo.New(ti.conn).CountPublishOutboxRowsByTopic(ctx, testrepo.CountPublishOutboxRowsByTopicParams{
			OrganizationID: authCtx.ActiveOrganizationID, Topic: "gram.plugins.v1.PublicationRequested",
		})
		require.NoError(t, err)
		return count
	}
	update := func(ctx context.Context, payload gen.UpdateMcpServerPayload) *types.McpServer {
		server, err := ti.service.UpdateMcpServer(ctx, &payload)
		require.NoError(t, err)
		return server
	}

	connect()
	rename := attached
	rename.Name = new("Renamed attached server")
	_, err = ti.service.UpdateMcpServer(supportCtx, &rename)
	requireOopsCode(t, err, oops.CodeForbidden)
	disable := attached
	disable.Visibility = types.McpServerVisibility("disabled")
	_, err = ti.service.UpdateMcpServer(supportCtx, &disable)
	requireOopsCode(t, err, oops.CodeForbidden)

	// The connected marketplace does not block changes confined to runtime
	// configuration or to a server that no plugin carries.
	attached.EnvironmentID = new(seedEnvironment(t, ctx, ti, "support-runtime"))
	unchanged := update(supportCtx, attached)
	require.Equal(t, "Attached server", *unchanged.Name)
	require.Equal(t, attached.Visibility, unchanged.Visibility)
	require.Equal(t, attached.EnvironmentID, unchanged.EnvironmentID)
	unattached.Name = new("Renamed unattached server")
	require.Equal(t, unattached.Name, update(supportCtx, unattached).Name)
	require.Zero(t, publicationCount())

	require.NoError(t, q.DeleteGitHubConnection(ctx, *authCtx.ProjectID))
	rename.EnvironmentID = attached.EnvironmentID
	require.Equal(t, rename.Name, update(supportCtx, rename).Name)
	require.Zero(t, publicationCount())

	connect()
	rename.Name = new("Member rename")
	require.Equal(t, rename.Name, update(ctx, rename).Name)
	require.Equal(t, int64(1), publicationCount())
}
