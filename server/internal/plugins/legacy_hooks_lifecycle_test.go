package plugins_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func makeAmbiguousLegacyHooks(t *testing.T, ctx context.Context, f *autoSyncFixture, explicitTrue bool) pluginsrepo.PluginGithubConnection {
	t.Helper()
	q := pluginsrepo.New(f.ti.conn)
	old, err := q.GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	snapshot, err := json.Marshal(map[string]string{"published_marketplace_name": naming.PublishedMarketplaceName(old.PublishedHooksConfig)})
	require.NoError(t, err)
	require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: old.PublishedMcpFingerprints, HooksVersion: pgtype.Text{Valid: true}, HooksConfig: snapshot}))
	require.NoError(t, q.DeleteMarketplaceSettingsFixture(ctx, f.projectID))
	if explicitTrue {
		_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: f.projectID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Bool: true, Valid: true}})
		require.NoError(t, err)
	}
	return old
}

func TestLegacyHooksOrdinaryMCPNamesDoNotDeterminePresence(t *testing.T) {
	t.Parallel()
	for _, withHooks := range []bool{true, false} {
		t.Run(map[bool]string{true: "with-hooks", false: "mcp-only"}[withHooks], func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "ordinary-observability")
			if !withHooks {
				_, err := f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: new(false)})
				require.NoError(t, err)
			}
			ordinary, err := f.ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Database Observability", Slug: new("database-observability")})
			require.NoError(t, err)
			f.addServer(t, ctx, ordinary, "ordinary-observability-server", "Database server", 0)
			_, err = f.ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
			require.NoError(t, err)
			makeAmbiguousLegacyHooks(t, ctx, f, false)
			_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
			require.NoError(t, err)
			require.NotEmpty(t, f.mock.lastPushedFiles["database-observability/.mcp.json"])
			settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.Equal(t, withHooks, settings.ObservabilityEnabled)
		})
	}
}

func TestLegacyHooksRenamedIdentityAndOverrideClear(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"status", "settings", "automatic", "clear-override", "already-cleared", "explicit-true", "explicit-true-settings"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "renamed-hooks")
			original := makeAmbiguousLegacyHooks(t, ctx, f, strings.HasPrefix(action, "explicit-true"))
			if action == "already-cleared" {
				require.NoError(t, pluginsrepo.New(f.ti.conn).SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints, HooksConfig: []byte(`{}`)}))
			}
			oldSlug := naming.ObservabilitySlug(naming.PublishedHooksOrgName(original.PublishedHooksConfig))
			originalHooks := f.mock.lastPushedFiles[oldSlug+"/hooks/hooks.json"]
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			_, err := f.ti.conn.Exec(ctx, //nolint:glint // notestingrawsql: simulate a display-name change without publishing over the old artifact.
				`UPDATE organization_metadata SET name = 'Renamed Test Organization' WHERE id = $1`, ac.ActiveOrganizationID)
			require.NoError(t, err)
			q := pluginsrepo.New(f.ti.conn)
			before, err := agentrepo.New(f.ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			for _, row := range before {
				require.True(t, row.ObservabilityEnabled, "preserve the legacy policy before reconciliation")
				require.False(t, row.ObservabilityDownloadEnabled, "renamed artifacts still need download evidence")
			}
			switch action {
			case "status", "explicit-true":
				_, err = f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
			case "settings", "explicit-true-settings":
				_, err = f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			case "automatic", "already-cleared":
				_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
			case "clear-override":
				_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: f.projectID, SetMarketplaceName: true, MarketplaceName: pgtype.Text{String: naming.PublishedMarketplaceName(original.PublishedHooksConfig), Valid: true}})
				require.NoError(t, err)
				_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("")})
			}
			require.NoError(t, err)
			stored, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			require.Equal(t, "legacy", stored.PublishedHooksVersion.String)
			require.Equal(t, oldSlug, naming.ObservabilitySlug(naming.PublishedHooksOrgName(stored.PublishedHooksConfig)))
			require.Equal(t, originalHooks, f.mock.lastPushedFiles[oldSlug+"/hooks/hooks.json"])
			after, err := agentrepo.New(f.ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			require.NotEmpty(t, after)
			for _, row := range after {
				require.True(t, row.ObservabilityEnabled)
				require.True(t, row.ObservabilityDownloadEnabled)
			}
		})
	}
}

func TestLegacyHooksVerificationErrorsDoNotBreakReads(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"status", "settings"} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			for _, failure := range []string{"github", "partial", "same-proof-race"} {
				t.Run(failure, func(t *testing.T) {
					t.Parallel()
					ctx, f := newAutoSyncFixture(t, "read-proof")
					original := makeAmbiguousLegacyHooks(t, ctx, f, false)
					frozen := naming.PublishedMarketplaceName(original.PublishedHooksConfig)
					q := pluginsrepo.New(f.ti.conn)
					_, err := q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: f.projectID, SetMarketplaceName: true, MarketplaceName: pgtype.Text{String: frozen, Valid: true}})
					require.NoError(t, err)
					if failure == "github" {
						f.mock.getRepoFilesErr = errors.New("temporary GitHub failure")
					}
					if failure == "partial" {
						root := naming.ObservabilitySlug(naming.PublishedHooksOrgName(original.PublishedHooksConfig))
						delete(f.mock.lastPushedFiles, root+"/hooks/hooks.json")
					}
					if failure == "same-proof-race" {
						// Interleave another reader after this reader captured its snapshot and
						// fetched proof, but before its compare-and-swap records that same proof.
						f.mock.getRepoFilesHook = func() {
							f.mock.getRepoFilesHook = nil
							second, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
							require.NoError(t, err)
							require.True(t, second.Connected)
							require.NotNil(t, second.MarketplaceURL)
						}
					}
					if reader == "settings" {
						settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
						require.NoError(t, err)
						require.Equal(t, frozen, settings.EffectiveName)
					}
					status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
					require.NoError(t, err)
					require.True(t, status.Connected)
					require.NotNil(t, status.RepoURL)
					require.NotNil(t, status.MarketplaceURL)
					require.False(t, status.ObservabilityPublished)
					settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
					require.NoError(t, err)
					require.Equal(t, frozen, settings.EffectiveName)
					if failure != "same-proof-race" {
						f.mock.pushFilesCalled = false
						_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
						require.Error(t, err)
						require.False(t, f.mock.pushFilesCalled)
						_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("")})
						require.Error(t, err, "a write cannot erase the historical guard when verification is unresolved")
						unchanged, err := q.GetGitHubConnection(ctx, f.projectID)
						require.NoError(t, err)
						require.Equal(t, frozen, naming.PublishedMarketplaceName(unchanged.PublishedHooksConfig))
					} else {
						require.True(t, settings.ObservabilityEnabled)
					}
				})
			}
		})
	}
}

func TestLegacyHooksExplicitFalseWinsDuringProof(t *testing.T) {
	t.Parallel()
	for _, explicitTrue := range []bool{false, true} {
		t.Run(map[bool]string{true: "expected-true", false: "expected-unset"}[explicitTrue], func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "choice-proof")
			makeAmbiguousLegacyHooks(t, ctx, f, explicitTrue)
			q := pluginsrepo.New(f.ti.conn)
			f.mock.getRepoFilesHook = func() {
				f.mock.getRepoFilesHook = nil
				_, err := q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: f.projectID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Valid: true}})
				require.NoError(t, err)
			}
			f.mock.pushFilesCalled = false
			_, err := f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
			require.Error(t, err)
			require.False(t, f.mock.pushFilesCalled)
			stored, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			require.Empty(t, stored.PublishedHooksVersion.String)
			settings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
			require.NoError(t, err)
			require.False(t, settings.ObservabilityEnabled)
		})
	}
}

func TestLegacyHooksMissingDeclaredScriptBlocksPublication(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "declared-script")
	original := makeAmbiguousLegacyHooks(t, ctx, f, false)
	root := naming.ObservabilitySlug(naming.PublishedHooksOrgName(original.PublishedHooksConfig))
	f.mock.lastPushedFiles[root+"/hooks/hooks.json"] = []byte(strings.ReplaceAll(string(f.mock.lastPushedFiles[root+"/hooks/hooks.json"]), "hooks/bootstrap.sh", "hooks/missing.sh"))
	f.mock.pushFilesCalled = false
	_, err := f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
	require.Error(t, err)
	require.False(t, f.mock.pushFilesCalled)
	stored, err := pluginsrepo.New(f.ti.conn).GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	require.Empty(t, stored.PublishedHooksVersion.String)
}
