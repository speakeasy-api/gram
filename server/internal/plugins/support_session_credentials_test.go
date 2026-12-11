package plugins_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

// pluginSupportSessionContext returns ctx as a validated support session for
// the active organization.
func pluginSupportSessionContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	supportAuth := *authCtx
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	return supportCtx
}

// otherOrganizationSupportContext returns ctx for a platform admin whose
// support session targets a different organization.
func otherOrganizationSupportContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	ownOrgAuth := *authCtx
	ownOrgAuth.IsAdmin = true
	ownOrgAuth.SupportOrganizationID = "other-organization"
	ownOrgCtx := contextvalues.WithValidatedSupportSession(ctx, &ownOrgAuth)
	require.False(t, contextvalues.IsSupportSession(ownOrgCtx))
	return ownOrgCtx
}

func countOrganizationAPIKeys(t *testing.T, ctx context.Context, ti *testInstance) int {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, authCtx.ActiveOrganizationID)
	require.NoError(t, err)
	return len(keys)
}

func requireForbidden(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestPluginCredentialIssuance_RefusesSupportSession(t *testing.T) {
	t.Parallel()

	t.Run("download observability plugin", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestPluginsService(t)
		before := countOrganizationAPIKeys(t, ctx, ti)

		result, body, err := ti.service.DownloadObservabilityPlugin(pluginSupportSessionContext(t, ctx), &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
		requireForbidden(t, err)
		require.Nil(t, result)
		require.Nil(t, body)
		require.Equal(t, before, countOrganizationAPIKeys(t, ctx, ti))
	})

	t.Run("rotate observability credential", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestPluginsService(t)
		_, _, err := ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
		require.NoError(t, err)
		before := listHooksKeys(t, ctx, ti.conn)
		require.Len(t, before, 1)
		beforeCount := countOrganizationAPIKeys(t, ctx, ti)

		result, err := ti.service.RotateObservabilityCredential(pluginSupportSessionContext(t, ctx), rotateObservabilityPayload("revoke_immediately"))
		requireForbidden(t, err)
		require.Nil(t, result)
		require.Equal(t, beforeCount, countOrganizationAPIKeys(t, ctx, ti))
		after := listHooksKeys(t, ctx, ti.conn)
		require.Len(t, after, 1)
		require.Equal(t, before[0].ID, after[0].ID, "the existing hooks key stays live")
	})

	t.Run("download codex install script", func(t *testing.T) {
		t.Parallel()
		mock := &mockGitHubPublisher{}
		ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)

		_, err := pluginsrepo.New(ti.conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
			ProjectID:                *authCtx.ProjectID,
			InstallationID:           12345,
			RepoOwner:                "test-owner",
			RepoName:                 "test-marketplace",
			PublishedMcpFingerprints: []byte(`{}`),
			PublishedHooksVersion:    conv.ToPGTextEmpty(""),
			PublishedHooksConfig:     nil,
		})
		require.NoError(t, err)
		require.NoError(t, pluginsrepo.New(ti.conn).InsertPluginRepositoryBinding(ctx, pluginsrepo.InsertPluginRepositoryBindingParams{
			ProjectID: *authCtx.ProjectID, RepositoryID: mockGitHubRepositoryIDs.Add(1), RepoOwner: "test-owner", RepoName: "test-marketplace", InstallationID: 12345,
		}))
		marketplacetokenstest.Plant(t, ti.conn, *authCtx.ProjectID, "marketplace-token")
		before := countOrganizationAPIKeys(t, ctx, ti)

		result, body, err := ti.service.DownloadCodexInstallScript(pluginSupportSessionContext(t, ctx), &gen.DownloadCodexInstallScriptPayload{})
		requireForbidden(t, err)
		require.Nil(t, result)
		require.Nil(t, body)
		require.Equal(t, before, countOrganizationAPIKeys(t, ctx, ti))
	})

	t.Run("claude web observability plugin", func(t *testing.T) {
		t.Parallel()
		ctx, ti := newTestPluginsService(t)
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		before := countOrganizationAPIKeys(t, ctx, ti)

		archive, err := ti.service.ClaudeWebObservabilityPlugin(pluginSupportSessionContext(t, ctx), authCtx.ActiveOrganizationID, authCtx.OrganizationSlug, *authCtx.ProjectID, *authCtx.ProjectSlug, authCtx.UserID)
		requireForbidden(t, err)
		require.Nil(t, archive)
		require.Equal(t, before, countOrganizationAPIKeys(t, ctx, ti))
	})

	t.Run("publish plugins", func(t *testing.T) {
		t.Parallel()
		mock := &mockGitHubPublisher{}
		ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
		plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Support Publish"})
		require.NoError(t, err)
		toolset := createTestToolset(t, ctx, ti.conn, "support-publish-toolset")
		_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
			PluginID:    plugin.ID,
			ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
			DisplayName: conv.PtrEmpty("Test Server"),
			Policy:      "required",
			SortOrder:   0,
		})
		require.NoError(t, err)
		before := countOrganizationAPIKeys(t, ctx, ti)

		result, err := ti.service.PublishPlugins(pluginSupportSessionContext(t, ctx), &gen.PublishPluginsPayload{
			GithubUsernames:  []string{"octocat"},
			SessionToken:     nil,
			ProjectSlugInput: nil,
		})
		requireForbidden(t, err)
		require.Nil(t, result)
		require.False(t, mock.createRepoCalled)
		require.False(t, mock.pushFilesCalled)
		require.Equal(t, before, countOrganizationAPIKeys(t, ctx, ti))
	})
}

func TestPluginCredentialIssuance_AllowsAdminWithSupportSessionOnAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	before := countOrganizationAPIKeys(t, ctx, ti)

	_, body, err := ti.service.DownloadObservabilityPlugin(otherOrganizationSupportContext(t, ctx), &gen.DownloadObservabilityPluginPayload{Platform: "claude"})
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Equal(t, before+1, countOrganizationAPIKeys(t, ctx, ti))
}
