package plugins_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	featuresrepo "github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
)

func TestCodexQuickInstallerRejectsUnsupportedPersistedPublications(t *testing.T) {
	t.Parallel()
	current, err := plugins.CurrentHooksGeneratorVersion()
	require.NoError(t, err)
	for _, tc := range []struct {
		name, version, layout string
	}{
		{"shipped-version-13-no-layout", "13", ""},
		{"held-previous-version", fmt.Sprint(current - 1), ""},
		{"future-version", fmt.Sprint(current + 1), ""},
		{"unknown-version", "unknown", ""},
		{"held-bootstrap-version", fmt.Sprint(current - 1), "bootstrap"},
		{"current-version-historical-layout", fmt.Sprint(current), "pre-bootstrap-33ac912385"},
		{"current-version-unknown-layout", fmt.Sprint(current), "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "persisted-hooks")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			q := pluginsrepo.New(f.ti.conn)
			original, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)

			// Use the shipped version-13 artifacts, not reconstructed current
			// commands. Persist its version directly, without marker recovery.
			for name := range f.mock.lastPushedFiles {
				if strings.Contains(name, "-observability") {
					delete(f.mock.lastPushedFiles, name)
				}
			}
			root := filepath.Join("testdata", "legacy_hooks_prebootstrap", "default")
			require.NoError(t, filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				content, err := os.ReadFile(name)
				if err != nil {
					return fmt.Errorf("read historical Codex artifact: %w", err)
				}
				relative, err := filepath.Rel(root, name)
				if err != nil {
					return fmt.Errorf("resolve historical Codex artifact path: %w", err)
				}
				f.mock.lastPushedFiles[filepath.ToSlash(relative)] = []byte(strings.ReplaceAll(strings.ReplaceAll(string(content), " # brand-ok: literal historical fixture 33ac912385", ""), "org-synthetic-example", ac.ActiveOrganizationID))
				return nil
			}))
			f.mock.lastPushedFiles[".claude-plugin/marketplace.json"] = []byte(`{"name":"synthetic-marketplace","plugins":[{"name":"synthetic-example-observability","source":"./synthetic-example-observability"}]}`)
			snapshot := map[string]string{"org_name": "Synthetic Example", "org_id": ac.ActiveOrganizationID, "published_marketplace_name": "synthetic-marketplace"}
			if tc.layout != "" {
				snapshot["hooks_verified_layout"] = tc.layout
			}
			config, err := json.Marshal(snapshot)
			require.NoError(t, err)
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: original.PublishedMcpFingerprints, HooksVersion: pgtype.Text{String: tc.version, Valid: true}, HooksConfig: config}))
			if tc.version != "13" {
				f.mock.getRepoFilesHook = func() { t.Error("other nonempty persisted versions must not need marker recovery") }
			}

			status, err := f.ti.service.GetPublishStatus(ctx, &gen.GetPublishStatusPayload{})
			require.NoError(t, err)
			require.NotNil(t, status.CodexObservabilityPlugin, "actual presence is independent of quick-installer support")
			if tc.version != fmt.Sprint(current) {
				require.False(t, status.ObservabilityPublished)
			}
			_, standalone, err := f.ti.service.DownloadObservabilityPlugin(ctx, &gen.DownloadObservabilityPluginPayload{Platform: "codex"})
			require.NoError(t, err, "standalone download must remain available")
			require.NoError(t, standalone.Close())
			keysBefore := countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID)
			// An unreadable marketplace token proves refusal precedes token opening.
			require.NoError(t, q.PlantMarketplaceTokenFixture(ctx, pluginsrepo.PlantMarketplaceTokenFixtureParams{ID: original.ID, OrganizationID: original.OrganizationID, TokenHash: pgtype.Text{String: "unreadable", Valid: true}, PlatformCopy: pgtype.Text{String: "unreadable", Valid: true}}))
			policyBefore, err := agentrepo.New(f.ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			beforeInstaller, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)

			result, body, err := f.ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
			require.ErrorContains(t, err, "quick installer does not support this historical Codex package")
			require.ErrorContains(t, err, "published marketplace")
			require.ErrorContains(t, err, "Settings → Hooks")
			require.Nil(t, result)
			require.Nil(t, body, "unsupported publications must not receive approvals")
			require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
			after, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			require.Equal(t, tc.version, after.PublishedHooksVersion.String)
			require.JSONEq(t, string(beforeInstaller.PublishedHooksConfig), string(after.PublishedHooksConfig), "refusal must preserve metadata already verified by status without forcing an upgrade")
			policyAfter, err := agentrepo.New(f.ti.conn).GetAgentPluginSet(ctx, agentrepo.GetAgentPluginSetParams{OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			require.Equal(t, policyBefore, policyAfter, "shared-device policy is unchanged")
		})
	}
}

func TestCodexQuickInstallerSupportsCurrentPublicationLayouts(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"", "bootstrap"} {
		t.Run("layout="+layout, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "supported-installer")
			q := pluginsrepo.New(f.ti.conn)
			current, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			var snapshot map[string]any
			require.NoError(t, json.Unmarshal(current.PublishedHooksConfig, &snapshot))
			if layout != "" {
				snapshot["hooks_verified_layout"] = layout
			}
			config, err := json.Marshal(snapshot)
			require.NoError(t, err)
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: current.PublishedMcpFingerprints, HooksVersion: current.PublishedHooksVersion, HooksConfig: config}))
			result, body, err := f.ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, body)
			require.NoError(t, body.Close())
		})
	}
}

func TestCodexQuickInstallerUsesPublishedInstallFailurePolicy(t *testing.T) {
	t.Parallel()
	for _, publishedFailOpen := range []bool{false, true} {
		t.Run(fmt.Sprint(publishedFailOpen), func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "published-policy")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			features := featuresrepo.New(f.ti.conn)
			if publishedFailOpen {
				_, err := features.EnableFeature(ctx, featuresrepo.EnableFeatureParams{OrganizationID: ac.ActiveOrganizationID, FeatureName: "hooks_fail_open"})
				require.NoError(t, err)
				rollout := &feature.InMemory{}
				rollout.SetFlagPayload(feature.FlagHooksRollout, ac.ActiveOrganizationID, []byte(`{"version":9999}`))
				publisher := newTestPluginPublisher(t, f.ti, f.mock, rollout)
				_, err = publisher.PublishProject(ctx, plugins.PublishProjectInput{ProjectID: f.projectID, CreatedByUserID: f.userID, CommitMessage: "publish install-failure policy"})
				require.NoError(t, err)
				_, err = features.DeleteFeature(ctx, featuresrepo.DeleteFeatureParams{OrganizationID: ac.ActiveOrganizationID, FeatureName: "hooks_fail_open"})
				require.NoError(t, err)
			} else {
				_, err := features.EnableFeature(ctx, featuresrepo.EnableFeatureParams{OrganizationID: ac.ActiveOrganizationID, FeatureName: "hooks_fail_open"})
				require.NoError(t, err)
			}
			connection, err := pluginsrepo.New(f.ti.conn).GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			var snapshot struct {
				InstallFailOpen bool `json:"install_fail_open"`
			}
			require.NoError(t, json.Unmarshal(connection.PublishedHooksConfig, &snapshot))
			require.Equal(t, publishedFailOpen, snapshot.InstallFailOpen)
			live, err := pluginsrepo.New(f.ti.conn).IsOrganizationFeatureEnabled(ctx, pluginsrepo.IsOrganizationFeatureEnabledParams{OrganizationID: ac.ActiveOrganizationID, FeatureName: "hooks_fail_open"})
			require.NoError(t, err)
			require.Equal(t, !publishedFailOpen, live)

			_, body, err := f.ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
			require.NoError(t, err)
			defer func() { require.NoError(t, body.Close()) }()
			script, err := io.ReadAll(body)
			require.NoError(t, err)
			checked := 0
			for name, content := range f.mock.lastPushedFiles {
				if !strings.HasSuffix(name, "-codex/hooks/hooks.json") {
					continue
				}
				var artifact struct {
					Hooks map[string][]struct {
						Hooks []struct {
							Command        string `json:"command"`
							CommandWindows string `json:"commandWindows"`
						} `json:"hooks"`
					} `json:"hooks"`
				}
				require.NoError(t, json.Unmarshal(content, &artifact))
				for event, snake := range map[string]string{"SessionStart": "session_start", "SessionEnd": "session_end", "PreToolUse": "pre_tool_use", "PermissionRequest": "permission_request", "PostToolUse": "post_tool_use", "UserPromptSubmit": "user_prompt_submit", "Stop": "stop"} {
					groups := artifact.Hooks[event]
					require.Len(t, groups, 1)
					require.Len(t, groups[0].Hooks, 1)
					hook := groups[0].Hooks[0]
					for _, command := range []string{hook.Command, hook.CommandWindows} {
						require.NotEmpty(t, command)
						timeout := 600
						if event == "SessionEnd" {
							timeout = 3
						}
						// Hash the actual published bytes with Codex's canonical JSON,
						// independently of the installer's command generator.
						canonical := map[string]any{"event_name": snake, "hooks": []map[string]any{{"async": false, "command": command, "timeout": timeout, "type": "command"}}}
						if event != "UserPromptSubmit" && event != "Stop" {
							canonical["matcher"] = ""
						}
						var encoded bytes.Buffer
						encoder := json.NewEncoder(&encoded)
						encoder.SetEscapeHTML(false)
						require.NoError(t, encoder.Encode(canonical))
						hash := sha256.Sum256(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
						require.Contains(t, string(script), fmt.Sprintf("sha256:%x", hash), "%s approval must match published command", event)
						checked++
					}
				}
			}
			require.Equal(t, 14, checked, "all published Unix and Windows hooks checked")
		})
	}
}

func TestCodexQuickInstallerRequiresPublishedInstallFailurePolicy(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{"missing", "null", `"false"`, "0", "[]", "malformed-object"} {
		t.Run(policy, func(t *testing.T) {
			t.Parallel()
			ctx, f := newAutoSyncFixture(t, "unknown-policy")
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			q := pluginsrepo.New(f.ti.conn)
			current, err := q.GetGitHubConnection(ctx, f.projectID)
			require.NoError(t, err)
			var snapshot map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(current.PublishedHooksConfig, &snapshot))
			delete(snapshot, "install_fail_open")
			if policy != "missing" && policy != "malformed-object" {
				snapshot["install_fail_open"] = json.RawMessage(policy)
			}
			config, err := json.Marshal(snapshot)
			require.NoError(t, err)
			if policy == "malformed-object" {
				// JSONB permits arrays, but they cannot establish a policy object.
				config = []byte(`[]`)
			}
			require.NoError(t, q.SetPublicationMetadataFixture(ctx, pluginsrepo.SetPublicationMetadataFixtureParams{ProjectID: f.projectID, McpFingerprints: current.PublishedMcpFingerprints, HooksVersion: current.PublishedHooksVersion, HooksConfig: config}))
			keysBefore := countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID)
			// Unreadable credentials must not mask the actionable policy refusal.
			require.NoError(t, q.PlantMarketplaceTokenFixture(ctx, pluginsrepo.PlantMarketplaceTokenFixtureParams{ID: current.ID, OrganizationID: current.OrganizationID, TokenHash: pgtype.Text{String: "unreadable", Valid: true}, PlatformCopy: pgtype.Text{String: "unreadable", Valid: true}}))
			result, body, err := f.ti.service.DownloadCodexInstallScript(ctx, &gen.DownloadCodexInstallScriptPayload{})
			require.ErrorContains(t, err, "cannot verify")
			require.ErrorContains(t, err, "published marketplace")
			require.ErrorContains(t, err, "Settings → Hooks")
			require.Nil(t, result)
			require.Nil(t, body)
			require.Equal(t, keysBefore, countPluginHooksKeys(t, ctx, f.ti.conn, ac.ActiveOrganizationID))
		})
	}
}
