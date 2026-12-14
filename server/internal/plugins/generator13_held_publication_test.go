package plugins_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/hooksrollout"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/stretchr/testify/require"
)

func TestGenerator13HeldPublication(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "browser-login", "observability-mode", "observability-mode-browser-login"} {
		for _, version := range []int{12, 13, 14} {
			for _, partial := range []bool{false, true} {
				t.Run(fmt.Sprintf("%d/%s/partial=%t", version, mode, partial), func(t *testing.T) {
					t.Parallel()
					ctx, f := newAutoSyncFixture(t, "held-generator13")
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
							if version == 12 {
								raw, readErr := os.ReadFile(filepath.Join("testdata", "legacy_hooks_prebootstrap", "generator12-reference-patches.json"))
								if readErr != nil {
									return fmt.Errorf("read generator reference patches: %w", readErr)
								}
								var delta struct {
									Patches []struct {
										Old string `json:"Old"`
										New string `json:"New"`
									} `json:"Patches"`
									Files map[string][]int `json:"Files"`
								}
								if decodeErr := json.Unmarshal(raw, &delta); decodeErr != nil {
									return fmt.Errorf("decode generator reference patches: %w", decodeErr)
								}
								patchName, relErr := filepath.Rel(filepath.Join("testdata", "legacy_hooks_prebootstrap"), name)
								if relErr != nil {
									return fmt.Errorf("locate generator reference patch: %w", relErr)
								}
								text := strings.ReplaceAll(string(content), " # brand-ok: literal historical fixture 33ac912385", "")
								for _, index := range delta.Files[filepath.ToSlash(patchName)] {
									patch := delta.Patches[index]
									require.Equal(t, 1, strings.Count(text, patch.Old))
									text = strings.Replace(text, patch.Old, patch.New, 1)
								}
								content = []byte(text)
							}
							content = []byte(strings.ReplaceAll(string(content), "0.13.1700000000", fmt.Sprintf("0.%d.1700000000", version)))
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

					if partial {
						delete(f.mock.lastPushedFiles, "synthetic-example-observability-codex/hooks/hooks.json")
					}
					q := pluginsrepo.New(f.ti.conn)
					require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{
						ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints,
						HooksVersion: pgtype.Text{String: fmt.Sprint(version), Valid: true},
						HooksConfig:  []byte(`{"org_name":"Synthetic Example","published_marketplace_name":"synthetic-marketplace"}`),
					}))
					require.NoError(t, hooksrollout.NewStore(f.ti.conn).SetOrganizationOverride(ctx, ac.ActiveOrganizationID, version, "operator@example.invalid"))
					before, err := q.GetGitHubConnection(ctx, f.projectID)
					require.NoError(t, err)
					keysBefore := countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID)
					for poll := 0; version == 13 && poll < 2; poll++ {
						f.mock.getRepoFilesCalled = false
						status, statusErr := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
						require.NoError(t, statusErr)
						if !partial {
							require.Equal(t, poll == 0, f.mock.getRepoFilesCalled, "the first status poll proves artifacts; persisted proof avoids another GitHub fetch")
							verified, readErr := q.GetGitHubConnection(ctx, f.projectID)
							require.NoError(t, readErr)
							require.Equal(t, "13", verified.PublishedHooksVersion.String, "proof must preserve the recorded generator version")
							var snapshot struct {
								Layout    string   `json:"hooks_verified_layout"`
								Platforms []string `json:"hooks_published_platforms"`
							}
							require.NoError(t, json.Unmarshal(verified.PublishedHooksConfig, &snapshot))
							require.Equal(t, "pre-bootstrap-33ac912385", snapshot.Layout)
							require.ElementsMatch(t, []string{"claude", "cursor", "codex"}, snapshot.Platforms)
							require.Equal(t, before.UpdatedAt, verified.UpdatedAt, "proof is not a publication")
						}
						if partial {
							require.Nil(t, status.ClaudeObservabilityPlugin)
							require.Nil(t, status.CursorObservabilityPlugin)
							require.Nil(t, status.CodexObservabilityPlugin)
						} else {
							require.NotNil(t, status.ClaudeObservabilityPlugin)
							require.NotNil(t, status.CursorObservabilityPlugin)
							require.NotNil(t, status.CodexObservabilityPlugin)
						}
					}
					f.mock.pushFilesCalled = false
					_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: false})
					if partial {
						require.Error(t, err)
						require.False(t, f.mock.pushFilesCalled, "incomplete proof must block publication")
					} else {
						require.NoError(t, err)
						require.True(t, f.mock.pushFilesCalled)
						for name, content := range historical {
							require.Equal(t, content, f.mock.lastPushedFiles[name], name)
						}
						for name := range f.mock.lastPushedFiles {
							for _, later := range []string{"opencode", "copilot", "openclaw", "pi", "vibe"} {
								require.NotContains(t, name, "observability-"+later+"/")
							}
						}
					}
					after, readErr := q.GetGitHubConnection(ctx, f.projectID)
					require.NoError(t, readErr)
					require.Equal(t, fmt.Sprint(version), after.PublishedHooksVersion.String)
					require.Equal(t, before.MarketplaceTokenEncrypted, after.MarketplaceTokenEncrypted)
					require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
					if partial {
						require.JSONEq(t, string(before.PublishedHooksConfig), string(after.PublishedHooksConfig))
					} else {
						require.Contains(t, string(after.PublishedHooksConfig), "pre-bootstrap")
					}
				})
			}
		}
	}
}

func TestHeldOlderUnmarkedHooksCarryFailure(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "held-unmarked-hooks")
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	original := makeAmbiguousLegacyHooks(t, ctx, f, false)
	var snapshot map[string]any
	require.NoError(t, json.Unmarshal(original.PublishedHooksConfig, &snapshot))
	delete(snapshot, "hooks_verified_layout")
	unmarked, err := json.Marshal(snapshot)
	require.NoError(t, err)
	q := pluginsrepo.New(f.ti.conn)
	require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{
		ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints,
		HooksVersion: pgtype.Text{String: "12", Valid: true}, HooksConfig: unmarked,
	}))
	require.NoError(t, hooksrollout.NewStore(f.ti.conn).SetOrganizationOverride(ctx, ac.ActiveOrganizationID, 12, "operator@example.invalid"))
	for name := range f.mock.lastPushedFiles {
		if strings.Contains(name, "-observability-copilot/") {
			delete(f.mock.lastPushedFiles, name)
		}
	}
	filesBefore := maps.Clone(f.mock.lastPushedFiles)
	before, err := q.GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	keysBefore := countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID)
	f.mock.pushFilesCalled = false
	_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: false})
	require.ErrorContains(t, err, "Cannot preserve")
	require.False(t, f.mock.pushFilesCalled)
	require.Equal(t, filesBefore, f.mock.lastPushedFiles, "failed held carry must not upgrade any artifacts")
	after, err := q.GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, before, after, "failed held carry must not persist publication or credential changes")
	require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
}

func TestGenerator13ApprovedUpgradeDoesNotRequireHistoricalCarryProof(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "approved-generator13-upgrade")
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	original := makeAmbiguousLegacyHooks(t, ctx, f, false)
	require.NoError(t, pluginsrepo.New(f.ti.conn).SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{
		ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints,
		HooksVersion: pgtype.Text{String: "13", Valid: true}, HooksConfig: []byte(`{}`),
	}))
	current, err := plugins.CurrentHooksGeneratorVersion()
	require.NoError(t, err)
	require.NoError(t, hooksrollout.NewStore(f.ti.conn).SetOrganizationOverride(ctx, ac.ActiveOrganizationID, current, "operator@example.invalid"))
	f.mock.pushFilesCalled = false
	_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: false})
	require.NoError(t, err)
	require.True(t, f.mock.pushFilesCalled)
	after, err := pluginsrepo.New(f.ti.conn).GetGitHubConnection(ctx, f.projectID)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprint(current), after.PublishedHooksVersion.String)
}

func TestGenerator13ApprovedUpgradeCollisionStillRequiresCarryProof(t *testing.T) {
	t.Parallel()
	ctx, f := newAutoSyncFixture(t, "approved-generator13-collision")
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	original := makeAmbiguousLegacyHooks(t, ctx, f, false)
	oldSlug, _ := orgObservabilitySlugs(t, ctx, f.ti)
	var snapshot map[string]any
	require.NoError(t, json.Unmarshal(original.PublishedHooksConfig, &snapshot))
	delete(snapshot, "hooks_verified_layout")
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	require.NoError(t, pluginsrepo.New(f.ti.conn).SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{
		ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints,
		HooksVersion: pgtype.Text{String: "13", Valid: true}, HooksConfig: raw,
	}))
	_, err = f.ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Existing tools", Slug: new("renamed-team-observability")})
	require.NoError(t, err)
	renameOrganization(t, ctx, f.ti.conn, ac.ActiveOrganizationID, "Renamed Team")
	current, err := plugins.CurrentHooksGeneratorVersion()
	require.NoError(t, err)
	require.NoError(t, hooksrollout.NewStore(f.ti.conn).SetOrganizationOverride(ctx, ac.ActiveOrganizationID, current, "operator@example.invalid"))
	delete(f.mock.lastPushedFiles, oldSlug+"/hooks/hooks.json")
	before := maps.Clone(f.mock.lastPushedFiles)
	f.mock.pushFilesCalled = false
	_, err = f.ti.service.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, SkipIfUnchanged: false})
	require.Error(t, err)
	require.False(t, f.mock.pushFilesCalled)
	require.Equal(t, before, f.mock.lastPushedFiles)
}
