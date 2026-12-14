package plugins_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestPluginsService_GetMarketplaceSettings_DefaultsWhenUnset(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	err := pluginsrepo.New(ti.conn).DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID)
	require.NoError(t, err)
	expectedDefault := defaultMarketplaceNameForTest(t, ctx, ti)

	result, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
	require.NoError(t, err)
	require.Nil(t, result.MarketplaceName)
	require.Equal(t, expectedDefault, result.DefaultName)
	require.Equal(t, expectedDefault, result.EffectiveName)
	require.False(t, result.ObservabilityEnabled, "a fresh marketplace requires explicit observability opt-in")
	require.True(t, strings.HasSuffix(expectedDefault, "-speakeasy"),
		"default %q must carry the -speakeasy suffix so two orgs at default don't collide", expectedDefault)
}

func TestPluginsService_UpdateMarketplaceSettings_SetsOverrideWithoutRepublish(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	name := "acme-custom"
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName: &name,
	})
	require.NoError(t, err)
	require.False(t, result.Republished, "no github connection exists, must not republish")
	require.NotNil(t, result.Settings.MarketplaceName)
	require.Equal(t, "acme-custom", *result.Settings.MarketplaceName)
	require.Equal(t, "acme-custom", result.Settings.EffectiveName)
	require.True(t, result.Settings.ObservabilityEnabled)

	// Round-trips through Get.
	got, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
	require.NoError(t, err)
	require.NotNil(t, got.MarketplaceName)
	require.Equal(t, "acme-custom", *got.MarketplaceName)
	require.Equal(t, "acme-custom", got.EffectiveName)
}

func TestPluginsService_UpdateMarketplaceSettings_EmptyClearsOverride(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	// Seed an override first.
	name := "old-name"
	_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: &name})
	require.NoError(t, err)

	// Clear by sending empty string.
	empty := ""
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: &empty})
	require.NoError(t, err)
	require.Nil(t, result.Settings.MarketplaceName, "empty input must clear the override")
	require.Equal(t, defaultMarketplaceNameForTest(t, ctx, ti), result.Settings.EffectiveName)
}

// defaultMarketplaceNameForTest computes the expected default marketplace name
// for the org used by a given test, mirroring the impl's resolution path.
func defaultMarketplaceNameForTest(t *testing.T, ctx context.Context, ti *testInstance) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgName, err := pluginsrepo.New(ti.conn).GetOrganizationName(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		orgName = authCtx.OrganizationSlug
	}
	// The test instance's project is its org's only (hence default) project, so
	// the default name is the bare org-derived one — the slug is ignored.
	return naming.MarketplaceName(orgName, "", true)
}

func TestPluginsService_UpdateMarketplaceSettings_RejectsInvalidName(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	for _, bad := range []string{"-leading", "trailing-", "Has Spaces", "UPPERCASE", "underscore_name"} {
		_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: &bad})
		require.Error(t, err, "expected rejection for %q", bad)

		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeBadRequest, oopsErr.Code, "input %q", bad)
	}
}

func TestPluginsService_UpdateMarketplaceSettings_ForbiddenWithoutOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	ctx = authz.GrantsToContext(ctx, nil)

	name := "acme-custom"
	_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: &name})
	require.Error(t, err)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestPluginsService_UpdateMarketplaceSettings_AutoRepublishesWhenConnected(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	// Establish a github connection by publishing once.
	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Mkt Test"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "mkt-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	// Reset push observations without erasing the repository whose existing
	// packages must be verified and preserved during the rename.
	mock.repoFiles = maps.Clone(mock.lastPushedFiles)
	mock.pushFilesCalled = false
	mock.lastPushedFiles = nil

	name := "renamed-marketplace"
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: &name})
	require.NoError(t, err)
	require.True(t, result.Republished, "expected republish when a github connection exists")
	require.True(t, mock.pushFilesCalled, "expected GitHub PushFiles to be called on republish")

	// The pushed marketplace.json should carry the new name.
	require.NotEmpty(t, mock.lastPushedFiles)
	raw, ok := mock.lastPushedFiles[".claude-plugin/marketplace.json"]
	require.True(t, ok, "missing claude marketplace.json in pushed files")
	var manifest struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(raw, &manifest))
	require.Equal(t, "renamed-marketplace", manifest.Name)
}

func TestPluginsService_UpdateMarketplaceSettings_DisablesObservabilityWithoutClearingName(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	name := "acme-custom"
	_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName: &name,
	})
	require.NoError(t, err)

	disabled := false
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		ObservabilityEnabled: &disabled,
	})
	require.NoError(t, err)
	require.False(t, result.Settings.ObservabilityEnabled)
	require.NotNil(t, result.Settings.MarketplaceName)
	require.Equal(t, "acme-custom", *result.Settings.MarketplaceName)

	got, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
	require.NoError(t, err)
	require.False(t, got.ObservabilityEnabled)
	require.Equal(t, "acme-custom", *got.MarketplaceName)
}

func TestPluginsService_UpdateMarketplaceSettings_OmitsObservabilityFromRepublish(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Mkt Test"})
	require.NoError(t, err)
	toolset := createTestToolset(t, ctx, ti.conn, "mkt-toolset")
	_, err = ti.service.AddPluginServer(ctx, &gen.AddPluginServerPayload{
		PluginID:    plugin.ID,
		ToolsetID:   conv.PtrEmpty(toolset.ID.String()),
		DisplayName: conv.PtrEmpty("Server"),
		Policy:      "required",
		SortOrder:   0,
	})
	require.NoError(t, err)
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	require.NotEmpty(t, mock.lastPushedFiles)
	var enabledManifest struct {
		Plugins []struct {
			Name string `json:"name"`
		} `json:"plugins"`
	}
	raw, ok := mock.lastPushedFiles[".claude-plugin/marketplace.json"]
	require.True(t, ok)
	require.NoError(t, json.Unmarshal(raw, &enabledManifest))
	require.GreaterOrEqual(t, len(enabledManifest.Plugins), 2, "observability + feature plugin")
	require.Contains(t, enabledManifest.Plugins[0].Name, "observability")

	disabled := false
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		ObservabilityEnabled: &disabled,
	})
	require.NoError(t, err)
	require.True(t, result.Republished)
	require.False(t, result.Settings.ObservabilityEnabled)

	raw, ok = mock.lastPushedFiles[".claude-plugin/marketplace.json"]
	require.True(t, ok)
	var disabledManifest struct {
		Plugins []struct {
			Name string `json:"name"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal(raw, &disabledManifest))
	require.Len(t, disabledManifest.Plugins, 1)
	require.NotContains(t, disabledManifest.Plugins[0].Name, "observability")

	for path := range mock.lastPushedFiles {
		require.NotContains(t, path, "observability", "disabled observability files must be omitted from the published tree: %s", path)
	}

	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.False(t, status.ObservabilityPublished)
	require.Nil(t, status.ClaudeObservabilityPlugin)
	require.Nil(t, status.CodexObservabilityPlugin)

	// With no hooks subtree to carry, a dashboard publish regenerates
	// everything and has no reason to read the existing repo.
	mock.getRepoFilesCalled = false
	_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	require.False(t, mock.getRepoFilesCalled, "a publish with nothing to carry must not fetch the existing repo")

	// Re-enabling republishes the subtree: the toggle is reversible, and a
	// disabled project's cleared hooks version makes this look like a first
	// hooks publish rather than an unchanged one that would be skipped.
	enabled := true
	result, err = ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		ObservabilityEnabled: &enabled,
	})
	require.NoError(t, err)
	require.True(t, result.Settings.ObservabilityEnabled)

	var reenabledManifest struct {
		Plugins []struct {
			Name string `json:"name"`
		} `json:"plugins"`
	}
	raw, ok = mock.lastPushedFiles[".claude-plugin/marketplace.json"]
	require.True(t, ok)
	require.NoError(t, json.Unmarshal(raw, &reenabledManifest))
	require.Len(t, reenabledManifest.Plugins, 2)
	require.Contains(t, reenabledManifest.Plugins[0].Name, "observability")

	status, err = ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, status.ObservabilityPublished)
	require.NotNil(t, status.ClaudeObservabilityPlugin)
	require.NotNil(t, status.CodexObservabilityPlugin)
}

// A settings save that lands on the values already stored has nothing to
// propagate, so it must not spend a marketplace commit on itself.
func TestPluginsService_UpdateMarketplaceSettings_SkipsRepublishWhenUnchanged(t *testing.T) {
	t.Parallel()

	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)

	_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)

	name := "acme-custom"
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName: &name,
	})
	require.NoError(t, err)
	require.True(t, result.Republished, "a real rename propagates to the marketplace")

	mock.pushFilesCalled = false
	result, err = ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName: &name,
	})
	require.NoError(t, err)
	require.False(t, result.Republished)
	require.False(t, mock.pushFilesCalled, "an unchanged re-save must not commit to the marketplace")
	require.Equal(t, "acme-custom", *result.Settings.MarketplaceName)
}

// The name and the observability toggle are written independently, so a
// rename must leave a project's disabled observability off — the mirror of
// TestPluginsService_UpdateMarketplaceSettings_DisablesObservabilityWithoutClearingName.
func TestPluginsService_UpdateMarketplaceSettings_RenameKeepsObservabilityDisabled(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)

	disabled := false
	_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		ObservabilityEnabled: &disabled,
	})
	require.NoError(t, err)

	name := "acme-renamed"
	result, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{
		MarketplaceName: &name,
	})
	require.NoError(t, err)
	require.False(t, result.Settings.ObservabilityEnabled)
	require.Equal(t, "acme-renamed", result.Settings.EffectiveName)

	got, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
	require.NoError(t, err)
	require.False(t, got.ObservabilityEnabled)
	require.Equal(t, "acme-renamed", *got.MarketplaceName)
}

// The shared publish endpoint cannot infer which setup card opened it. Its
// first publication must therefore stay MCP-only unless the project opted in.
func TestPluginsService_PublishPlugins_ObservabilityDefaultsPreserveOptIn(t *testing.T) {
	t.Parallel()
	for _, setting := range []string{"missing", "enabled", "disabled", "legacy", "null-before-publish", "null-after-publish", "legacy-null", "pre-split", "pre-split-disabled", "pre-fingerprint", "pre-fingerprint-disabled", "historical-carried", "historical-carried-disabled"} {
		t.Run(setting, func(t *testing.T) {
			t.Parallel()
			mock := &mockGitHubPublisher{}
			var historicalHooks map[string][]byte
			ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			switch setting {
			case "missing":
				err := pluginsrepo.New(ti.conn).DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID)
				require.NoError(t, err)
			case "disabled":
				disabled := false
				_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: &disabled})
				require.NoError(t, err)
			case "legacy", "legacy-null":
				// Publications predating the toggle had no settings row. Preserve their
				// existing hooks rather than removing an installed integration.
				_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
				require.NoError(t, err)
				err = pluginsrepo.New(ti.conn).DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID)
				require.NoError(t, err)
			}
			if strings.HasPrefix(setting, "pre-split") || strings.HasPrefix(setting, "pre-fingerprint") || strings.HasPrefix(setting, "historical-carried") {
				_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
				require.NoError(t, err)
				err = pluginsrepo.New(ti.conn).SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{
					ProjectID:   *ac.ProjectID,
					Fingerprint: pgtype.Text{String: "historical-publication", Valid: strings.HasPrefix(setting, "pre-split")},
				})
				require.NoError(t, err)
				if strings.HasPrefix(setting, "historical-carried") {
					historicalHooks = maps.Clone(mock.lastPushedFiles)
					err = pluginsrepo.New(ti.conn).SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{
						ProjectID: *ac.ProjectID, McpFingerprints: []byte(`{"_shared":"historical"}`), HooksVersion: pgtype.Text{Valid: true},
						HooksConfig: []byte(`{"published_marketplace_name":"historical-marketplace"}`),
					})
					require.NoError(t, err)
				}
				err = pluginsrepo.New(ti.conn).DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID)
				require.NoError(t, err)

				if strings.HasSuffix(setting, "-disabled") {
					disabled := false
					_, err = ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: &disabled})
					require.NoError(t, err)
				}
			}
			if strings.HasPrefix(setting, "null-") || setting == "legacy-null" {
				if setting != "legacy-null" {
					err := pluginsrepo.New(ti.conn).DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID)
					require.NoError(t, err)
				}
				if setting == "null-after-publish" {
					_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
					require.NoError(t, err)
				}
				name := "mcp-marketplace"
				updated, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: &name})
				require.NoError(t, err)
				require.Equal(t, setting == "legacy-null", updated.Settings.ObservabilityEnabled)
				stored, err := pluginsrepo.New(ti.conn).GetMarketplaceSettings(ctx, *ac.ProjectID)
				require.NoError(t, err)
				require.False(t, stored.ObservabilityEnabled.Valid, "name-only updates must leave the explicit observability choice unset")
			}
			enabled := setting == "enabled" || setting == "legacy" || setting == "legacy-null" || setting == "pre-split" || setting == "pre-fingerprint" || setting == "historical-carried"
			settings, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.Equal(t, enabled, settings.ObservabilityEnabled)

			for range 2 {
				_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
				require.NoError(t, err)
			}
			keys, err := keysrepo.New(ti.conn).ListAPIKeysByOrganization(ctx, ac.ActiveOrganizationID)
			require.NoError(t, err)
			hooksKeys := 0
			for _, key := range keys {
				if strings.HasPrefix(key.Name, "plugins-hooks-") {
					hooksKeys++
				}
			}
			if enabled {
				require.Positive(t, hooksKeys)
			} else if strings.HasSuffix(setting, "-disabled") {
				require.Equal(t, 1, hooksKeys, "opting out must not mint another hooks key")
			} else {
				require.Zero(t, hooksKeys, "MCP-only publishing must never mint a Hooks credential")
			}
			hasHooks := false
			for path := range mock.lastPushedFiles {
				if strings.Contains(path, "observability") {
					hasHooks = true
				}
			}
			require.Equal(t, enabled, hasHooks)
			if setting == "historical-carried" {
				for path, content := range historicalHooks {
					if strings.Contains(path, "observability") {
						require.Equal(t, content, mock.lastPushedFiles[path], "a historical rollout hold must carry the actual hooks artifact")
					}
				}
			}
			settings, err = ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.Equal(t, enabled, settings.ObservabilityEnabled, "publishing must preserve the explicit setting")
		})
	}
}

func TestPluginsService_FailedObservabilityPublishDoesNotAdvertisePackage(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"mcp-only", "removed-hooks"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mock := &mockGitHubPublisher{}
			ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			if name == "removed-hooks" {
				_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
				require.NoError(t, err)
				require.Positive(t, countPluginHooksKeys(t, ctx, ti.conn, ac.ActiveOrganizationID))
			}
			_, err := ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: new(false)})
			require.NoError(t, err)
			_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
			require.NoError(t, err)
			for path := range mock.lastPushedFiles {
				require.NotContains(t, path, "observability", "successful opt-out removed the package")
			}
			q := pluginsrepo.New(ti.conn)
			connection, err := q.GetGitHubConnection(ctx, *ac.ProjectID)
			require.NoError(t, err)
			require.Empty(t, connection.PublishedHooksVersion.String)
			require.NotNil(t, connection.PublishedMcpFingerprints)
			require.Contains(t, string(connection.PublishedHooksConfig), "published_marketplace_name")
			// Simulate rows published before authoritative absence was recorded.
			oldSnapshot, err := json.Marshal(map[string]string{"published_marketplace_name": naming.PublishedMarketplaceName(connection.PublishedHooksConfig)})
			require.NoError(t, err)
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: *ac.ProjectID, McpFingerprints: connection.PublishedMcpFingerprints, HooksConfig: oldSnapshot}))
			// The existing removal shape has old keys and a name-only config, just
			// like an unmarked historical carry. Neither proves a package remains.
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID))
			unset, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.False(t, unset.ObservabilityEnabled, "old publication keys must not infer consent after successful removal")
			verified, err := q.GetGitHubConnection(ctx, *ac.ProjectID)
			require.NoError(t, err)
			require.Contains(t, string(verified.PublishedHooksConfig), `"hooks_verified_absent": true`, "only a successful artifact read records absence")
			require.Empty(t, verified.PublishedHooksVersion.String)
			require.Equal(t, connection.UpdatedAt, verified.UpdatedAt)
			_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: *ac.ProjectID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Valid: true}})
			require.NoError(t, err)
			keysBeforeFailure := countPluginHooksKeys(t, ctx, ti.conn, ac.ActiveOrganizationID)
			mock.pushFilesErr = errors.New("publication failed")
			_, err = ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: new(true)})
			require.Error(t, err)
			settings, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.True(t, settings.ObservabilityEnabled, "desired policy survives a failed publication")
			status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
			require.NoError(t, err)
			require.Nil(t, status.ClaudeObservabilityPlugin)
			require.Nil(t, status.CursorObservabilityPlugin)
			require.Nil(t, status.CodexObservabilityPlugin)
			require.False(t, status.ObservabilityPublished)
			require.NotNil(t, status.VibeObservabilityAvailable, "standalone availability is separate from marketplace presence")
			_, body, installErr := ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
			require.Error(t, installErr)
			require.Nil(t, body)
			require.Equal(t, keysBeforeFailure, countPluginHooksKeys(t, ctx, ti.conn, ac.ActiveOrganizationID), "marketplace installer must not mint a key for an absent package")
			rows, err := agentrepo.New(ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			require.NotEmpty(t, rows)
			for _, row := range rows {
				require.False(t, row.ObservabilityEnabled, "devices must not require a removed package after failed reenabling")
			}
			mock.pushFilesErr = nil
			_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{IncludePausedPlugins: new(false)})
			require.NoError(t, err)
			rows, err = agentrepo.New(ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			require.NotEmpty(t, rows)
			for _, row := range rows {
				require.True(t, row.ObservabilityEnabled, "a successful retry makes the package deliverable")
			}
		})
	}
}

func TestPluginsService_MCPOnlyPublicationRecordsAuthoritativeAbsence(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"fresh-default-off", "disabled"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mock := &mockGitHubPublisher{}
			ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			q := pluginsrepo.New(ti.conn)
			if name == "fresh-default-off" {
				require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID))
			}
			const frozenName = "known-empty-marketplace"
			_, err := q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: *ac.ProjectID, SetMarketplaceName: true, MarketplaceName: pgtype.Text{String: frozenName, Valid: true}})
			require.NoError(t, err)
			_, err = ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
			require.NoError(t, err)
			if name == "disabled" {
				_, err = ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: new(false)})
				require.NoError(t, err)
			}
			stored, err := q.GetGitHubConnection(ctx, *ac.ProjectID)
			require.NoError(t, err)
			require.Empty(t, stored.PublishedHooksVersion.String)
			var snapshot struct {
				Absent bool `json:"hooks_verified_absent"`
			}
			require.NoError(t, json.Unmarshal(stored.PublishedHooksConfig, &snapshot))
			require.True(t, snapshot.Absent, "the successful publication itself proves absence")
			require.Equal(t, frozenName, naming.PublishedMarketplaceName(stored.PublishedHooksConfig))
			choice, err := q.GetMarketplaceSettings(ctx, *ac.ProjectID)
			require.NoError(t, err)
			require.Equal(t, name == "disabled", choice.ObservabilityEnabled.Valid)
			require.False(t, choice.ObservabilityEnabled.Bool)
			// Even without a desired choice, new publications must not be mistaken for
			// historical carries or reinterpreted from later repository edits.
			require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID))
			mock.getRepoFilesCalled = false
			mock.getRepoFilesErr = errors.New("recovery read must not be attempted")
			mock.repoFiles = map[string][]byte{"unexpected-observability/hooks/hooks.json": []byte(`{}`)}
			status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
			require.NoError(t, err)
			require.False(t, status.ObservabilityPublished)
			settings, err := ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.False(t, settings.ObservabilityEnabled)
			require.Equal(t, frozenName, settings.EffectiveName)
			require.False(t, mock.getRepoFilesCalled, "known-absent publications never attempt historical recovery")
		})
	}
}

func TestPluginsService_MCPOnlyThenExplicitObservabilityPublication(t *testing.T) {
	t.Parallel()
	mock := &mockGitHubPublisher{}
	ctx, ti := newTestPluginsServiceWithGitHub(t, mock)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	q := pluginsrepo.New(ti.conn)
	require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, *ac.ProjectID))
	keysBefore := countPluginHooksKeys(t, ctx, ti.conn, ac.ActiveOrganizationID)
	_, err := ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
	require.NoError(t, err)
	require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, ti.conn, ac.ActiveOrganizationID))
	stored, err := q.GetGitHubConnection(ctx, *ac.ProjectID)
	require.NoError(t, err)
	require.Empty(t, stored.PublishedHooksVersion.String)
	require.NotEmpty(t, stored.PublishedMcpFingerprints, "the marketplace is already published")
	rows, err := agentrepo.New(ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
	require.NoError(t, err)
	for _, row := range rows {
		require.False(t, row.ObservabilityEnabled, "MCP-only publication must not advertise hooks")
	}
	_, err = ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: new(true)})
	require.NoError(t, err)
	require.Equal(t, keysBefore+1, countPluginHooksKeys(t, ctx, ti.conn, ac.ActiveOrganizationID))
	stored, err = q.GetGitHubConnection(ctx, *ac.ProjectID)
	require.NoError(t, err)
	current, err := plugins.CurrentHooksGeneratorVersion()
	require.NoError(t, err)
	require.Equal(t, strconv.Itoa(current), stored.PublishedHooksVersion.String)
	orgName := naming.PublishedHooksOrgName(stored.PublishedHooksConfig)
	slug := naming.ObservabilitySlug(orgName)
	for _, prefix := range []string{slug + "/", "cursor-plugins/" + slug + "-cursor/", slug + "-codex/", slug + "-opencode/", slug + "-copilot/", slug + "-openclaw/", slug + "-pi/"} {
		found := false
		for path := range mock.lastPushedFiles {
			found = found || strings.HasPrefix(path, prefix)
		}
		require.True(t, found, "normal first hooks publication must include %s", prefix)
	}
	status, err := ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
	require.NoError(t, err)
	require.True(t, status.ObservabilityPublished)
}
