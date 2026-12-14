package plugins_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/hooksrollout"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func installFlatHooksFixture(t *testing.T, ctx context.Context, f *autoSyncFixture, key, project, server string) map[string][]byte {
	t.Helper()
	original := makeAmbiguousLegacyHooks(t, ctx, f, false)
	for name := range f.mock.lastPushedFiles {
		if strings.Contains(name, "-observability") {
			delete(f.mock.lastPushedFiles, name)
		}
	}
	prefix := key
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	replacer := strings.NewReplacer(" # brand-ok: literal historical fixture 02712dc3df", "", "synthetic-hooks-key", key, "synthetic-ho", prefix, "synthetic-project", project, "https://hooks.example.invalid", server)
	historical := map[string][]byte{}
	root := filepath.Join("testdata", "legacy_hooks_prebootstrap", "flat")
	require.NoError(t, filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		b, err := os.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read flat reference: %w", err)
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return fmt.Errorf("locate flat reference: %w", err)
		}
		historical[filepath.ToSlash(relative)] = []byte(replacer.Replace(string(b)))
		return nil
	}))
	for name, b := range historical {
		f.mock.lastPushedFiles[name] = b
	}
	f.mock.lastPushedFiles[".claude-plugin/marketplace.json"] = []byte(`{"name":"synthetic-marketplace","plugins":[{"name":"synthetic-example-observability","source":"./synthetic-example-observability"}]}`)
	require.NoError(t, pluginsrepo.New(f.ti.conn).SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints, HooksConfig: []byte(`{"published_marketplace_name":"synthetic-marketplace"}`)}))
	return historical
}

type changingHooksRollout struct {
	feature.InMemory
	reads  int
	onHold func()
}

func (f *changingHooksRollout) FlagPayload(_ context.Context, flag feature.Flag, _ string, _ map[string]string) ([]byte, error) {
	if flag != feature.FlagHooksRollout {
		return nil, nil
	}
	f.reads++
	if f.reads == 1 {
		return []byte(`{"version":9999}`), nil
	}
	if f.onHold != nil {
		f.onHold()
	}
	return nil, nil
}

func TestShippedFlatHooksRequireAuthoritativeCredential(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"publish", "rename", "foreign-org", "foreign-project", "org-wide", "wrong-project-header", "wrong-server", "missing-key", "revoked", "expired", "wrong-scope", "revoked-after-proof", "expired-after-proof", "repair-after-proof", "rename-repair-after-proof", "hold-after-proof", "opt-out-after-proof"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "flat-legacy")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			orgID := ac.ActiveOrganizationID
			projectID := uuid.NullUUID{UUID: f.projectID, Valid: true}
			if action == "foreign-org" {
				orgID = "org-foreign-flat-fixture"
				require.NoError(t, testrepo.New(f.ti.conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{ID: orgID, Name: "Foreign Synthetic", Slug: "foreign-synthetic", FreeTrialStartedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, FreeTrialEndsAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}}))
			}
			if action == "foreign-project" || action == "foreign-org" {
				other, err := projectsrepo.New(f.ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Other", Slug: "other", OrganizationID: orgID})
				require.NoError(t, err)
				projectID = uuid.NullUUID{UUID: other.ID, Valid: true}
			}
			if action == "org-wide" {
				projectID = uuid.NullUUID{}
			}
			plaintext, hash, prefix, err := auth.GenerateAPIKeyMaterial("gram_local_")
			require.NoError(t, err)
			scopes := []string{auth.APIKeyScopeHooks.String()}
			if action == "wrong-scope" {
				scopes = []string{auth.APIKeyScopeConsumer.String()}
			}
			key, err := keysrepo.New(f.ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{OrganizationID: orgID, ProjectID: projectID, CreatedByUserID: f.userID, Name: "historical-flat-fixture", KeyHash: hash, KeyPrefix: prefix, Scopes: scopes})
			require.NoError(t, err)
			if action == "missing-key" {
				plaintext = "unrecorded-synthetic-key"
			}
			if action == "revoked" {
				_, err = keysrepo.New(f.ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: orgID})
				require.NoError(t, err)
			}
			if action == "expired" {
				require.NoError(t, testrepo.New(f.ti.conn).ExpireAPIKeyFixture(ctx, testrepo.ExpireAPIKeyFixtureParams{ID: key.ID, OrganizationID: orgID}))
			}
			project := *ac.ProjectSlug
			if action == "wrong-project-header" {
				project = "other-project"
			}
			server := "https://app.getgram.ai"
			if action == "wrong-server" {
				server = "https://untrusted.example.invalid"
			}
			historical := installFlatHooksFixture(t, ctx, f, plaintext, project, server)
			beforeKeys := countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID)
			if strings.HasSuffix(action, "after-proof") {
				_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
				require.NoError(t, err)
				recorded, err := pluginsrepo.New(f.ti.conn).GetGitHubConnection(ctx, f.projectID)
				require.NoError(t, err)
				require.Contains(t, string(recorded.PublishedHooksConfig), "flat-02712dc3df")
				status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
				require.NoError(t, err)
				require.NotNil(t, status.ClaudeObservabilityPlugin)
				f.mock.getRepoFilesCalled = false
				_, err = f.ti.service.GetMarketplaceSettings(ctx, &gen.GetMarketplaceSettingsPayload{})
				require.NoError(t, err)
				require.False(t, f.mock.getRepoFilesCalled)
				if strings.HasSuffix(action, "repair-after-proof") {
					current, err := plugins.CurrentHooksGeneratorVersion()
					require.NoError(t, err)
					require.NoError(t, hooksrollout.NewStore(f.ti.conn).SetOrganizationOverride(ctx, orgID, current, "operator@example.invalid"))
				}
				if action == "revoked-after-proof" {
					_, err = keysrepo.New(f.ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: orgID})
					require.NoError(t, err)
				} else {
					require.NoError(t, testrepo.New(f.ti.conn).ExpireAPIKeyFixture(ctx, testrepo.ExpireAPIKeyFixtureParams{ID: key.ID, OrganizationID: orgID}))
				}
				status, err = f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
				require.NoError(t, err)
				require.Nil(t, status.ClaudeObservabilityPlugin)
				require.Nil(t, status.CursorObservabilityPlugin)
				require.False(t, f.mock.getRepoFilesCalled)
			}
			f.mock.pushFilesCalled = false
			switch action {
			case "hold-after-proof", "opt-out-after-proof":
				flags := &changingHooksRollout{}
				if action == "opt-out-after-proof" {
					flags.onHold = func() {
						_, saveErr := pluginsrepo.New(f.ti.conn).UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{
							ProjectID: f.projectID, SetObservabilityEnabled: true, ObservabilityEnabled: pgtype.Bool{Valid: true, Bool: false},
						})
						require.NoError(t, saveErr)
					}
				}
				publisher := newTestPluginPublisher(t, f.ti, f.mock, flags)
				_, err = publisher.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
				require.Equal(t, 2, flags.reads)
				if action == "opt-out-after-proof" {
					require.ErrorContains(t, err, "Marketplace observability changed")
				} else {
					require.True(t, f.mock.getRepoFilesCalled)
				}
			case "rename", "rename-repair-after-proof":
				_, err = f.ti.service.UpdateMarketplaceSettings(ctx, &gen.UpdateMarketplaceSettingsPayload{MarketplaceName: new("renamed-flat-marketplace")})
			default:
				_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: true})
			}
			if strings.HasSuffix(action, "repair-after-proof") {
				require.NoError(t, err)
				require.True(t, f.mock.pushFilesCalled)
				require.Greater(t, countPluginHooksKeys(t, ctx, f.ti.conn, orgID), beforeKeys)
				return
			}
			if action != "publish" && action != "rename" {
				require.Error(t, err)
				require.False(t, f.mock.pushFilesCalled)
				return
			}
			require.NoError(t, err)
			require.True(t, f.mock.pushFilesCalled)
			var manifest struct {
				Metadata struct {
					PluginRoot string `json:"pluginRoot"`
				} `json:"metadata"`
				Plugins []struct {
					Source string `json:"source"`
				} `json:"plugins"`
			}
			require.NoError(t, json.Unmarshal(f.mock.lastPushedFiles[".cursor-plugin/marketplace.json"], &manifest))
			require.Equal(t, ".", manifest.Metadata.PluginRoot)
			require.NotEmpty(t, manifest.Plugins)
			for _, entry := range manifest.Plugins {
				root := strings.TrimPrefix(entry.Source, "./")
				require.Contains(t, f.mock.lastPushedFiles, root+"/.cursor-plugin/plugin.json", "every manifest source must resolve after publication")
			}
			recorded, err := pluginsrepo.New(f.ti.conn).GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			require.Equal(t, "legacy", recorded.PublishedHooksVersion.String)
			require.ElementsMatch(t, []string{"claude", "cursor"}, naming.PublishedHooksPlatforms(recorded.PublishedHooksConfig))
			require.Contains(t, string(recorded.PublishedHooksConfig), "flat-02712dc3df")
			require.NotContains(t, string(recorded.PublishedHooksConfig), plaintext)
			require.Equal(t, beforeKeys, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
			for name, b := range historical {
				require.Equal(t, b, f.mock.lastPushedFiles[name], name)
			}
			for name := range f.mock.lastPushedFiles {
				require.NotContains(t, name, "observability-codex/")
				require.NotContains(t, name, "observability-opencode/")
				require.NotContains(t, name, "observability-copilot/")
			}
		})
	}
}
