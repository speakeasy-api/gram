package plugins_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestPluginConfigWritesSupportSession_Connected(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	ti.service.WithPublicationRequests(true)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Connected plugin"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "existing-server")
	setTestToolsetVisibility(t, ctx, ti.conn, toolset, mcpservers.VisibilityPublic)
	server, err := ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID: plugin.ID, ToolsetID: new(toolset.ID.String()), Policy: "required",
	})
	require.NoError(t, err)
	otherToolset := createTestToolset(t, ctx, ti.conn, "another-server")
	setTestToolsetVisibility(t, ctx, ti.conn, otherToolset, mcpservers.VisibilityPublic)
	role := createTestRolePrincipal(t, ctx, ti, "connected-role")
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	before, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	outboxBefore := countProjectPublicationRequests(t, ctx, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	auditQueries := auditrepo.New(ti.conn)
	auditFilter := auditrepo.ListAuditLogsParams{OrganizationID: ac.ActiveOrganizationID, IncludeInternalEvents: true}
	auditBefore, err := auditQueries.ListAuditLogs(ctx, auditFilter)
	require.NoError(t, err)
	signalsBefore := ti.publisher.captured()
	mock.pushFilesCalled = false
	support := pluginSupportSessionContext(t, ctx)

	_, err = ti.service.CreatePlugin(support, &gen.CreatePluginPayload{Name: "Not created"})
	requireForbidden(t, err)
	_, err = ti.service.UpdatePlugin(support, &gen.UpdatePluginPayload{ID: plugin.ID, Name: "Not renamed", Slug: plugin.Slug})
	requireForbidden(t, err)
	_, err = ti.service.AddPluginServer(support, &gen.AddPluginServerPayload{
		PluginID: plugin.ID, ToolsetID: new(otherToolset.ID.String()), Policy: "required",
	})
	requireForbidden(t, err)
	_, err = ti.service.UpdatePluginServer(support, &gen.UpdatePluginServerPayload{
		ID: server.ID, PluginID: plugin.ID, DisplayName: "Not renamed", Policy: "optional",
	})
	requireForbidden(t, err)
	requireForbidden(t, ti.service.RemovePluginServer(support, &gen.RemovePluginServerPayload{ID: server.ID, PluginID: plugin.ID}))
	_, err = ti.service.SetPluginAssignments(support, &gen.SetPluginAssignmentsPayload{PluginID: plugin.ID, PrincipalUrns: []string{role}})
	requireForbidden(t, err)
	requireForbidden(t, ti.service.DeletePlugin(support, &gen.DeletePluginPayload{ID: plugin.ID}))

	// An authorized read must not create and publish a Default plugin on a
	// legacy project while the request is running as a support session.
	list, err := ti.service.ListPlugins(support, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	require.Len(t, list.Plugins, 1)
	require.Equal(t, plugin.ID, list.Plugins[0].ID)
	after, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, outboxBefore, countProjectPublicationRequests(t, ctx, ti))
	auditAfter, err := auditQueries.ListAuditLogs(ctx, auditFilter)
	require.NoError(t, err)
	require.Equal(t, auditBefore, auditAfter)
	require.Equal(t, signalsBefore, ti.publisher.captured())
	require.False(t, mock.pushFilesCalled)

	updated, err := ti.service.UpdatePlugin(otherOrganizationSupportContext(t, ctx), &gen.UpdatePluginPayload{ID: plugin.ID, Name: "Admin update", Slug: plugin.Slug})
	require.NoError(t, err)
	require.Equal(t, "Admin update", updated.Name)
	require.Equal(t, outboxBefore+1, countProjectPublicationRequests(t, ctx, ti))
	require.Len(t, ti.publisher.captured(), len(signalsBefore)+1)
}

func TestPluginConfigWritesSupportSession_Unconnected(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestPluginsServiceWithGitHub(t, &mockGitHubPublisher{})
	ti.service.WithPublicationRequests(true)
	support := pluginSupportSessionContext(t, ctx)

	plugin, err := ti.service.CreatePlugin(support, &gen.CreatePluginPayload{Name: "Unconnected plugin"})
	require.NoError(t, err)
	list, err := ti.service.ListPlugins(support, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	require.Len(t, list.Plugins, 2, "unconnected projects can still lazily create a Default plugin")
	updated, err := ti.service.UpdatePlugin(support, &gen.UpdatePluginPayload{ID: plugin.ID, Name: "Support update", Slug: plugin.Slug})
	require.NoError(t, err)
	require.Equal(t, "Support update", updated.Name)
	require.Empty(t, ti.publisher.captured(), "no legacy publish may be queued from an impersonated write")
	require.Zero(t, countProjectPublicationRequests(t, ctx, ti))
}

func TestPluginConfigWritesSupportSession_WaitsForFirstConnection(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestPluginsServiceWithLockTimeout(t, 100*time.Millisecond)
	ti.service.WithPublicationRequests(true)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := pluginSupportSessionContext(t, ctx)
	payload := &gen.CreatePluginPayload{Name: "Concurrent plugin"}

	// Model the transaction that publishes the connection row for the first
	// time. While it is in flight the write must not proceed based on the
	// old, unconnected state.
	tx := testenv.BeginTx(t, ctx, ti.conn)
	q := pluginsrepo.New(tx)
	require.NoError(t, q.LockPluginRepositoryBinding(ctx, *ac.ProjectID))
	_, err := q.UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: *ac.ProjectID, OrganizationID: conv.ToPGText(ac.ActiveOrganizationID),
		InstallationID: 1, RepoOwner: "owners", RepoName: "marketplace",
	})
	require.NoError(t, err)

	_, err = ti.service.CreatePlugin(support, payload)
	testenv.RequireLockNotAvailable(t, err)
	require.NoError(t, tx.Commit(ctx))
	_, err = ti.service.CreatePlugin(support, payload)
	requireForbidden(t, err)
	require.Zero(t, countProjectPublicationRequests(t, ctx, ti))
}

func TestFirstPublishSnapshotsCommittedSupportEdit(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	f := newAutoSyncFixtureFor(t, ctx, ti, mock)
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Before support edit"})
	require.NoError(t, err)
	f.addServer(t, ctx, plugin, "snapshot-server", "Snapshot server", 0)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	tx := testenv.BeginTx(t, ctx, ti.conn)
	require.NoError(t, configwrite.Require(pluginSupportSessionContext(t, ctx), tx, ac.ActiveOrganizationID, *ac.ProjectID))
	_, err = pluginsrepo.New(tx).UpdatePlugin(ctx, pluginsrepo.UpdatePluginParams{
		ID: uuid.MustParse(plugin.ID), OrganizationID: ac.ActiveOrganizationID, ProjectID: *ac.ProjectID,
		Name: "After support edit", Slug: plugin.Slug, Description: conv.ToPGText("Committed support edit"),
	})
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() {
		_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("first publication returned before the edit committed: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("first publisher did not complete")
	}
	var manifest struct {
		Description string `json:"description"`
	}
	require.NoError(t, json.Unmarshal(mock.lastPushedFiles[plugin.Slug+"/.claude-plugin/plugin.json"], &manifest))
	require.Equal(t, "Committed support edit", manifest.Description)
}

func TestListPluginsDoesNotWaitForOptionalBackfill(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestPluginsServiceWithLockTimeout(t, 100*time.Millisecond)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := pluginSupportSessionContext(t, ctx)
	listUnderLock := func() *gen.ListPluginsResult {
		t.Helper()
		tx := testenv.BeginTx(t, ctx, ti.conn)
		require.NoError(t, pluginsrepo.New(tx).LockPluginRepositoryBinding(ctx, *ac.ProjectID))
		defer func() { _ = tx.Rollback(ctx) }()
		list, err := ti.service.ListPlugins(support, &gen.ListPluginsPayload{})
		require.NoError(t, err)
		return list
	}
	require.Empty(t, listUnderLock().Plugins, "contended optional backfill is skipped")
	list, err := ti.service.ListPlugins(support, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	require.Len(t, list.Plugins, 1)
	require.Equal(t, list.Plugins[0].ID, listUnderLock().Plugins[0].ID, "an existing Default plugin does not require the lock")
}

func countProjectPublicationRequests(t *testing.T, ctx context.Context, ti *testInstance) int64 {
	t.Helper()
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	count, err := testrepo.New(ti.conn).CountPublishOutboxRowsByTopic(ctx, testrepo.CountPublishOutboxRowsByTopicParams{
		OrganizationID: ac.ActiveOrganizationID, Topic: "gram.plugins.v1.PublicationRequested",
	})
	require.NoError(t, err)
	return count
}
