package plugins_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

//nolint:paralleltest // The publisher fixture records mutable state.
func TestGetPublishStatus_OmitsMarketplaceURLForImpersonatedSessions(t *testing.T) {
	publisher := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, publisher)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Support status"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "support-status-server")
	toolsetID := toolset.ID.String()
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{PluginID: plugin.ID, ToolsetID: &toolsetID, Policy: "required"})
	require.NoError(t, err)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	baseline, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.NotNil(t, baseline.MarketplaceURL)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	legacyCtx := contextvalues.WithValidatedGramSession(ctx, authCtx, true)
	require.True(t, contextvalues.IsLegacyImpersonatedSession(legacyCtx))

	for _, tc := range []struct {
		name string
		run  func() (*gen.PublishStatusResult, error)
	}{
		{"support session", func() (*gen.PublishStatusResult, error) {
			return ti.service.GetPublishStatus(pluginSupportSessionContext(t, ctx), &gen.GetPublishStatusPayload{})
		}},
		{"legacy impersonated session", func() (*gen.PublishStatusResult, error) {
			return ti.service.GetPublishStatus(legacyCtx, &gen.GetPublishStatusPayload{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, err := tc.run()
			require.NoError(t, err)
			require.True(t, status.Connected)
			require.Equal(t, baseline.RepoURL, status.RepoURL)
			require.Equal(t, baseline.LastPublishedAt, status.LastPublishedAt)
			require.Nil(t, status.MarketplaceURL, "the bearer install URL outlives the session")
		})
	}
}
