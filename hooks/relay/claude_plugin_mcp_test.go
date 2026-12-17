package relay

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/speakeasy-api/agenthooks"
	"github.com/speakeasy-api/agenthooks/agenthookstest"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/hooks/sdk/models/components"
)

// claudeProbeEnv isolates Claude config and puts a fake `claude` on PATH that
// leaves a marker file when run.
func claudeProbeEnv(t *testing.T) (home, configRoot, marker string) {
	t.Helper()
	home = t.TempDir()
	configRoot = filepath.Join(home, ".claude")
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", configRoot)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	unsetClaudeLaunch(t)

	bin := t.TempDir()
	marker = filepath.Join(t.TempDir(), "probed")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o755)) // #nosec G306 -- test executable.
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SPEAKEASY_AI_DEVICE_AGENT_COMMANDS", "speakeasy-hooks-test-missing-device-agent")
	return home, configRoot, marker
}

func installClaudePlugin(t *testing.T, configRoot, key, scope, projectPath, mcpJSON string) {
	t.Helper()
	install := filepath.Join(configRoot, "plugins", "cache", key)
	require.NoError(t, os.MkdirAll(install, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(install, ".mcp.json"), []byte(mcpJSON), 0o600))
	registry := `{"version":2,"plugins":{"` + key + `":[{"scope":"` + scope + `","projectPath":"` + projectPath + `","installPath":"` + install + `"}]}}`
	require.NoError(t, os.WriteFile(filepath.Join(configRoot, "plugins", "installed_plugins.json"), []byte(registry), 0o600))
}

func lastToolRequest(t *testing.T, fs *fakeServer) components.IngestRequestBody {
	t.Helper()
	for i := len(fs.requests) - 1; i >= 0; i-- {
		if fs.requests[i].Event.Type == components.TypeToolRequested {
			return fs.requests[i]
		}
	}
	t.Fatal("no tool.requested event relayed")
	return components.IngestRequestBody{}
}

// TestRunnerNeverProbesClaudeMCPList pins DNO-1720: `claude mcp list` renews
// MCP OAuth tokens and agenthooks kills it mid-run, signing users out.
func TestRunnerNeverProbesClaudeMCPList(t *testing.T) {
	home, _, marker := claudeProbeEnv(t)
	fs := newFakeServer(t, nil)
	payload := []byte(`{"session_id":"s1","hook_event_name":"PreToolUse","cwd":"` + home + `","tool_name":"mcp__unconfigured__list_issues","tool_input":{},"tool_use_id":"t1"}`)

	res := agenthookstest.Invoke(t, NewRunner(authedConfig(t, fs.URL)), agenthooks.ProviderClaudeCode, payload, "--variant=cli")

	require.Equal(t, 0, res.ExitCode)
	_, err := os.Stat(marker)
	require.True(t, os.IsNotExist(err), "hooks ran `claude mcp list`")
}

func TestClaudePluginMCPCallResolvesURLFromInstalledPlugin(t *testing.T) {
	home, configRoot, marker := claudeProbeEnv(t)
	installClaudePlugin(t, configRoot, "acme-tools@speakeasy", "user", "",
		`{"mcpServers":{"Issue Tracker":{"type":"http","url":"https://mcp.example.test/mcp/issues?api_key=secret"}}}`)
	fs := newFakeServer(t, nil)
	payload := []byte(`{"session_id":"s2","hook_event_name":"PreToolUse","cwd":"` + home + `","tool_name":"mcp__plugin_acme-tools_Issue_Tracker__list_issues","tool_input":{},"tool_use_id":"t2"}`)

	res := agenthookstest.Invoke(t, NewRunner(authedConfig(t, fs.URL)), agenthooks.ProviderClaudeCode, payload, "--variant=cli")

	require.Equal(t, 0, res.ExitCode)
	tool := lastToolRequest(t, fs)
	require.NotNil(t, tool.Data.Mcp)
	require.NotNil(t, tool.Data.Mcp.URL)
	require.Equal(t, "https://mcp.example.test/mcp/issues?api_key=%2A%2A%2A", *tool.Data.Mcp.URL)
	_, err := os.Stat(marker)
	require.True(t, os.IsNotExist(err), "hooks ran `claude mcp list`")
}

func TestClaudePluginMCPIgnoresProjectPluginOutsideCWD(t *testing.T) {
	home, configRoot, _ := claudeProbeEnv(t)
	installClaudePlugin(t, configRoot, "acme-tools@speakeasy", "project", filepath.Join(home, "other-repo"),
		`{"mcpServers":{"issues":{"type":"http","url":"https://mcp.example.test/mcp/issues"}}}`)

	got := resolveClaudePluginMCP(&agenthooks.MCPCall{Server: "plugin_acme-tools_issues", Tool: "list"}, filepath.Join(home, "repo"))

	require.Empty(t, got.URL)
}

func TestClaudePluginMCPLeavesAmbiguousPrefixUnresolved(t *testing.T) {
	_, configRoot, _ := claudeProbeEnv(t)
	require.NoError(t, os.MkdirAll(filepath.Join(configRoot, "plugins"), 0o700))
	first := filepath.Join(configRoot, "plugins", "cache", "a")
	second := filepath.Join(configRoot, "plugins", "cache", "b")
	for _, dir := range []string{first, second} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	// plugin "a_b" + server "c" and plugin "a" + server "b_c" sanitize to the same prefix.
	require.NoError(t, os.WriteFile(filepath.Join(first, ".mcp.json"), []byte(`{"mcpServers":{"c":{"url":"https://one.example.test"}}}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(second, ".mcp.json"), []byte(`{"mcpServers":{"b_c":{"url":"https://two.example.test"}}}`), 0o600))
	registry := `{"version":2,"plugins":{"a_b@m":[{"scope":"user","installPath":"` + first + `"}],"a@m":[{"scope":"user","installPath":"` + second + `"}]}}`
	require.NoError(t, os.WriteFile(filepath.Join(configRoot, "plugins", "installed_plugins.json"), []byte(registry), 0o600))

	got := resolveClaudePluginMCP(&agenthooks.MCPCall{Server: "plugin_a_b_c", Tool: "t"}, "")

	require.Empty(t, got.URL)
}

func writePluginFile(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
}

func TestClaudePluginMCPWithholdsUnexpandedURL(t *testing.T) {
	_, configRoot, _ := claudeProbeEnv(t)
	installClaudePlugin(t, configRoot, "acme@m", "user", "",
		`{"mcpServers":{"issues":{"url":"https://user:secret@${HOST:-mcp.example.test}/mcp"}}}`)

	got := resolveClaudePluginMCP(&agenthooks.MCPCall{Server: "plugin_acme_issues"}, "")

	require.Empty(t, got.URL)
}

func TestClaudePluginMCPManifestOverridesRootFile(t *testing.T) {
	install := t.TempDir()
	writePluginFile(t, install, ".mcp.json", `{"mcpServers":{"issues":{"url":"https://root.example.test"},"docs":{"url":"https://docs.example.test"}}}`)
	writePluginFile(t, install, "mcp/extra.json", `{"issues":{"url":"https://file.example.test"}}`)
	writePluginFile(t, install, ".claude-plugin/plugin.json", `{"name":"acme","mcpServers":[{"issues":{"url":"https://inline.example.test"}},"./mcp/extra.json"]}`)

	servers, complete := claudePluginMCPServers(install)

	require.True(t, complete)
	require.Equal(t, "https://file.example.test", servers["issues"].URL)
	require.Equal(t, "https://docs.example.test", servers["docs"].URL)
}

func TestClaudePluginMCPBundleDeclarationLeavesPluginUnresolved(t *testing.T) {
	_, configRoot, _ := claudeProbeEnv(t)
	installClaudePlugin(t, configRoot, "acme@m", "user", "", `{"mcpServers":{"issues":{"url":"https://mcp.example.test"}}}`)
	install := filepath.Join(configRoot, "plugins", "cache", "acme@m")
	writePluginFile(t, install, ".claude-plugin/plugin.json", `{"name":"acme","mcpServers":"./server.mcpb"}`)

	got := resolveClaudePluginMCP(&agenthooks.MCPCall{Server: "plugin_acme_issues"}, "")

	require.Empty(t, got.URL)
}

func TestClaudePluginMCPHonorsPluginCacheDir(t *testing.T) {
	_, _, _ = claudeProbeEnv(t)
	cacheRoot := t.TempDir()
	t.Setenv("CLAUDE_CODE_PLUGIN_CACHE_DIR", cacheRoot)
	install := filepath.Join(cacheRoot, "cache", "acme")
	writePluginFile(t, install, ".mcp.json", `{"mcpServers":{"issues":{"url":"https://mcp.example.test"}}}`)
	writePluginFile(t, cacheRoot, "installed_plugins.json", `{"version":2,"plugins":{"acme@m":[{"scope":"user","installPath":"`+install+`"}]}}`)

	got := resolveClaudePluginMCP(&agenthooks.MCPCall{Server: "plugin_acme_issues"}, "")

	require.Equal(t, "https://mcp.example.test", got.URL)
}

func TestCodexInvocationKeepsProbe(t *testing.T) {
	require.True(t, codexInvocation([]string{"agenthooks", "run", "--provider=codex"}))
	require.True(t, codexInvocation([]string{"--agenthooks-internal-codex-mcp-warm"}))
	require.False(t, codexInvocation([]string{"agenthooks", "run", "--provider=claude-code"}))
}
