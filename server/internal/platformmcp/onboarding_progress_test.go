package platformmcp

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// The checklist is the first step not done yet. A member's only step is
// connecting. A server added in the dashboard has nothing to check; one
// registered through the Platform MCP needs a current ready check until it is
// shared.
func TestOnboardingProgressStages(t *testing.T) {
	t.Parallel()

	server := &platformrepo.ListPlatformMCPOnboardingServerCandidatesRow{ID: uuid.New(), ProjectID: uuid.New(), ProjectName: "Project", ProjectSlug: "project", Name: "Tickets", Slug: "tickets"}
	plugin := &platformrepo.GetPlatformMCPOnboardingPluginRow{ID: uuid.New(), Slug: "support", Name: "Support"}
	ready := &Readiness{State: ReadinessReady, Fresh: true}
	expired := &Readiness{State: ReadinessReady, Fresh: false}
	failing := &Readiness{State: ReadinessUnreachable, Fresh: true}
	active := ConnectionAuthStateActive

	for name, test := range map[string]struct {
		facts onboardingFacts
		admin bool
		want  string
	}{
		"not connected":                      {facts: onboardingFacts{ConnectionAuthState: ConnectionAuthStateNotConnected}, admin: true, want: onboardingProgressConnect},
		"reauthorization required":           {facts: onboardingFacts{ConnectionAuthState: ConnectionAuthStateReauthorizationRequired, Server: server}, admin: true, want: onboardingProgressConnect},
		"no server":                          {facts: onboardingFacts{ConnectionAuthState: active}, admin: true, want: onboardingProgressAddServer},
		"failed check":                       {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: failing}, admin: true, want: onboardingProgressCheckServer},
		"never checked":                      {facts: onboardingFacts{ConnectionAuthState: active, Server: server}, admin: true, want: onboardingProgressShare},
		"check expired":                      {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: expired}, admin: true, want: onboardingProgressShare},
		"ready, not shared":                  {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: ready}, admin: true, want: onboardingProgressShare},
		"shared":                             {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: ready, Plugin: plugin}, admin: true, want: onboardingProgressComplete},
		"shared, fresh check failed":         {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: failing, Plugin: plugin}, admin: true, want: onboardingProgressCheckServer},
		"shared, failed check expired":       {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: &Readiness{State: ReadinessUnreachable, Fresh: false}, Plugin: plugin}, admin: true, want: onboardingProgressCheckServer},
		"shared stays complete after expiry": {facts: onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: expired, Plugin: plugin}, admin: true, want: onboardingProgressComplete},
		"connected member":                   {facts: onboardingFacts{ConnectionAuthState: active}, admin: false, want: onboardingProgressComplete},
		"unconnected member":                 {facts: onboardingFacts{ConnectionAuthState: ConnectionAuthStateNotConnected}, admin: false, want: onboardingProgressConnect},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := onboardingProgress(true, "https://app.example.test/platform-mcp", test.facts, test.admin)
			require.Equal(t, test.want, got.Stage)
		})
	}

	disabled := onboardingProgress(false, "https://app.example.test/platform-mcp", onboardingFacts{ConnectionAuthState: ConnectionAuthStateNotConnected}, true)
	require.False(t, disabled.Enabled)
	require.Nil(t, disabled.Server)
	require.False(t, disabled.ServerSetUp)
	require.Empty(t, disabled.ReadinessState, "no check reads as empty, not as unavailable")

	shown := onboardingProgress(true, "", onboardingFacts{ConnectionAuthState: active, Server: server, Readiness: ready, Plugin: plugin, AwaitingManualSync: true, OrganizationShared: true}, true)
	require.Equal(t, "project", shown.Server.ProjectSlug)
	require.Equal(t, "tickets", shown.Server.Slug)
	require.True(t, shown.ServerSetUp)
	require.Equal(t, "ready", shown.ReadinessState)
	require.Equal(t, "fresh", shown.ReadinessFreshness)
	require.Equal(t, "support", shown.Plugin.Slug)
	require.True(t, shown.Plugin.AwaitingManualSync)
	require.True(t, shown.OrganizationSetupComplete)
}

// Progress is read from what exists now: the server, its readiness and the
// plugin carrying it. A member learns only about their own connection.
func TestReadOnboardingFactsIsLive(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_onboarding_progress")
	require.NoError(t, err)
	principal, project, _ := seedReadyDirectRemoteDistributionTarget(t, ctx, conn)
	service := &ManagementService{db: conn, authz: authz.NewEngine(testenv.NewLogger(t), conn, authztest.ChallengeLoggingAlwaysDisabled, nil)}
	now := time.Now().UTC()

	admin := signedInAs(ctx, principal, true)
	facts, err := service.readOnboardingFacts(admin, principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	require.NotNil(t, facts.Server, "the registered remote server is the newest server the administrator can read")
	require.Equal(t, project.Slug, facts.Server.ProjectSlug)
	require.NotNil(t, facts.Readiness)
	require.Equal(t, ReadinessReady, facts.Readiness.State)
	require.Nil(t, facts.Plugin)
	require.False(t, facts.OrganizationShared)

	plugin := seedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Support", "support")
	_, err = pluginsrepo.New(conn).AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{PluginID: plugin.ID, McpServerID: uuid.NullUUID{UUID: facts.Server.ID, Valid: true}, DisplayName: facts.Server.Name, Policy: "required", SortOrder: 0})
	require.NoError(t, err)

	shared, err := service.readOnboardingFacts(admin, principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	require.NotNil(t, shared.Plugin)
	require.Equal(t, "support", shared.Plugin.Slug)
	require.True(t, shared.OrganizationShared)

	member, err := service.readOnboardingFacts(signedInAs(ctx, principal, false), principal.OrganizationID, principal.UserID, false, now)
	require.NoError(t, err)
	require.Equal(t, ConnectionAuthStateActive, member.ConnectionAuthState)
	require.Nil(t, member.Server, "a member learns nothing about the organization's servers")
	require.Nil(t, member.Plugin)
	require.False(t, member.OrganizationShared, "a member learns nothing about the organization's plugins")

	sharedServer, err := mcpserversrepo.New(conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: shared.Server.ID, ProjectID: project.ID})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: "disabled", ID: shared.Server.ID, ProjectID: project.ID}))
	disabled, err := service.readOnboardingFacts(admin, principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	if disabled.Server != nil {
		require.NotEqual(t, shared.Server.ID, disabled.Server.ID, "a disabled server is never shown")
	}
	require.False(t, disabled.OrganizationShared, "a disabled server in a plugin does not complete the organization's setup")
	require.NoError(t, testrepo.New(conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: sharedServer.Visibility, ID: shared.Server.ID, ProjectID: project.ID}))

	_, err = projectsrepo.New(conn).DeleteProject(ctx, project.ID)
	require.NoError(t, err)
	deleted, err := service.readOnboardingFacts(admin, principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	require.Nil(t, deleted.Server)
	require.False(t, deleted.OrganizationShared, "a server shared in a deleted project does not complete the organization's setup")
}

// The server shown is the newest one the caller may read: read access is
// checked on each server, not its project, and a disabled server is skipped.
func TestReadOnboardingFactsPicksTheNewestReadableEnabledServer(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_onboarding_server_pick")
	require.NoError(t, err)
	principal, project, _ := seedReadyDirectRemoteDistributionTarget(t, ctx, conn)
	service := &ManagementService{db: conn, authz: authz.NewEngine(testenv.NewLogger(t), conn, authztest.ChallengeLoggingAlwaysDisabled, nil)}
	now := time.Now().UTC()

	registered, err := service.readOnboardingFacts(signedInAs(ctx, principal, true), principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	require.NotNil(t, registered.Server)
	older := seedOnboardingServerLike(t, ctx, conn, project, registered.Server.ID, "older-readable", "")
	newer := seedOnboardingServerLike(t, ctx, conn, project, registered.Server.ID, "newer-denied", "")
	seedOnboardingServerLike(t, ctx, conn, project, registered.Server.ID, "newest-disabled", "disabled")

	admin, err := service.readOnboardingFacts(signedInAs(ctx, principal, true), principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	require.NotNil(t, admin.Server)
	require.Equal(t, newer, admin.Server.ID, "a disabled server never wins")
	require.Nil(t, admin.Readiness)

	readsOlderOnly := authz.GrantsToContext(signedInAs(ctx, principal, false), []authz.Grant{authz.NewGrant(authz.ScopeProjectRead, project.ID.String()), authz.NewGrant(authz.ScopeMCPRead, older.String())})
	limited, err := service.readOnboardingFacts(readsOlderOnly, principal.OrganizationID, principal.UserID, true, now)
	require.NoError(t, err)
	require.NotNil(t, limited.Server)
	require.Equal(t, older, limited.Server.ID, "project read does not reveal a server the caller cannot read")
}

// seedOnboardingServerLike adds a server backed by the same remote MCP server
// as source. Servers are created in call order, so a later one is newer.
func seedOnboardingServerLike(t *testing.T, ctx context.Context, conn *pgxpool.Pool, project ResolvedProject, sourceID uuid.UUID, slug string, visibility string) uuid.UUID {
	t.Helper()
	servers := mcpserversrepo.New(conn)
	source, err := servers.GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: sourceID, ProjectID: project.ID})
	require.NoError(t, err)
	if visibility == "" {
		visibility = source.Visibility
	}
	created, err := servers.CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    uuid.New(),
		ProjectID:             project.ID,
		Name:                  pgtype.Text{String: slug, Valid: true},
		Slug:                  pgtype.Text{String: slug, Valid: true},
		EnvironmentID:         uuid.NullUUID{},
		UserSessionIssuerID:   uuid.NullUUID{},
		RemoteMcpServerID:     source.RemoteMcpServerID,
		TunneledMcpServerID:   uuid.NullUUID{},
		ToolsetID:             uuid.NullUUID{},
		UnproxiedMcpServerID:  uuid.NullUUID{},
		ToolVariationsGroupID: uuid.NullUUID{},
		Visibility:            visibility,
		NetworkAccessMode:     pgtype.Text{},
	})
	require.NoError(t, err)
	return created.ID
}
