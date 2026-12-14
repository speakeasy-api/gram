package plugins

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func historicalPreBootstrapFixture(t *testing.T, mode, version string) map[string][]byte {
	t.Helper()
	if version == "16" {
		files, err := bootstrap16Reference(mode)
		require.NoError(t, err)
		return files
	}
	files := preBootstrapFixture(t, mode)
	for name, content := range files {
		if version == "12" || version == "15" {
			layer := mode
			if _, err := fs.Stat(preBootstrapHooksReference, "testdata/legacy_hooks_prebootstrap/"+layer+"/"+name); err != nil {
				layer = "default"
			}
			var err error
			content, err = preBootstrapGeneratorReference(version, layer+"/"+name, content)
			require.NoError(t, err)
		}
		files[name] = []byte(strings.ReplaceAll(string(content), "0.13.1700000000", "0."+version+".1700000000"))
	}
	return files
}

// These whole-package hashes came from independent historical renderers,
// not the delta reconstruction used by production proof or fixture helpers.
func TestHistoricalReferencesMatchIndependentRenderers(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"12", "15", "16"} {
		raw, err := preBootstrapHooksReference.ReadFile("testdata/legacy_hooks_prebootstrap/generator" + version + "-reference-sha256.json")
		require.NoError(t, err)
		var want map[string]string
		require.NoError(t, json.Unmarshal(raw, &want))
		for mode, digest := range want {
			files := historicalPreBootstrapFixture(t, mode, version)
			names := make([]string, 0, len(files))
			for name := range files {
				names = append(names, name)
			}
			sort.Strings(names)
			hash := sha256.New()
			for _, name := range names {
				_, _ = hash.Write([]byte(name + "\x00"))
				_, _ = hash.Write(files[name])
			}
			require.Equal(t, digest, hex.EncodeToString(hash.Sum(nil)), version+"/"+mode)
		}
	}
}

func TestHistoricalGeneratorProofRequiresEveryArtifact(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"12", "14", "15", "16"} {
		modes := []string{"default", "browser-login", "observability-mode", "observability-mode-browser-login"}
		if version == "15" {
			modes = modes[:2]
		}
		if version == "16" {
			modes = []string{"default", "browser-login", "fail-open", "fail-open-browser-login"}
		}
		for _, mode := range modes {
			t.Run(version+"/"+mode, func(t *testing.T) {
				t.Parallel()
				files := historicalPreBootstrapFixture(t, mode, version)
				require.True(t, completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-synthetic-example"))
				extra := maps.Clone(files)
				extra["synthetic-example-observability/hooks/unknown.sh"] = []byte("unknown")
				require.False(t, completePreBootstrapHooksArtifacts(extra, "Synthetic Example", "org-synthetic-example"))
				require.False(t, completePreBootstrapHooksArtifacts(files, "Synthetic Example", "org-other-synthetic"))
				for name := range files {
					missing := maps.Clone(files)
					delete(missing, name)
					require.False(t, completePreBootstrapHooksArtifacts(missing, "Synthetic Example", "org-synthetic-example"), name)
					changed := maps.Clone(files)
					changed[name] = append(append([]byte(nil), files[name]...), []byte("\nunknown-runtime-content")...)
					if strings.HasSuffix(name, ".json") {
						var document map[string]json.RawMessage
						require.NoError(t, json.Unmarshal(files[name], &document))
						document["unknown-runtime-content"] = json.RawMessage(`true`)
						b, err := json.Marshal(document)
						changed[name] = b
						require.NoError(t, err)
					}
					require.False(t, completePreBootstrapHooksArtifacts(changed, "Synthetic Example", "org-synthetic-example"), name)
				}
			})
		}
	}
}

func TestBootstrap16HistoricalConfigurationSubstitutions(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"default", "browser-login", "fail-open", "fail-open-browser-login"} {
		files := historicalPreBootstrapFixture(t, mode, "16")
		renamed := make(map[string][]byte, len(files))
		for name, content := range files {
			name = strings.ReplaceAll(name, "synthetic-example-observability", "other-example-observability")
			content = []byte(strings.NewReplacer(
				"Synthetic Example", "Other Example",
				"synthetic-example-observability", "other-example-observability",
				"org-synthetic-example", "org-other-example",
				"https://hooks.example.invalid", "https://other.example.invalid:8443",
				"hooks.example.invalid", "other.example.invalid:8443",
				"synthetic-project", "other-project",
				"synthetic-hooks-key", "other-key",
				"0.16.1700000000", "0.16.1800000000",
			).Replace(string(content)))
			renamed[name] = content
		}
		require.True(t, completePreBootstrapHooksArtifacts(renamed, "Other Example", "org-other-example"), mode)
		keyless := maps.Clone(renamed)
		for name, content := range keyless {
			if strings.HasSuffix(name, "/speakeasy.json") {
				var document map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(content, &document))
				delete(document, "hooks_api_key")
				b, err := json.Marshal(document)
				require.NoError(t, err)
				keyless[name] = b
			}
		}
		require.Equal(t, strings.HasSuffix(mode, "browser-login"), completePreBootstrapHooksArtifacts(keyless, "Other Example", "org-other-example"), mode)
		for name, content := range renamed {
			if strings.HasSuffix(name, "/hooks/bootstrap.sh") || strings.HasSuffix(name, "/hooks/bootstrap.ps1") {
				tampered := maps.Clone(renamed)
				tampered[name] = bytes.Replace(content, []byte("0.1.1"), []byte("0.1.2"), 1)
				require.False(t, completePreBootstrapHooksArtifacts(tampered, "Other Example", "org-other-example"), name)
			}
		}
	}
}

func TestHistoricalGenerator15And16HeldCarryAndMarketplaceRetarget(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"15", "16"} {
		modes := []string{"default", "browser-login"}
		if version == "16" {
			modes = append(modes, "fail-open", "fail-open-browser-login")
		}
		for _, mode := range modes {
			t.Run(version+"/"+mode, func(t *testing.T) {
				t.Parallel()
				files := historicalPreBootstrapFixture(t, mode, version)
				snapshot, err := verifiedHooksSnapshot(nil, "Synthetic Example", "org-synthetic-example", preBootstrapHooksLayout, []string{"claude", "cursor", "codex"}, true)
				require.NoError(t, err)
				carried := make(map[string][]byte)
				name, ok := carryHooksSubtree(carried, files, snapshot, "Renamed Example")
				require.True(t, ok)
				require.Equal(t, "Synthetic Example", name)
				require.Equal(t, files, carried, "held carry must preserve every historical byte")
				require.NoError(t, retargetPreBootstrapMarketplace(carried, snapshot, name, "renamed-marketplace"))
				if version == "16" {
					require.Equal(t, files, carried, "PLUGIN_ROOT commands need no marketplace retarget")
				} else {
					for path, content := range files {
						if path == "synthetic-example-observability-codex/hooks/hooks.json" {
							require.Equal(t, bytes.ReplaceAll(content, []byte("/marketplaces/synthetic-marketplace/"), []byte("/marketplaces/renamed-marketplace/")), carried[path])
						} else {
							require.Equal(t, content, carried[path], path)
						}
					}
				}
				require.True(t, completePreBootstrapHooksArtifacts(carried, name, "org-synthetic-example"))
				for path := range files {
					partial := maps.Clone(files)
					delete(partial, path)
					dst := make(map[string][]byte)
					_, ok := carryHooksSubtree(dst, partial, snapshot, "Renamed Example")
					require.False(t, ok, path)
					require.Empty(t, dst, path)
					require.Error(t, retargetPreBootstrapMarketplace(partial, snapshot, name, "renamed-marketplace"), path)
				}
			})
		}
	}
}
