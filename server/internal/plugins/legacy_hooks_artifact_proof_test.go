package plugins

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLegacyHooksProofRequiresEveryRuntimeOrg(t *testing.T) {
	t.Parallel()
	cfg := GenerateConfig{OrgName: "Example", ServerURL: "https://example.com", ProjectSlug: "project", OrgID: "org_example", HooksAPIKey: "test-hooks-key", Version: "1.0.0"}
	files, err := GeneratePluginPackages(nil, cfg)
	require.NoError(t, err)
	shared, err := generateSharedFiles(nil, cfg)
	require.NoError(t, err)
	maps.Copy(files, shared)
	proof, err := verifyLegacyHooksArtifacts(files, nil, cfg.OrgID)
	require.NoError(t, err)
	require.True(t, proof.present)
	for _, root := range []string{
		"example-observability", "cursor-plugins/example-observability-cursor",
		"example-observability-codex", "example-observability-copilot",
		"example-observability-opencode", "example-observability-openclaw",
		"example-observability-pi", "example-observability-vibe",
	} {
		for _, org := range []string{"org_other", ""} {
			name := "wrong"
			if org == "" {
				name = "missing"
			}
			t.Run(root+"/"+name, func(t *testing.T) {
				t.Parallel()
				changed := maps.Clone(files)
				runtimePath := root + "/speakeasy.json"
				var runtime map[string]any
				require.NoError(t, json.Unmarshal(files[runtimePath], &runtime))
				if org == "" {
					delete(runtime, "org")
				} else {
					runtime["org"] = org
				}
				encoded, err := json.Marshal(runtime)
				require.NoError(t, err)
				changed[runtimePath] = encoded
				_, err = verifyLegacyHooksArtifacts(changed, nil, cfg.OrgID)
				require.Error(t, err, "a mismatched runtime must not be certified")
			})
		}
	}
}

func TestLegacyHooksProofRequiresEveryEntrypoint(t *testing.T) {
	t.Parallel()
	cfg := GenerateConfig{OrgName: "Example", ServerURL: "https://example.com", ProjectSlug: "project", OrgID: "org_example", HooksAPIKey: "test-hooks-key", Version: "1.0.0"}
	files, err := GeneratePluginPackages(nil, cfg)
	require.NoError(t, err)
	require.True(t, completeLegacyHooksArtifacts(files, cfg.OrgName))
	for _, file := range []string{
		"example-observability/.claude-plugin/plugin.json", "example-observability/hooks/hooks.json",
		"example-observability/speakeasy.json", "example-observability/hooks/bootstrap.sh",
		"cursor-plugins/example-observability-cursor/.cursor-plugin/plugin.json", "cursor-plugins/example-observability-cursor/hooks/hooks.json",
		"example-observability-codex/.codex-plugin/plugin.json", "example-observability-codex/hooks/hooks.json", "example-observability-codex/hooks/bootstrap.ps1",
		"example-observability-copilot/plugin.json", "example-observability-copilot/hooks/hooks.json", "example-observability-copilot/hooks/bootstrap.ps1",
		"example-observability-opencode/plugin/agenthooks.ts", "example-observability-opencode/hooks/bootstrap.ps1",
		"example-observability-openclaw/openclaw.plugin.json", "example-observability-openclaw/package.json", "example-observability-openclaw/index.js",
		"example-observability-pi/extensions/speakeasy-observability/index.ts",
		"example-observability-vibe/plugin.json", "example-observability-vibe/ai.mistral.vibe/hooks.toml",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, files, file)
			partial := maps.Clone(files)
			delete(partial, file)
			require.False(t, completeLegacyHooksArtifacts(partial, cfg.OrgName), "remaining platform metadata is not executable package evidence")
		})
	}
	for _, dialect := range []struct{ root, kind string }{
		{"example-observability", "nested"}, {"cursor-plugins/example-observability-cursor", "cursor"},
		{"example-observability-codex", "codex"}, {"example-observability-copilot", "copilot"},
	} {
		t.Run(dialect.kind, func(t *testing.T) {
			t.Parallel()
			for _, invalid := range []string{`null`, `true`, `1`, `"text"`, `[]`, `{}`, `{"hooks":null}`, `{"hooks":{}}`, `{"hooks":{"Event":[]}}`, `{"hooks":{"Event":[null]}}`, `{"hooks":{"Event":[{"hooks":[{}]}]}}`} {
				malformed := maps.Clone(files)
				malformed[dialect.root+"/hooks/hooks.json"] = []byte(invalid)
				require.False(t, completeLegacyHooksArtifacts(malformed, cfg.OrgName), "reject non-executable hooks document: %s", invalid)
			}
		})
	}
	unknown := maps.Clone(files)
	unknown["example-observability-unknown/plugin.json"] = []byte(`{"name":"unknown-layout"}`)
	require.True(t, completeLegacyHooksArtifacts(unknown, cfg.OrgName), "ordinary package names alone are not generated observability evidence")
	for _, module := range []string{
		"example-observability-opencode/plugin/agenthooks.ts", "example-observability-openclaw/index.js",
		"example-observability-pi/extensions/speakeasy-observability/index.ts", "example-observability-vibe/ai.mistral.vibe/hooks.toml",
	} {
		changed := maps.Clone(files)
		changed[module] = []byte(strings.ReplaceAll(string(files[module]), "bootstrap.sh", "missing.sh"))
		require.NotEqual(t, files[module], changed[module])
		require.False(t, completeLegacyHooksArtifacts(changed, cfg.OrgName), "declared module assets must resolve, not just coexist with bootstrap.sh")
	}
	// Known historical releases had fewer events, no Windows command, and none
	// of the later optional providers. They remain valid without regeneration.
	historical := maps.Clone(files)
	for name := range historical {
		for _, suffix := range []string{"-openclaw/", "-pi/", "-vibe/"} {
			if strings.Contains(name, "example-observability"+suffix) {
				delete(historical, name)
			}
		}
	}
	for _, root := range []string{"example-observability", "cursor-plugins/example-observability-cursor", "example-observability-codex", "example-observability-copilot"} {
		var document struct {
			Version int                        `json:"version,omitempty"`
			Hooks   map[string]json.RawMessage `json:"hooks"`
		}
		require.NoError(t, json.Unmarshal(historical[root+"/hooks/hooks.json"], &document))
		for event, entries := range document.Hooks {
			document.Hooks = map[string]json.RawMessage{event: entries}
			break
		}
		if root == "example-observability-codex" {
			var nested codexHooksConfig
			raw, err := json.Marshal(document)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(raw, &nested))
			for _, groups := range nested.Hooks {
				for i := range groups {
					for j := range groups[i].Hooks {
						groups[i].Hooks[j].CommandWindows = ""
					}
				}
			}
			historical[root+"/hooks/hooks.json"], err = json.Marshal(nested)
			require.NoError(t, err)
			delete(historical, root+"/hooks/bootstrap.ps1")
		} else {
			historical[root+"/hooks/hooks.json"], err = json.Marshal(document)
			require.NoError(t, err)
		}
	}
	require.True(t, completeLegacyHooksArtifacts(historical, cfg.OrgName), "known historical formats must not require today's event list or optional platforms")
}

func TestLegacyHooksProofRequiresConsistentDestination(t *testing.T) {
	t.Parallel()
	cfg := GenerateConfig{OrgName: "Example", ServerURL: "https://example.com", ProjectSlug: "project", OrgID: "org_example", HooksAPIKey: "test-hooks-key", Version: "1.0.0"}
	files, err := GeneratePluginPackages(nil, cfg)
	require.NoError(t, err)
	for _, root := range []string{"cursor-plugins/example-observability-cursor", "example-observability-codex", "example-observability-copilot", "example-observability-opencode", "example-observability-openclaw", "example-observability-pi", "example-observability-vibe"} {
		for _, field := range []string{"server_url", "project"} {
			t.Run(root+"/"+field, func(t *testing.T) {
				t.Parallel()
				changed := maps.Clone(files)
				runtimePath := root + "/speakeasy.json"
				var runtime map[string]any
				require.NoError(t, json.Unmarshal(files[runtimePath], &runtime))
				runtime[field] = "different-destination"
				content, err := json.Marshal(runtime)
				changed[runtimePath] = content
				require.NoError(t, err)
				require.False(t, completeLegacyHooksArtifacts(changed, cfg.OrgName))
			})
		}
	}
}

func TestVerifiedBootstrapCarryRechecksRecordedArtifacts(t *testing.T) {
	t.Parallel()
	cfg := GenerateConfig{OrgName: "Example", ServerURL: "https://example.com", ProjectSlug: "project", OrgID: "org_example", HooksAPIKey: "test-hooks-key", Version: "1.0.0"}
	files, err := GeneratePluginPackages(nil, cfg)
	require.NoError(t, err)
	snapshot, err := verifiedHooksSnapshot(nil, cfg.OrgName, cfg.OrgID, "bootstrap", []string{"claude", "cursor", "codex", "copilot", "opencode", "openclaw", "pi", "vibe"}, true)
	require.NoError(t, err)
	_, carried := carryHooksSubtree(map[string][]byte{}, files, snapshot, cfg.OrgName)
	require.True(t, carried)
	for _, missing := range []string{"example-observability/hooks/hooks.json", "example-observability/.claude-plugin/plugin.json", "example-observability-opencode/plugin/agenthooks.ts", "example-observability-pi/", "example-observability-openclaw/", "example-observability-vibe/"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			changed := maps.Clone(files)
			for name := range changed {
				if name == missing || strings.HasSuffix(missing, "/") && strings.HasPrefix(name, missing) {
					delete(changed, name)
				}
			}
			dst := map[string][]byte{}
			_, carried := carryHooksSubtree(dst, changed, snapshot, cfg.OrgName)
			require.False(t, carried)
			require.Empty(t, dst, "failed carry must not stage a partial package")
		})
	}
}
