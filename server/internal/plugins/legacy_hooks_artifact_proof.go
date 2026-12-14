package plugins

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"

	"github.com/speakeasy-api/gram/hooks/relay"
	"github.com/speakeasy-api/gram/server/internal/plugins/naming"
)

// This is a reconciliation-only proof for known published layouts, not a new
// carry policy. Unknown/partial layouts must block reconciliation rather than
// turn a directory containing only metadata into evidence of working hooks.
func completeLegacyHooksArtifacts(files map[string][]byte, orgName string) bool {
	slug := naming.ObservabilitySlug(orgName)
	// The caller binds Claude's Org to the authoritative organization. Every
	// companion runtime must carry that same organization and destination, not
	// just usable credentials.
	var pinned relay.FileConfig
	if json.Unmarshal(files[slug+"/speakeasy.json"], &pinned) != nil || pinned.Org == "" {
		return false
	}
	for _, platform := range []struct{ root, metadata, dialect string }{
		{slug, ".claude-plugin/plugin.json", "nested"}, // Claude Code and Cowork share this package.
		{cursorPluginRoot + "/" + slug + "-cursor", ".cursor-plugin/plugin.json", "cursor"},
		{slug + "-codex", ".codex-plugin/plugin.json", "codex"},
		{slug + "-copilot", "plugin.json", "copilot"},
	} {
		var metadata struct {
			Name  string `json:"name"`
			Hooks string `json:"hooks"`
		}
		if json.Unmarshal(files[platform.root+"/"+platform.metadata], &metadata) != nil || metadata.Name != path.Base(platform.root) {
			return false
		}
		if platform.dialect == "codex" && metadata.Hooks != "./hooks/hooks.json" && metadata.Hooks != "hooks/hooks.json" {
			return false
		}
		if !legacyHooksRuntimePresent(files, platform.root, pinned) || !legacyHookCommandsPresent(files, platform.root, platform.dialect) {
			return false
		}
	}
	openCode := slug + "-opencode"
	if !legacyHooksRuntimePresent(files, openCode, pinned) || !legacyHookModulePresent(files, openCode, "plugin/agenthooks.ts") {
		return false
	}
	for _, platform := range []struct{ root, module string }{
		{slug + "-openclaw", "index.js"},
		{slug + "-pi", relay.PiExtensionFile},
		{slug + "-vibe", "ai.mistral.vibe/hooks.toml"},
	} {
		present := false
		for name := range files {
			if strings.HasPrefix(name, platform.root+"/") {
				present = true
				break
			}
		}
		// These platforms were added later; absence is legitimate, partial presence is not.
		if !present {
			continue
		}
		if !legacyHooksRuntimePresent(files, platform.root, pinned) || !legacyHookModulePresent(files, platform.root, platform.module) {
			return false
		}
		if strings.HasSuffix(platform.root, "-openclaw") {
			var manifest struct {
				ID string `json:"id"`
			}
			var pkg struct {
				OpenClaw struct {
					Extensions []string `json:"extensions"`
				} `json:"openclaw"`
			}
			if json.Unmarshal(files[platform.root+"/openclaw.plugin.json"], &manifest) != nil || manifest.ID != "speakeasy-observability" || json.Unmarshal(files[platform.root+"/package.json"], &pkg) != nil || len(pkg.OpenClaw.Extensions) != 1 || pkg.OpenClaw.Extensions[0] != "./index.js" {
				return false
			}
		}
		if strings.HasSuffix(platform.root, "-vibe") {
			var manifest struct {
				Name       string                     `json:"name"`
				Extensions map[string]json.RawMessage `json:"extensions"`
			}
			if json.Unmarshal(files[platform.root+"/plugin.json"], &manifest) != nil || manifest.Name != slug || len(manifest.Extensions["ai.mistral.vibe"]) == 0 {
				return false
			}
			var extension struct {
				SchemaVersion int `json:"schemaVersion"`
			}
			if json.Unmarshal(manifest.Extensions["ai.mistral.vibe"], &extension) != nil || extension.SchemaVersion != 1 {
				return false
			}
			// No version marker identifies this TOML dialect. Accept the known emitted
			// document, not an arbitrary nonempty file; unknown layouts remain blocked.
			if !bytes.Equal(bytes.TrimSpace(files[platform.root+"/ai.mistral.vibe/hooks.toml"]), bytes.TrimSpace(renderVibeHooksTOML())) {
				return false
			}
		}
	}

	return true
}

// A prior verification is not proof that the repository still has those files.
// Recorded optional platforms must remain complete too, even if their entire
// root disappeared since verification.
func completeRecordedBootstrapHooksArtifacts(files map[string][]byte, snapshot []byte, orgName string) bool {
	if !completeLegacyHooksArtifacts(files, orgName) {
		return false
	}
	var identity struct {
		OrgID string `json:"org_id"`
	}
	var runtime relay.FileConfig
	slug := naming.ObservabilitySlug(orgName)
	if json.Unmarshal(snapshot, &identity) != nil || identity.OrgID == "" || json.Unmarshal(files[slug+"/speakeasy.json"], &runtime) != nil || runtime.Org != identity.OrgID {
		return false
	}
	platforms := naming.PublishedHooksPlatforms(snapshot)
	if len(platforms) == 0 {
		return false
	}
	for _, platform := range platforms {
		root := slug + "-" + platform
		switch platform {
		case "claude":
			root = slug
		case "cursor":
			root = cursorPluginRoot + "/" + root
		case "codex", "opencode", "copilot", "openclaw", "pi", "vibe":
		default:
			return false
		}
		if !legacyHooksRuntimePresent(files, root, runtime) {
			return false
		}
	}
	return true
}

func legacyHooksRuntimePresent(files map[string][]byte, root string, pinned relay.FileConfig) bool {
	var cfg relay.FileConfig
	return json.Unmarshal(files[root+"/speakeasy.json"], &cfg) == nil && cfg.Org == pinned.Org && cfg.ServerURL != "" && cfg.ServerURL == pinned.ServerURL && cfg.Project != "" && cfg.Project == pinned.Project &&
		(cfg.HooksAPIKey != "" || cfg.BrowserLogin) && len(bytes.TrimSpace(files[root+"/hooks/bootstrap.sh"])) > 0
}

func legacyHookModulePresent(files map[string][]byte, root, module string) bool {
	content := files[root+"/"+module]
	var expected []byte
	switch module {
	case "plugin/agenthooks.ts":
		expected = []byte(opencodeObservabilityShim)
	case "index.js":
		expected = []byte(openclawObservabilityShim)
	case relay.PiExtensionFile:
		expected = relay.RenderPiExtensionForBootstrap()
	case "ai.mistral.vibe/hooks.toml":
		expected = renderVibeHooksTOML()
	default:
		return false
	}
	// Modules declare executable paths too. Unknown or modified modules cannot
	// be proved by the mere presence of an unrelated conventional bootstrap.
	return bytes.Equal(bytes.TrimSpace(content), bytes.TrimSpace(expected)) && (!bytes.Contains(content, []byte("bootstrap.ps1")) || len(bytes.TrimSpace(files[root+"/hooks/bootstrap.ps1"])) > 0)
}

// Older releases may have fewer events or no Windows command. Validate every
// registered command without requiring today's exact event list or timeouts.
func legacyHookCommandsPresent(files map[string][]byte, root, dialect string) bool {
	var manifest struct {
		Version *int                         `json:"version"`
		Hooks   map[string][]json.RawMessage `json:"hooks"`
	}
	if json.Unmarshal(files[root+"/hooks/hooks.json"], &manifest) != nil || len(manifest.Hooks) == 0 {
		return false
	}
	if (dialect == "cursor" || dialect == "copilot") && (manifest.Version == nil || *manifest.Version != 1) {
		return false
	}
	for event, entries := range manifest.Hooks {
		if strings.TrimSpace(event) == "" || len(entries) == 0 {
			return false
		}
		for _, entry := range entries {
			commands := []json.RawMessage{entry}
			if dialect == "nested" || dialect == "codex" {
				var group struct {
					Hooks []json.RawMessage `json:"hooks"`
				}
				if json.Unmarshal(entry, &group) != nil || len(group.Hooks) == 0 {
					return false
				}
				commands = group.Hooks
			}
			for _, raw := range commands {
				var command struct {
					Type           string `json:"type"`
					Command        string `json:"command"`
					Bash           string `json:"bash"`
					PowerShell     string `json:"powershell"`
					CommandWindows string `json:"commandWindows"`
				}
				if json.Unmarshal(raw, &command) != nil {
					return false
				}
				if dialect != "cursor" && command.Type != "command" {
					return false
				}
				executable := command.Command
				if dialect == "copilot" {
					executable = command.Bash
				}
				if !legacyHookCommandForDialectAssetsPresent(files, root, executable, dialect) {
					return false
				}
				for _, optional := range []string{command.CommandWindows, command.PowerShell} {
					if optional != "" && !legacyHookCommandForDialectAssetsPresent(files, root, optional, dialect) {
						return false
					}
				}
			}
		}
	}
	return true
}
