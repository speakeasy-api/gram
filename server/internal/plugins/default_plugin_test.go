package plugins_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestSupportAutomaticPluginAttachment(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestPluginsService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := pluginSupportSessionContext(t, ctx)
	attach := func(serverID uuid.UUID) plugins.DefaultPluginAttachOutcome {
		t.Helper()
		tx := testenv.BeginTx(t, ctx, ti.conn)
		outcome, err := plugins.AttachToDefaultAndRolePluginsAuditedWithOutcome(support, tx, audit.NewLogger(), ac, plugins.AttachToDefaultPluginParams{
			OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID,
			McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, DisplayName: "Automatic server",
		}, nil)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
		return outcome
	}
	local := createTestMcpServerWithEndpoint(t, ctx, ti.conn, "Local server", mcpservers.VisibilityPublic, true)
	require.True(t, attach(local.id).Attached)

	_, err := pluginsrepo.New(ti.conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: *ac.ProjectID, OrganizationID: conv.ToPGText(ac.ActiveOrganizationID),
		InstallationID: 1, RepoOwner: "owner", RepoName: "package",
	})
	require.NoError(t, err)
	other := createTestMcpServerWithEndpoint(t, ctx, ti.conn, "Other server", mcpservers.VisibilityPublic, true)
	require.False(t, attach(other.id).Attached, "connected support writes skip automatic attachment without failing the server write")
	list, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	require.Len(t, list.Plugins, 1)
	require.Len(t, list.Plugins[0].Servers, 1)
}

func TestEnsureDefaultPlugin_CreatesWhenMissing(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	tx := testenv.BeginTx(t, ctx, ti.conn)

	result, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)
	require.True(t, result.Created)
	require.Equal(t, "Default", result.Plugin.Name)
	require.Equal(t, "default", result.Plugin.Slug)
	require.Equal(t, pgtype.Bool{Bool: true, Valid: true}, result.Plugin.IsDefault)

	// A freshly-created Default plugin in the org's default project (the test's
	// only, and thus oldest, project) is assigned to the org wildcard so it
	// delivers to everyone under agent.getPlugins' per-principal scoping.
	assignments, err := pluginsrepo.New(tx).ListPluginAssignments(ctx, pluginsrepo.ListPluginAssignmentsParams{PluginID: result.Plugin.ID, OrganizationID: authCtx.ActiveOrganizationID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	require.Len(t, assignments, 1)
	require.Equal(t, "*", assignments[0].PrincipalUrn)
}

// TestEnsureDefaultPlugin_NonDefaultProjectSeedsNoAudience pins that only the
// org's default project gets the org-wide audience: a Default plugin created in
// a second (non-default) project starts with no assignments, so enabling a
// server there doesn't auto-broadcast to the whole org.
func TestEnsureDefaultPlugin_NonDefaultProjectSeedsNoAudience(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// A second project created after the default one — its uuidv7 id sorts after
	// the org's original project, so it is not the default (oldest) project.
	other, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "second-project",
		Slug:           "second-project",
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)

	tx := testenv.BeginTx(t, ctx, ti.conn)

	result, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, other.ID)
	require.NoError(t, err)
	require.True(t, result.Created)

	assignments, err := pluginsrepo.New(tx).ListPluginAssignments(ctx, pluginsrepo.ListPluginAssignmentsParams{PluginID: result.Plugin.ID, OrganizationID: authCtx.ActiveOrganizationID, ProjectID: other.ID})
	require.NoError(t, err)
	require.Empty(t, assignments,
		"a non-default project's Default plugin starts with no audience")
}

func TestEnsureDefaultPlugin_ReturnsExistingWhenPresent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	// Separate transactions, each committed — mirrors the real calling
	// convention (one transaction per request) and exercises the savepoint
	// retry path across genuinely distinct transactions, not just one.
	tx1 := testenv.BeginTx(t, ctx, ti.conn)
	first, err := plugins.EnsureDefaultPlugin(ctx, tx1, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)
	require.True(t, first.Created)
	require.NoError(t, tx1.Commit(ctx))

	tx2 := testenv.BeginTx(t, ctx, ti.conn)
	second, err := plugins.EnsureDefaultPlugin(ctx, tx2, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)
	require.False(t, second.Created)
	require.Equal(t, first.Plugin.ID, second.Plugin.ID)
}

func TestEnsureDefaultPlugin_PromotesExistingDefaultSlugPlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	queries := pluginsrepo.New(ti.conn)

	// A plugin already occupies the "Default"/"default" name+slug (e.g.
	// created manually before this feature shipped) but isn't marked
	// is_default. CreateDefaultPlugin can never succeed for this project, so
	// EnsureDefaultPlugin must heal by promoting the existing plugin instead
	// of failing forever.
	existing, err := queries.CreatePlugin(ctx, pluginsrepo.CreatePluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "Default",
		Slug:           "default",
		Description:    pgtype.Text{},
	})
	require.NoError(t, err)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	result, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)
	require.False(t, result.Created)
	require.Equal(t, existing.ID, result.Plugin.ID)
	require.Equal(t, pgtype.Bool{Bool: true, Valid: true}, result.Plugin.IsDefault)
}

func TestAttachToDefaultPlugin_DisplayNameCollision_Uniquifies(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	queries := pluginsrepo.New(ti.conn)

	first := createTestMcpServer(t, ctx, ti.conn, "Attach Test Server", mcpservers.VisibilityPublic)
	tx1 := testenv.BeginTx(t, ctx, ti.conn)
	result, err := plugins.AttachToDefaultPlugin(ctx, tx1, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: first.id, Valid: true},
		DisplayName:    "Attach Test Server",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NoError(t, tx1.Commit(ctx))

	// A different mcp_server deriving the same display name must neither be
	// silently dropped nor block the attach (the caller's triggering action —
	// e.g. enabling the server — would fail with it): the name is uniquified
	// with the backend-id suffix instead.
	second := createTestMcpServer(t, ctx, ti.conn, "Attach Test Server 2", mcpservers.VisibilityPublic)
	tx2 := testenv.BeginTx(t, ctx, ti.conn)
	attached, err := plugins.AttachToDefaultPlugin(ctx, tx2, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: second.id, Valid: true},
		DisplayName:    "Attach Test Server",
	})
	require.NoError(t, err)
	require.NotNil(t, attached)
	require.NoError(t, tx2.Commit(ctx))

	idStr := second.id.String()
	require.Equal(t, fmt.Sprintf("Attach Test Server (%s)", idStr[len(idStr)-4:]), attached.Server.DisplayName)

	servers, err := queries.ListPluginServers(ctx, result.PluginID)
	require.NoError(t, err)
	require.Len(t, servers, 2, "both same-named servers must be attached")
}

func TestAttachToDefaultPlugin_SuffixedNameAlsoTaken_ProbesLadder(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	queries := pluginsrepo.New(ti.conn)

	first := createTestMcpServer(t, ctx, ti.conn, "Ladder Test Server", mcpservers.VisibilityPublic)
	tx1 := testenv.BeginTx(t, ctx, ti.conn)
	result, err := plugins.AttachToDefaultPlugin(ctx, tx1, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: first.id, Valid: true},
		DisplayName:    "Ladder Test Server",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NoError(t, tx1.Commit(ctx))

	// Occupy the backend-id-suffixed candidate too, the way a user renaming a
	// plugin server (UpdatePluginServer) can. A single derived candidate is
	// therefore not enough: the attach must keep probing rather than trip the
	// unique index and fail the caller's triggering action.
	second := createTestMcpServer(t, ctx, ti.conn, "Ladder Test Server 2", mcpservers.VisibilityPublic)
	idStr := second.id.String()
	suffix := idStr[len(idStr)-4:]

	squatter := createTestMcpServer(t, ctx, ti.conn, "Ladder Squatter", mcpservers.VisibilityPublic)
	_, err = queries.AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{
		PluginID:    result.PluginID,
		McpServerID: uuid.NullUUID{UUID: squatter.id, Valid: true},
		DisplayName: fmt.Sprintf("Ladder Test Server (%s)", suffix),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	tx2 := testenv.BeginTx(t, ctx, ti.conn)
	attached, err := plugins.AttachToDefaultPlugin(ctx, tx2, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: second.id, Valid: true},
		DisplayName:    "Ladder Test Server",
	})
	require.NoError(t, err)
	require.NotNil(t, attached)
	require.NoError(t, tx2.Commit(ctx))

	require.Equal(t, fmt.Sprintf("Ladder Test Server (%s 2)", suffix), attached.Server.DisplayName)

	servers, err := queries.ListPluginServers(ctx, result.PluginID)
	require.NoError(t, err)
	require.Len(t, servers, 3, "the attach must succeed alongside both occupied names")
}

func TestAttachToExistingDefaultPluginAudited_RejectsMissingDefaultPlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Missing Default", mcpservers.VisibilityPublic)
	tx := testenv.BeginTx(t, ctx, ti.conn)

	attached, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServer.id, "Missing Default")
	require.ErrorIs(t, err, plugins.ErrDefaultPluginNotFound)
	require.Nil(t, attached)
}

func TestAttachToExistingDefaultPluginAudited_AttachesAndAudits(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Platform Distribution", mcpservers.VisibilityPublic)
	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginServerAdd)
	require.NoError(t, err)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	defaultPlugin, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)
	attached, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServer.id, "Platform Distribution")
	require.NoError(t, err)
	require.NotNil(t, attached)
	require.False(t, attached.PluginCreated)
	require.Equal(t, defaultPlugin.Plugin.ID, attached.PluginID)
	require.Equal(t, mcpServer.id, attached.Server.McpServerID.UUID)
	require.NoError(t, tx.Commit(ctx))

	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginServerAdd)
	require.NoError(t, err)
	require.Equal(t, before+1, after)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionPluginServerAdd)
	require.NoError(t, err)
	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	expectedMcpServerURN := urn.NewMcpServer(mcpServer.id)
	require.Equal(t, expectedMcpServerURN.String(), metadata["mcp_server_urn"])
}

func TestAttachToExistingDefaultPluginAudited_NoOpsWithoutDuplicateAudit(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServer := createTestMcpServer(t, ctx, ti.conn, "Idempotent Distribution", mcpservers.VisibilityPublic)
	tx1 := testenv.BeginTx(t, ctx, ti.conn)
	_, err := plugins.EnsureDefaultPlugin(ctx, tx1, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)
	first, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx1, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServer.id, "Idempotent Distribution")
	require.NoError(t, err)
	require.NotNil(t, first)
	require.NoError(t, tx1.Commit(ctx))

	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginServerAdd)
	require.NoError(t, err)
	tx2 := testenv.BeginTx(t, ctx, ti.conn)
	second, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx2, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServer.id, "Idempotent Distribution")
	require.NoError(t, err)
	require.Nil(t, second)
	require.NoError(t, tx2.Commit(ctx))
	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionPluginServerAdd)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestAttachToExistingDefaultPluginAudited_RejectsUnpublishableMcpServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServer := createTestMcpServerWithEndpoint(t, ctx, ti.conn, "Disabled Distribution", mcpservers.VisibilityDisabled, true)
	tx := testenv.BeginTx(t, ctx, ti.conn)
	defaultPlugin, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)

	attached, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServer.id, "Disabled Distribution")
	require.ErrorIs(t, err, plugins.ErrMcpServerNotPublishable)
	require.Nil(t, attached)

	servers, err := pluginsrepo.New(tx).ListPluginServers(ctx, defaultPlugin.Plugin.ID)
	require.NoError(t, err)
	require.Empty(t, servers)
}

func TestAttachToExistingDefaultPluginAudited_RejectsEndpointlessMcpServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	mcpServer := createTestMcpServerWithEndpoint(t, ctx, ti.conn, "Endpointless Distribution", mcpservers.VisibilityPublic, false)
	tx := testenv.BeginTx(t, ctx, ti.conn)
	defaultPlugin, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	require.NoError(t, err)

	attached, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServer.id, "Endpointless Distribution")
	require.ErrorIs(t, err, plugins.ErrMcpServerNotPublishable)
	require.Nil(t, attached)

	servers, err := pluginsrepo.New(tx).ListPluginServers(ctx, defaultPlugin.Plugin.ID)
	require.NoError(t, err)
	require.Empty(t, servers)
}

func TestAttachToExistingDefaultPluginAudited_RejectsCrossProjectMcpServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	originalProjectID := *authCtx.ProjectID

	otherProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "other-project",
		Slug:           "other-project",
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	authCtx.ProjectID = &otherProject.ID
	otherCtx := contextvalues.SetAuthContext(ctx, authCtx)
	otherServer := createTestMcpServer(t, otherCtx, ti.conn, "Other Project Server", mcpservers.VisibilityPublic)
	authCtx.ProjectID = &originalProjectID
	ctx = contextvalues.SetAuthContext(ctx, authCtx)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	defaultPlugin, err := plugins.EnsureDefaultPlugin(ctx, tx, authCtx.ActiveOrganizationID, originalProjectID)
	require.NoError(t, err)
	attached, err := plugins.AttachToExistingDefaultPluginAudited(ctx, tx, audit.NewLogger(), authCtx, authCtx.ActiveOrganizationID, originalProjectID, otherServer.id, "Cross Project")
	require.ErrorIs(t, err, plugins.ErrMcpServerNotFoundForProject)
	require.Nil(t, attached)
	servers, err := pluginsrepo.New(tx).ListPluginServers(ctx, defaultPlugin.Plugin.ID)
	require.NoError(t, err)
	require.Empty(t, servers)
}

func TestListPluginPublishCandidates_IncludesNeverPublishedDefaultPlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	queries := pluginsrepo.New(ti.conn)

	// This project has a Default plugin but has never published — no
	// plugin_github_connections row and no plugins-mcp API key. It must
	// still show up as a candidate (the periodic safety net for a lost
	// initial-publish enqueue), with a real org member as the actor.
	_, err := queries.CreateDefaultPlugin(ctx, pluginsrepo.CreateDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
	})
	require.NoError(t, err)

	candidates, err := queries.ListPluginPublishCandidates(ctx, pluginsrepo.ListPluginPublishCandidatesParams{
		AfterProjectID: uuid.Nil,
		ResultLimit:    100,
	})
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, *authCtx.ProjectID, candidates[0].ProjectID)
	require.Equal(t, authCtx.ActiveOrganizationID, candidates[0].OrganizationID)
}

func TestListPluginPublishCandidates_ExcludesProjectWithoutDefaultPlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	queries := pluginsrepo.New(ti.conn)

	candidates, err := queries.ListPluginPublishCandidates(ctx, pluginsrepo.ListPluginPublishCandidatesParams{
		AfterProjectID: uuid.Nil,
		ResultLimit:    100,
	})
	require.NoError(t, err)
	require.Empty(t, candidates)
}

func TestListPluginPublishCandidates_IncludesConnectedProjectWithoutDefaultPlugin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	queries := pluginsrepo.New(ti.conn)

	// This project already published before the Default-plugin feature
	// shipped (a plugin_github_connections row exists) but has had no new
	// attach activity since, so it never got a Default plugin. It must not
	// silently drop out of the rollout just because is_default became part
	// of the candidate signal.
	_, err := queries.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID:                *authCtx.ProjectID,
		InstallationID:           12345,
		RepoOwner:                "test-org",
		RepoName:                 "test-project-plugins",
		PublishedMcpFingerprints: []byte(`{}`),
		PublishedHooksVersion:    pgtype.Text{String: "test-hooks-version", Valid: true},
	})
	require.NoError(t, err)
	marketplacetokenstest.Plant(t, ti.conn, *authCtx.ProjectID, "test-token")

	candidates, err := queries.ListPluginPublishCandidates(ctx, pluginsrepo.ListPluginPublishCandidatesParams{
		AfterProjectID: uuid.Nil,
		ResultLimit:    100,
	})
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, *authCtx.ProjectID, candidates[0].ProjectID)
	require.Equal(t, authCtx.ActiveOrganizationID, candidates[0].OrganizationID)
}

func TestPublishProject_NonMemberActorPublishesAsMember(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Actor Test"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "actor-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Actor Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)

	_, err = usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
		ID:          "user_foreign_org",
		Email:       "foreign-org-creator@example.test",
		DisplayName: "Foreign",
		PhotoUrl:    pgtype.Text{},
		Admin:       false,
	})
	require.NoError(t, err)

	mintedBy := func() []string {
		keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
		require.NoError(t, err)
		creators := make([]string, 0, len(keys))
		for _, key := range keys {
			if strings.HasPrefix(key.Name, "plugins-") {
				creators = append(creators, key.CreatedByUserID)
			}
		}
		return creators
	}

	// A user from another organization (a Speakeasy admin editing this one)
	// triggers the publish, but the keys it mints must belong to a member of
	// this organization or GetAPIKeyByKeyHash never finds them.
	result, err := ti.service.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: "user_foreign_org",
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: true,
	})
	require.NoError(t, err)
	require.False(t, result.Skipped)
	require.True(t, mock.pushFilesCalled)
	creators := mintedBy()
	require.NotEmpty(t, creators)
	for _, creator := range creators {
		require.Equal(t, authCtx.UserID, creator)
	}

	// The historical placeholder resolves the same way instead of being
	// refused.
	result, err = ti.service.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: "system",
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: false,
	})
	require.NoError(t, err)
	require.False(t, result.Skipped)
	for _, creator := range mintedBy() {
		require.Equal(t, authCtx.UserID, creator)
	}
}

func TestPublishProject_RejectsWhenOrganizationHasNoMember(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	require.NoError(t, testrepo.New(ti.conn).ForceSoftDeleteOrganizationUserRelationshipsFixture(ctx, authCtx.ActiveOrganizationID))

	_, err := ti.service.PublishProject(ctx, plugins.PublishProjectInput{
		ProjectID:       *authCtx.ProjectID,
		CreatedByUserID: authCtx.UserID,
		CommitMessage:   "Update plugin packages",
		SkipIfUnchanged: true,
	})
	require.ErrorIs(t, err, plugins.ErrPluginAPIKeyCreatorNotMember)
	require.False(t, mock.pushFilesCalled)
}
