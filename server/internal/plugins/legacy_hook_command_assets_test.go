package plugins

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/stretchr/testify/require"
)

func TestLegacyHookCommandAssets(t *testing.T) {
	t.Parallel()
	const root = "example-observability"
	files := map[string][]byte{
		root + "/hooks/bootstrap.sh":  []byte("script"),
		root + "/hooks/bootstrap.ps1": []byte("script"),
		root + "/speakeasy.json":      []byte(`{"project":"project"}`),
	}
	commands := map[string]string{
		"claude":                     hooksBootstrapCommand(`$CLAUDE_PLUGIN_ROOT`, "claude-code", 60, false),
		"cursor":                     hooksBootstrapCommand(`$CURSOR_PLUGIN_ROOT`, "cursor", 300, false),
		"copilot bash":               hooksBootstrapCommand(`$COPILOT_PLUGIN_ROOT`, "copilot", 45, false),
		"copilot powershell":         copilotHooksPowerShellCommand(45),
		"historical codex Unix only": hooksBootstrapCommand(`${PLUGIN_ROOT}`, "codex", 60, true),
		"historical codex Windows":   `powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -File "${PLUGIN_ROOT}\hooks\bootstrap.ps1" --config="${PLUGIN_ROOT}\speakeasy.json" agenthooks run --provider=codex --timeout=60s --async`,
	}
	for _, async := range []bool{false, true} {
		for _, failOpen := range []bool{false, true} {
			// Include all wrapper option combinations, independent of today's events.
			commands[fmt.Sprintf("codex bash async=%t failOpen=%t", async, failOpen)] = codexHooksBootstrapCommand(17, async, failOpen)
			commands[fmt.Sprintf("codex powershell async=%t failOpen=%t", async, failOpen)] = codexHooksPowerShellCommand(17, async, failOpen)
		}
	}
	for name, command := range commands {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.True(t, legacyHookExecutableAssetsPresent(files, root, command))
			for _, asset := range []string{"speakeasy.json", "hooks/bootstrap.sh", "hooks/bootstrap.ps1"} {
				partial := maps.Clone(files)
				delete(partial, root+"/"+asset)
				windows := strings.HasPrefix(command, "powershell.exe") || strings.HasPrefix(command, "& ")
				if asset == "speakeasy.json" || (windows && strings.HasSuffix(asset, ".ps1")) || (!windows && strings.HasSuffix(asset, ".sh")) {
					require.False(t, legacyHookExecutableAssetsPresent(partial, root, command), asset)
				}
			}
		})
	}
	bash := commands["claude"]
	for _, command := range []string{
		"", "echo installed", "unknown --timeout=60s",
		strings.ReplaceAll(bash, "bootstrap.sh", "missing.sh"),
		strings.ReplaceAll(bash, "speakeasy.json", "missing.json"),
		strings.ReplaceAll(bash, "hooks/bootstrap.sh", "../hooks/bootstrap.sh"),
		strings.ReplaceAll(bash, "$CLAUDE_PLUGIN_ROOT", "/tmp/unrelated"),
		strings.Replace(bash, "bash ", "sh ", 1),
		bash + "; echo unexpected", bash + "\nexit 0",
		strings.ReplaceAll(codexHooksBootstrapCommand(60, false, false), "bootstrap.sh", "different.sh"),
		strings.ReplaceAll(copilotHooksPowerShellCommand(60), "bootstrap.ps1", "different.ps1"),
		`powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -EncodedCommand not-base64`,
	} {
		require.False(t, legacyHookExecutableAssetsPresent(files, root, command), command)
	}
	// Changing the declared path inside an encoded wrapper must also fail,
	// even though the conventional Windows bootstrap remains packaged.
	const prefix = `powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -EncodedCommand `
	encoded := strings.TrimPrefix(codexHooksPowerShellCommand(60, false, false), prefix)
	payload, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	units := make([]uint16, len(payload)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(payload[2*i:])
	}
	for _, changed := range []string{"bootstrap.ps1", "speakeasy.json"} {
		script := strings.ReplaceAll(string(utf16.Decode(units)), changed, "missing.asset")
		changedUnits := utf16.Encode([]rune(script))
		changedBytes := make([]byte, len(changedUnits)*2)
		for i, unit := range changedUnits {
			binary.LittleEndian.PutUint16(changedBytes[2*i:], unit)
		}
		require.False(t, legacyHookExecutableAssetsPresent(files, root, prefix+base64.StdEncoding.EncodeToString(changedBytes)))
	}
}

func TestLegacyHookCommandsReferencePackagedAssets(t *testing.T) {
	t.Parallel()
	cfg := GenerateConfig{OrgName: "Example", ServerURL: "https://example.com", ProjectSlug: "project", OrgID: "org_example", HooksAPIKey: "test-hooks-key", Version: "1.0.0"}
	files, err := GeneratePluginPackages(nil, cfg)
	require.NoError(t, err)
	for _, platform := range []struct{ root, dialect string }{
		{"example-observability", "nested"},
		{"cursor-plugins/example-observability-cursor", "cursor"},
		{"example-observability-codex", "codex"},
		{"example-observability-copilot", "copilot"},
	} {
		t.Run(platform.dialect, func(t *testing.T) {
			t.Parallel()
			require.True(t, legacyHookCommandsPresent(files, platform.root, platform.dialect))
			wrongClient := hooksBootstrapCommand(`$CLAUDE_PLUGIN_ROOT`, "claude-code", 60, false)
			if platform.dialect == "nested" {
				wrongClient = hooksBootstrapCommand(`$CURSOR_PLUGIN_ROOT`, "cursor", 60, false)
			}
			require.True(t, legacyHookExecutableAssetsPresent(files, platform.root, wrongClient))
			require.False(t, legacyHookCommandForDialectAssetsPresent(files, platform.root, wrongClient, platform.dialect), "another client's root variable is not a resolvable packaged asset")
			for _, target := range []string{"bootstrap.sh", "speakeasy.json"} {
				changed := maps.Clone(files)
				manifest := platform.root + "/hooks/hooks.json"
				changed[manifest] = []byte(strings.ReplaceAll(string(files[manifest]), target, "absent.asset"))
				require.False(t, legacyHookCommandsPresent(changed, platform.root, platform.dialect), "manifest targets absent asset despite unrelated bootstrap: %s", target)
			}
			// Optional fields must be checked by their actual command, not simply by
			// the existence of an unrelated hooks/bootstrap.ps1.
			for _, field := range []string{"commandWindows", "powershell"} {
				command := map[string]string{"type": "command", "command": hooksBootstrapCommand(`${PLUGIN_ROOT}`, "codex", 60, false), "bash": hooksBootstrapCommand(`$COPILOT_PLUGIN_ROOT`, "copilot", 60, false), field: `echo not-a-packaged-script`}
				var entry any = command
				if platform.dialect == "nested" || platform.dialect == "codex" {
					entry = map[string]any{"hooks": []any{command}}
				}
				document := map[string]any{"version": 1, "hooks": map[string]any{"Event": []any{entry}}}
				changed := maps.Clone(files)
				encoded, marshalErr := json.Marshal(document)
				require.NoError(t, marshalErr)
				changed[platform.root+"/hooks/hooks.json"] = encoded
				require.False(t, legacyHookCommandsPresent(changed, platform.root, platform.dialect), field)
			}
		})
	}
}
