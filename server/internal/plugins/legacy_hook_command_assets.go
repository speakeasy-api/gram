package plugins

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

var legacyHookTimeout = regexp.MustCompile(`--timeout=([0-9]{1,9})s`)

// legacyHookExecutableAssetsPresent recognizes emitted command templates, never
// evaluates shell input. Exact template matching ties the referenced script and
// config to this package: unrelated conventional assets cannot prove an unknown
// executable, a changed path, or a command with an appended shell expression.
func legacyHookExecutableAssetsPresent(files map[string][]byte, root, command string) bool {
	if len(command) > 65536 {
		return false
	}
	decoded := command
	const encodedPrefix = `powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -EncodedCommand `
	if strings.HasPrefix(command, encodedPrefix) {
		payload, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(command, encodedPrefix))
		if err != nil || len(payload)%2 != 0 {
			return false
		}
		units := make([]uint16, len(payload)/2)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(payload[2*i:])
		}
		decoded = string(utf16.Decode(units))
	}
	matches := legacyHookTimeout.FindAllStringSubmatch(decoded, -1)
	if len(matches) != 1 {
		return false
	}
	timeout, err := strconv.Atoi(matches[0][1])
	if err != nil {
		return false
	}
	present := func(script string) bool {
		return len(bytes.TrimSpace(files[root+"/"+script])) > 0 && len(bytes.TrimSpace(files[root+"/speakeasy.json"])) > 0
	}
	// Before Codex gained the stable-payload wrapper it used the same direct
	// Bash and -File commands as the other clients, with ${PLUGIN_ROOT}.
	for _, source := range []struct{ variable, provider string }{
		{"CLAUDE_PLUGIN_ROOT", "claude-code"},
		{"CURSOR_PLUGIN_ROOT", "cursor"},
		{"PLUGIN_ROOT", "codex"},
		{"COPILOT_PLUGIN_ROOT", "copilot"},
	} {
		for _, variable := range []string{"$" + source.variable, "${" + source.variable + "}"} {
			for _, async := range []bool{false, true} {
				if command == hooksBootstrapCommand(variable, source.provider, timeout, async) {
					return present("hooks/bootstrap.sh")
				}
				windows := fmt.Sprintf(`powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -File "%s\hooks\bootstrap.ps1" --config="%s\speakeasy.json" agenthooks run --provider=%s --timeout=%ds`, variable, variable, source.provider, timeout)
				if async {
					windows += " --async"
				}
				if command == windows {
					return present("hooks/bootstrap.ps1")
				}
			}
		}
	}
	if command == copilotHooksPowerShellCommand(timeout) {
		return present("hooks/bootstrap.ps1")
	}
	// These wrappers discover cached runtime generations, but their packaged
	// refresh source must still exist. Match the entire wrapper, not just a
	// bootstrap.sh/config substring somewhere inside arbitrary shell code.
	for _, async := range []bool{false, true} {
		for _, failOpen := range []bool{false, true} {
			if command == codexHooksBootstrapCommand(timeout, async, failOpen) {
				return present("hooks/bootstrap.sh")
			}
			if command == codexHooksPowerShellCommand(timeout, async, failOpen) {
				return present("hooks/bootstrap.ps1")
			}
		}
	}
	return false
}

// Client roots are not interchangeable: a packaged script is not resolvable
// through a different client's environment variable, even if its name matches.
func legacyHookCommandForDialectAssetsPresent(files map[string][]byte, root, command, dialect string) bool {
	provider, known := map[string]string{"nested": "claude-code", "cursor": "cursor", "codex": "codex", "copilot": "copilot"}[dialect]
	if !known {
		return false
	}
	if strings.HasPrefix(command, "powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -EncodedCommand ") {
		return dialect == "codex" && legacyHookExecutableAssetsPresent(files, root, command)
	}
	return strings.Contains(command, "--provider="+provider) && legacyHookExecutableAssetsPresent(files, root, command)
}
