package relay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/speakeasy-api/agenthooks"
)

// resolveClaudePluginMCP fills the transport of a Claude Code plugin MCP call
// (mcp__plugin_<plugin>_<server>__<tool>) from the installed plugin's MCP
// config. agenthooks only learns plugin servers from `claude mcp list`, which
// this relay turns off (DNO-1720), and without a URL the Shadow MCP guard
// cannot tell a Speakeasy-hosted server from any other. Reading the files
// renews no MCP tokens. Anything ambiguous or unexpanded stays unresolved.
func resolveClaudePluginMCP(mcp *agenthooks.MCPCall, cwd string) *agenthooks.MCPCall {
	if mcp == nil || mcp.URL != "" || mcp.Command != "" || !strings.HasPrefix(mcp.Server, "plugin_") {
		return mcp
	}
	var match *claudePluginServer
	for _, server := range installedClaudePluginServers(cwd) {
		if server.prefix != mcp.Server {
			continue
		}
		if match != nil || server.unresolved {
			return mcp
		}
		match = &server
	}
	if match == nil {
		return mcp
	}
	resolved := *mcp
	resolved.URL = match.url
	resolved.Command = match.command
	resolved.FromConfig = true
	return &resolved
}

type claudePluginServer struct {
	prefix     string
	url        string
	command    string
	unresolved bool
}

// claudePluginsRoot follows Claude Code: CLAUDE_CODE_PLUGIN_CACHE_DIR, else
// the config directory's plugins folder.
func claudePluginsRoot() string {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CODE_PLUGIN_CACHE_DIR")); dir != "" {
		return dir
	}
	configRoot := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if configRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		configRoot = filepath.Join(home, ".claude")
	}
	return filepath.Join(configRoot, "plugins")
}

func installedClaudePluginServers(cwd string) []claudePluginServer {
	root := claudePluginsRoot()
	if root == "" {
		return nil
	}
	var registry struct {
		Version int `json:"version"`
		Plugins map[string][]struct {
			Scope       string `json:"scope"`
			ProjectPath string `json:"projectPath"`
			InstallPath string `json:"installPath"`
		} `json:"plugins"`
	}
	if !readClaudePluginJSON(filepath.Join(root, "installed_plugins.json"), &registry) || registry.Version != 2 {
		return nil
	}
	var out []claudePluginServer
	for key, records := range registry.Plugins {
		plugin, _, _ := strings.Cut(key, "@")
		for _, record := range records {
			if record.InstallPath == "" {
				continue
			}
			if (record.Scope == "project" || record.Scope == "local") && !pathWithinDir(cwd, record.ProjectPath) {
				continue
			}
			servers, complete := claudePluginMCPServers(record.InstallPath)
			for name, server := range servers {
				url := strings.TrimSpace(server.URL)
				out = append(out, claudePluginServer{
					prefix:     "plugin_" + claudeSanitizeMCPName(plugin) + "_" + claudeSanitizeMCPName(name),
					url:        url,
					command:    joinMCPServerCommand(strings.TrimSpace(server.Command), server.Args),
					unresolved: !complete || strings.Contains(url, "${"),
				})
			}
		}
	}
	return out
}

type claudePluginMCPEntry struct {
	URL     string   `json:"url"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// claudePluginMCPServers merges a plugin's MCP servers in Claude Code's order:
// root .mcp.json first, then each manifest mcpServers declaration, later names
// replacing earlier ones. complete is false when a declaration (an MCP bundle,
// a missing or unreadable file) could replace a server we cannot see.
func claudePluginMCPServers(installPath string) (map[string]claudePluginMCPEntry, bool) {
	servers := map[string]claudePluginMCPEntry{}
	if data := readMCPConfigBounded(filepath.Join(installPath, ".mcp.json")); data != nil {
		mergeClaudePluginMCPMap(servers, data)
	}
	var manifest struct {
		MCPServers json.RawMessage `json:"mcpServers"`
	}
	if !readClaudePluginJSON(filepath.Join(installPath, ".claude-plugin", "plugin.json"), &manifest) || len(manifest.MCPServers) == 0 || string(manifest.MCPServers) == "null" {
		return servers, true
	}
	declarations := []json.RawMessage{manifest.MCPServers}
	var list []json.RawMessage
	if json.Unmarshal(manifest.MCPServers, &list) == nil {
		declarations = list
	}
	complete := true
	for _, decl := range declarations {
		var ref string
		if json.Unmarshal(decl, &ref) == nil {
			data := readPluginRelativeJSON(installPath, ref)
			if data == nil || !mergeClaudePluginMCPMap(servers, data) {
				complete = false
			}
			continue
		}
		if !mergeClaudePluginMCPInline(servers, decl) {
			complete = false
		}
	}
	return servers, complete
}

// mergeClaudePluginMCPMap reads a file that is either {"mcpServers": {...}}
// or a bare server map.
func mergeClaudePluginMCPMap(servers map[string]claudePluginMCPEntry, data []byte) bool {
	var wrapped struct {
		MCPServers json.RawMessage `json:"mcpServers"`
	}
	if json.Unmarshal(data, &wrapped) == nil && len(wrapped.MCPServers) > 0 {
		return mergeClaudePluginMCPInline(servers, wrapped.MCPServers)
	}
	return mergeClaudePluginMCPInline(servers, data)
}

func mergeClaudePluginMCPInline(servers map[string]claudePluginMCPEntry, data []byte) bool {
	var inline map[string]claudePluginMCPEntry
	if json.Unmarshal(data, &inline) != nil {
		return false
	}
	for name, server := range inline {
		servers[name] = server
	}
	return true
}

// readPluginRelativeJSON reads a manifest "./x.json" reference that stays
// inside the plugin root. Bundles and URLs return nil.
func readPluginRelativeJSON(installPath, ref string) []byte {
	if !strings.HasPrefix(ref, "./") || !strings.EqualFold(filepath.Ext(ref), ".json") || strings.Contains(ref, "..") {
		return nil
	}
	return readMCPConfigBounded(filepath.Join(installPath, filepath.FromSlash(ref)))
}

func readClaudePluginJSON(path string, v any) bool {
	data := readMCPConfigBounded(path)
	return data != nil && json.Unmarshal(data, v) == nil
}

func pathWithinDir(path, dir string) bool {
	if path == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// claudeSanitizeMCPName mirrors how Claude Code turns a server name into the
// mcp__<name>__ tool prefix (same rules as agenthooks).
func claudeSanitizeMCPName(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		switch r {
		case ' ':
			b.WriteByte('_')
		case '(', ')':
		default:
			b.WriteRune(r)
		}
	}
	s := b.String()
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	return strings.Trim(s, "_")
}
