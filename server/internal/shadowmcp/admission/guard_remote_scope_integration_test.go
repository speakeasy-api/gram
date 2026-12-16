package admission

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	mcprepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	remoterepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// seedToolsetServer adds an MCP server backed by a toolset rather than a remote
// MCP source.
func seedToolsetServer(t *testing.T, fixture admissionFixture) uuid.UUID {
	t.Helper()
	ctx := t.Context()
	toolset, err := toolsetsrepo.New(fixture.conn).CreateToolset(ctx, toolsetsrepo.CreateToolsetParams{
		OrganizationID: fixture.orgID, ProjectID: fixture.projectID, Name: "Toolset", Slug: "toolset-" + uuid.NewString()[:8],
		Description: pgtype.Text{}, DefaultEnvironmentSlug: pgtype.Text{},
	})
	require.NoError(t, err)
	server, err := mcprepo.New(fixture.conn).CreateMCPServer(ctx, mcprepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: fixture.projectID, Name: conv.ToPGText("Toolset MCP"), Slug: conv.ToPGText("toolset-mcp"), Visibility: "private",
		RemoteMcpServerID: uuid.NullUUID{}, EnvironmentID: uuid.NullUUID{}, UserSessionIssuerID: uuid.NullUUID{},
		TunneledMcpServerID: uuid.NullUUID{}, ToolsetID: uuid.NullUUID{UUID: toolset.ID, Valid: true}, UnproxiedMcpServerID: uuid.NullUUID{}, ToolVariationsGroupID: uuid.NullUUID{}, NetworkAccessMode: pgtype.Text{},
	})
	require.NoError(t, err)
	return server.ID
}

func seedAssignedPlugin(t *testing.T, fixture admissionFixture, slug string) uuid.UUID {
	t.Helper()
	plugin, err := pluginsrepo.New(fixture.conn).CreatePlugin(t.Context(), pluginsrepo.CreatePluginParams{
		OrganizationID: fixture.orgID, ProjectID: fixture.projectID, Name: slug, Slug: slug, Description: pgtype.Text{},
	})
	require.NoError(t, err)
	_, err = pluginsrepo.New(fixture.conn).AddPluginAssignment(t.Context(), pluginsrepo.AddPluginAssignmentParams{
		OrganizationID: fixture.orgID, PluginID: plugin.ID, PrincipalUrn: "role:developers",
	})
	require.NoError(t, err)
	return plugin.ID
}

// TestGuardScopesEveryRemoteBackedServer proves admission covers a
// remote-backed server however it was added, with no Platform MCP setup
// record, and leaves a server with another backend alone.
func TestGuardScopesEveryRemoteBackedServer(t *testing.T) {
	t.Parallel()
	fixture := newAdmissionFixture(t)
	remoteServerID, _ := seedAdmissionRemote(t, fixture)
	toolsetServerID := seedToolsetServer(t, fixture)
	seedBlockingPolicy(t, fixture)
	pluginID := seedAssignedPlugin(t, fixture, "scoped")

	tx := testenv.BeginTx(t, t.Context(), fixture.conn)
	guard := NewGuard()
	require.ErrorIs(t, guard.CheckAttachment(t.Context(), tx, fixture.orgID, fixture.projectID, pluginID, remoteServerID), ErrApprovalRequired)
	require.NoError(t, guard.CheckAttachment(t.Context(), tx, fixture.orgID, fixture.projectID, pluginID, toolsetServerID))
}

// TestGuardFailsClosedWhenTheRemoteSourceIsGone proves a remote-backed server
// whose source was removed is refused as incomplete rather than treated as
// out of scope.
func TestGuardFailsClosedWhenTheRemoteSourceIsGone(t *testing.T) {
	t.Parallel()
	fixture := newAdmissionFixture(t)
	serverID, remoteID := seedAdmissionRemote(t, fixture)
	pluginID := seedAssignedPlugin(t, fixture, "orphaned")
	_, err := remoterepo.New(fixture.conn).DeleteServer(t.Context(), remoterepo.DeleteServerParams{ID: remoteID, ProjectID: fixture.projectID})
	require.NoError(t, err)

	gateway, err := metamcprepo.New(fixture.conn).CreateMetaMCPServer(t.Context(), metamcprepo.CreateMetaMCPServerParams{
		OrganizationID: fixture.orgID, ProjectID: fixture.projectID, Name: "Unshared gateway", Visibility: "private",
	})
	require.NoError(t, err)

	tx := testenv.BeginTx(t, t.Context(), fixture.conn)
	guard := NewGuard()
	require.ErrorIs(t, guard.CheckAttachment(t.Context(), tx, fixture.orgID, fixture.projectID, pluginID, serverID), ErrUnavailable)
	require.ErrorIs(t, guard.CheckGatewayMemberAddition(t.Context(), tx, fixture.orgID, fixture.projectID, gateway.ID, serverID), ErrUnavailable, "even a gateway no plugin carries yet")
}

// TestGuardRemoteURLEditChecksOnlyEnabledServers proves a remote source URL
// edit is judged for the servers that would serve it: a disabled server is
// skipped until it is turned back on, and a public server shared with no
// plugin needs nothing, since making a server public is governed by RBAC.
func TestGuardRemoteURLEditChecksOnlyEnabledServers(t *testing.T) {
	t.Parallel()
	fixture := newAdmissionFixture(t)
	serverID, remoteID := seedAdmissionRemote(t, fixture)
	seedBlockingPolicy(t, fixture)
	pluginID := seedAssignedPlugin(t, fixture, "retained")
	_, err := pluginsrepo.New(fixture.conn).AddPluginServer(t.Context(), pluginsrepo.AddPluginServerParams{
		PluginID: pluginID, McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, DisplayName: "Retained", Policy: "required", SortOrder: 0,
	})
	require.NoError(t, err)
	guard := NewGuard()

	setServerVisibility(t, fixture, serverID, "disabled")
	tx := testenv.BeginTx(t, t.Context(), fixture.conn)
	require.NoError(t, guard.CheckRemoteTarget(t.Context(), tx, fixture.orgID, fixture.projectID, remoteID, "https://mcp.example.test/edited"))
	require.NoError(t, tx.Rollback(t.Context()))

	setServerVisibility(t, fixture, serverID, "private")
	tx = testenv.BeginTx(t, t.Context(), fixture.conn)
	require.ErrorIs(t, guard.CheckRemoteTarget(t.Context(), tx, fixture.orgID, fixture.projectID, remoteID, "https://mcp.example.test/edited"), ErrApprovalRequired)
	require.NoError(t, tx.Rollback(t.Context()))

	// A public server on the same source, shared with no plugin, while the
	// attached one is disabled again.
	setServerVisibility(t, fixture, serverID, "disabled")
	_, err = mcprepo.New(fixture.conn).CreateMCPServer(t.Context(), mcprepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: fixture.projectID, Name: conv.ToPGText("Public MCP"), Slug: conv.ToPGText("public-mcp"), Visibility: "public",
		RemoteMcpServerID: uuid.NullUUID{UUID: remoteID, Valid: true}, EnvironmentID: uuid.NullUUID{}, UserSessionIssuerID: uuid.NullUUID{},
		TunneledMcpServerID: uuid.NullUUID{}, ToolsetID: uuid.NullUUID{}, UnproxiedMcpServerID: uuid.NullUUID{}, ToolVariationsGroupID: uuid.NullUUID{}, NetworkAccessMode: pgtype.Text{},
	})
	require.NoError(t, err)
	tx = testenv.BeginTx(t, t.Context(), fixture.conn)
	require.NoError(t, guard.CheckRemoteTarget(t.Context(), tx, fixture.orgID, fixture.projectID, remoteID, "https://mcp.example.test/edited"))
}

func setServerVisibility(t *testing.T, fixture admissionFixture, serverID uuid.UUID, visibility string) {
	t.Helper()
	require.NoError(t, testrepo.New(fixture.conn).SetMCPServerVisibilityFixture(t.Context(), testrepo.SetMCPServerVisibilityFixtureParams{Visibility: visibility, ID: serverID, ProjectID: fixture.projectID}))
}

// TestGuardChecksTheBackendAServerSwitchesTo proves a backend change is judged
// by the backend the server moves to: moving an attached server onto a remote
// source needs approval, and moving it off one does not.
func TestGuardChecksTheBackendAServerSwitchesTo(t *testing.T) {
	t.Parallel()
	fixture := newAdmissionFixture(t)
	remoteServerID, _ := seedAdmissionRemote(t, fixture)
	toolsetServerID := seedToolsetServer(t, fixture)
	seedBlockingPolicy(t, fixture)
	pluginID := seedAssignedPlugin(t, fixture, "switching")
	for _, serverID := range []uuid.UUID{remoteServerID, toolsetServerID} {
		_, err := pluginsrepo.New(fixture.conn).AddPluginServer(t.Context(), pluginsrepo.AddPluginServerParams{
			PluginID: pluginID, McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, DisplayName: serverID.String(), Policy: "required", SortOrder: 0,
		})
		require.NoError(t, err)
	}

	tx := testenv.BeginTx(t, t.Context(), fixture.conn)
	guard := NewGuard()
	require.ErrorIs(t, guard.CheckMCPServerTarget(t.Context(), tx, fixture.orgID, fixture.projectID, toolsetServerID, "https://mcp.example.test/new", true), ErrApprovalRequired)
	require.NoError(t, guard.CheckMCPServerTarget(t.Context(), tx, fixture.orgID, fixture.projectID, remoteServerID, "", true))
	require.ErrorIs(t, guard.CheckMCPServerTarget(t.Context(), tx, fixture.orgID, fixture.projectID, remoteServerID, "", false), ErrApprovalRequired)
}
