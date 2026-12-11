package plugins

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A fingerprint stored under the files-v1 encoding is upgraded to files-v2
// while it still describes the plugin, so the pause guard, the planner and
// freshness all read an unchanged plugin as unchanged. A changed plugin keeps
// its stored value, and the shared fingerprint is left for the next publish.
func TestUpgradeLegacyFingerprints(t *testing.T) {
	t.Parallel()

	cfg := GenerateConfig{OrgName: "Acme Corp", ServerURL: "https://app.getgram.ai"}
	unchanged := PluginInfo{Name: "Plugin A", Slug: "plugin-a", Description: "A", Servers: []PluginServerInfo{{DisplayName: "a1", MCPURL: "https://app.getgram.ai/mcp/a1"}}}
	changed := PluginInfo{Name: "Plugin B", Slug: "plugin-b", Description: "B", Servers: []PluginServerInfo{{DisplayName: "b1", MCPURL: "https://app.getgram.ai/mcp/b1"}}}
	legacy := func(p PluginInfo) string {
		files, err := generateMCPFiles([]PluginInfo{p}, fingerprintConfig(cfg, false))
		require.NoError(t, err)
		return hashFilesV1(mcpGeneratorVersion, files)
	}
	before := changed
	before.Servers = []PluginServerInfo{{DisplayName: "b0", MCPURL: "https://app.getgram.ai/mcp/b0"}}
	published := map[string]string{
		"plugin-a":              legacy(unchanged),
		"plugin-b":              legacy(before),
		mcpSharedFingerprintKey: "sha256:shared",
	}

	upgraded, err := upgradeLegacyFingerprints(published, []PluginInfo{unchanged, changed}, cfg, false)
	require.NoError(t, err)
	current, err := PluginMCPFingerprint(unchanged, cfg, false)
	require.NoError(t, err)
	require.Equal(t, current, upgraded["plugin-a"], "an unchanged plugin reads as current")
	require.Equal(t, published["plugin-b"], upgraded["plugin-b"], "a changed plugin keeps its stored value")
	require.Equal(t, "sha256:shared", upgraded[mcpSharedFingerprintKey])
	require.Equal(t, legacy(unchanged), published["plugin-a"], "the stored map is not modified")
	require.True(t, strings.HasPrefix(current, "files-v2:"), "a files-v2 value names its encoding")

	// A value already stored under files-v2 is kept as is.
	again, err := upgradeLegacyFingerprints(map[string]string{"plugin-a": "files-v2:sha256:older"}, []PluginInfo{unchanged}, cfg, false)
	require.NoError(t, err)
	require.Equal(t, "files-v2:sha256:older", again["plugin-a"])

	// A paused, unchanged plugin is fresh against the upgraded map.
	automatic := map[string]string{"plugin-a": current, "plugin-b": "sha256:new"}
	fresh := pluginFreshness([]PluginInfo{unchanged, changed}, map[string]bool{"plugin-a": true, "plugin-b": true}, nil, automatic, upgraded)
	require.True(t, fresh["plugin-a"])
	require.False(t, fresh["plugin-b"])
}

// Content bytes, NULs included, cannot shift record boundaries: distinct
// trees always fingerprint differently.
func TestHashFilesFramesBinaryContentUnambiguously(t *testing.T) {
	t.Parallel()

	for _, pair := range []struct{ before, after map[string][]byte }{
		{
			// Under NUL-separated content these two trees serialized alike.
			before: map[string][]byte{"a": []byte("x\x00b\x00y"), "c": []byte("z")},
			after:  map[string][]byte{"a": []byte("x"), "b": []byte("y\x00c\x00z")},
		},
		{
			before: map[string][]byte{"a": []byte("x\x00")},
			after:  map[string][]byte{"a": []byte("x")},
		},
	} {
		require.NotEqual(t, hashFiles(mcpGeneratorVersion, pair.before), hashFiles(mcpGeneratorVersion, pair.after))
	}
	require.Equal(t,
		hashFiles(mcpGeneratorVersion, map[string][]byte{"a": []byte("x"), "b": nil}),
		hashFiles(mcpGeneratorVersion, map[string][]byte{"b": {}, "a": []byte("x")}),
	)
}
