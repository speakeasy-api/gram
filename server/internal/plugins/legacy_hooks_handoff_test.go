package plugins_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/hooksrollout"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

func TestShippedPreBootstrapHooksPublicationLifecycle(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "browser-login", "observability-mode", "observability-mode-browser-login"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "shipped-legacy")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			original := makeAmbiguousLegacyHooks(t, ctx, f, false)
			for name := range f.mock.lastPushedFiles {
				if strings.Contains(name, "-observability") {
					delete(f.mock.lastPushedFiles, name)
				}
			}
			historical := map[string][]byte{}
			for _, layer := range []string{"default", mode} {
				root := filepath.Join("testdata", "legacy_hooks_prebootstrap", layer)
				require.NoError(t, filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					if entry.IsDir() {
						return nil
					}
					content, err := os.ReadFile(name)
					if err != nil {
						return fmt.Errorf("read historical published artifact: %w", err)
					}
					relative, err := filepath.Rel(root, name)
					if err != nil {
						return fmt.Errorf("locate historical published artifact: %w", err)
					}
					historical[filepath.ToSlash(relative)] = []byte(strings.ReplaceAll(strings.ReplaceAll(string(content), " # brand-ok: literal historical fixture 33ac912385", ""), "org-synthetic-example", ac.ActiveOrganizationID))
					return nil
				}))
			}
			for name, content := range historical {
				f.mock.lastPushedFiles[name] = content
			}
			f.mock.lastPushedFiles[".claude-plugin/marketplace.json"] = []byte(`{"name":"synthetic-marketplace","plugins":[{"name":"synthetic-example-observability","source":"./synthetic-example-observability"}]}`)
			q := pluginsrepo.New(f.ti.conn)
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints, HooksConfig: []byte(`{"published_marketplace_name":"synthetic-marketplace"}`)}))
			keysBefore := countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID)
			_, err := f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
			require.NoError(t, err)
			after, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			require.Equal(t, "legacy", after.PublishedHooksVersion.String)
			require.ElementsMatch(t, []string{"claude", "cursor", "codex"}, naming.PublishedHooksPlatforms(after.PublishedHooksConfig))
			require.Contains(t, string(after.PublishedHooksConfig), "pre-bootstrap-33ac912385")
			for name, content := range historical {
				require.Equal(t, content, f.mock.lastPushedFiles[name], name)
			}
			for name := range f.mock.lastPushedFiles {
				require.NotContains(t, name, "observability-opencode/")
				require.NotContains(t, name, "observability-copilot/")
			}
			require.NotContains(t, string(f.mock.lastPushedFiles["marketplace.json"]), "observability-copilot")
			require.NotContains(t, string(f.mock.lastPushedFiles["README.md"]), "observability-opencode")
			rows, err := agentrepo.New(f.ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			policy, err := mv.BuildAgentPluginsView(rows, func(agentrepo.GetAgentPluginSetRow) (string, error) { return "test-token", nil }, func(string) string { return "https://example.invalid/marketplace.git" }, nil)
			require.NoError(t, err)
			require.Contains(t, func() []string {
				var slugs []string
				for _, plugin := range policy.Plugins {
					slugs = append(slugs, plugin.Slug)
				}
				return slugs
			}(), "synthetic-example-observability", "recording publication evidence must preserve existing managed installations")
			status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
			require.NoError(t, err)
			require.NotNil(t, status.ClaudeObservabilityPlugin)
			require.NotNil(t, status.CursorObservabilityPlugin)
			require.NotNil(t, status.CodexObservabilityPlugin)
			require.False(t, status.ObservabilityPublished, "actual presence is not current-release readiness")
			result, body, installErr := f.ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
			require.ErrorContains(t, installErr, "quick installer does not support this historical Codex package")
			require.ErrorContains(t, installErr, "published marketplace")
			require.ErrorContains(t, installErr, "Settings → Hooks")
			require.Nil(t, result)
			require.Nil(t, body, "no current-command approvals may be delivered for historical hooks")
			require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID), "unsupported quick installer must not mint credentials")
			for name, content := range historical {
				require.Equal(t, content, f.mock.lastPushedFiles[name], "installer refusal must preserve held runtime: %s", name)
			}
			_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
			require.NoError(t, err)
			require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID), "carry must not mint or advance hooks")
			if mode == "default" {
				_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("legacy-renamed-marketplace")})
				require.NoError(t, err)
				commands := string(f.mock.lastPushedFiles["synthetic-example-observability-codex/hooks/hooks.json"])
				require.Contains(t, commands, "/.codex/.tmp/marketplaces/legacy-renamed-marketplace/")
				require.NotContains(t, commands, "/.codex/.tmp/marketplaces/synthetic-marketplace/")
				require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
				_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("")})
				require.NoError(t, err)
				renamedSettings, err := f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
				require.NoError(t, err)
				require.Contains(t, string(f.mock.lastPushedFiles["synthetic-example-observability-codex/hooks/hooks.json"]), "/.codex/.tmp/marketplaces/"+renamedSettings.EffectiveName+"/")
				for name, content := range historical {
					if name != "synthetic-example-observability-codex/hooks/hooks.json" {
						require.Equal(t, content, f.mock.lastPushedFiles[name], name)
					}
				}
				current, err := plugins.CurrentHooksGeneratorVersion()
				require.NoError(t, err)
				require.NoError(t, hooksrollout.NewStore(f.ti.conn).SetOrganizationOverride(ctx, ac.ActiveOrganizationID, current, "operator@example.invalid"))
				_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
				require.NoError(t, err)
				upgraded, err := q.GetGitHubConnection(ctx, f.projectID)
				require.NoError(t, err)
				require.Contains(t, naming.PublishedHooksPlatforms(upgraded.PublishedHooksConfig), "opencode")
				require.Contains(t, naming.PublishedHooksPlatforms(upgraded.PublishedHooksConfig), "copilot")
				require.NotEqual(t, "legacy", upgraded.PublishedHooksVersion.String)
				require.Equal(t, keysBefore+1, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
			}
		})
	}
}

func TestLegacyHooksRenameEquivalentProofRace(t *testing.T) {
	t.Parallel()
	for _, concurrent := range []string{"equivalent-proof", "publication", "removal", "choice", "binding-replaced", "binding-relocated"} {
		t.Run(concurrent, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "rename-proof-race")
			original := makeAmbiguousLegacyHooks(t, ctx, f, false)
			q := pluginsrepo.New(f.ti.conn)
			_, err := q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: f.projectID, SetMarketplaceName: true, MarketplaceName: pgtype.Text{String: naming.PublishedMarketplaceName(original.PublishedHooksConfig), Valid: true}})
			require.NoError(t, err)
			f.mock.getRepoFilesHook = func() {
				f.mock.getRepoFilesHook = nil
				switch concurrent {
				case "equivalent-proof":
					_, err = f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
				case "binding-replaced", "binding-relocated":
					_, err = f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
					require.NoError(t, err)
					binding, readErr := q.GetPluginRepositoryBinding(ctx, f.projectID)
					require.NoError(t, readErr)
					aq := adminrepo.New(f.ti.conn)
					if concurrent == "binding-replaced" {
						_, err = aq.AdminRetirePluginRepositoryBinding(ctx, adminrepo.AdminRetirePluginRepositoryBindingParams{ProjectID: f.projectID, RepositoryID: binding.RepositoryID})
						require.NoError(t, err)
						err = q.InsertPluginRepositoryBinding(ctx, pluginsrepo.InsertPluginRepositoryBindingParams{ProjectID: f.projectID, RepositoryID: binding.RepositoryID + 1, InstallationID: binding.InstallationID, RepoOwner: binding.RepoOwner, RepoName: binding.RepoName})
					} else {
						_, err = aq.AdminRelocatePluginRepositoryBinding(ctx, adminrepo.AdminRelocatePluginRepositoryBindingParams{ProjectID: f.projectID, RepositoryID: binding.RepositoryID, InstallationID: binding.InstallationID, RepoOwner: binding.RepoOwner, RepoName: binding.RepoName + "-relocated"})
					}
				case "publication":
					_, err = f.ti.service.PublishPlugins(ctx, &gen.PublishPluginsPayload{})
				case "removal":
					_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{ObservabilityEnabled: new(false)})
				case "choice":
					_, err = q.UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{ProjectID: f.projectID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Valid: true}})
				}
				require.NoError(t, err)
			}
			_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("")})
			if concurrent == "equivalent-proof" {
				require.NoError(t, err)
			} else {
				require.Error(t, err, "a real change must not be accepted as equivalent proof")
			}
			settings, readErr := q.GetMarketplaceSettings(ctx, f.projectID)
			require.NoError(t, readErr)
			if concurrent != "equivalent-proof" {
				require.True(t, settings.MarketplaceName.Valid, "failed rename must not erase the guard or override")
			}
		})
	}
}
