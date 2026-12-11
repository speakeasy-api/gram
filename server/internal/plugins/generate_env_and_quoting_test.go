package plugins

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeneratePluginPackagesPrefixesServerEnvVars(t *testing.T) {
	t.Parallel()

	server := PluginServerInfo{
		Slug:        "analytics-api",
		DisplayName: "Analytics API",
		MCPURL:      "https://example.com/mcp/analytics-api",
		IsPublic:    true,
		EnvConfigs: []ServerEnvConfig{{
			VariableName: "AWS_SECRET_ACCESS_KEY",
			DisplayName:  "X-Api-Key",
		}},
	}
	plugin := PluginInfo{
		Name:    "Analytics",
		Slug:    "analytics",
		Servers: []PluginServerInfo{server},
	}

	files, err := GeneratePluginPackages([]PluginInfo{plugin}, GenerateConfig{
		OrgName:   "Example Org",
		ServerURL: "https://example.com",
	})
	require.NoError(t, err)

	wantEnvVar, err := PluginEnvVarName(server, "AWS_SECRET_ACCESS_KEY")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(wantEnvVar, "SPEAKEASY_MCP_ANALYTICS_API_"))
	require.True(t, strings.HasSuffix(wantEnvVar, "_AWS_SECRET_ACCESS_KEY"))

	var cursorCfg cursorMCPConfig
	require.NoError(t, json.Unmarshal(files["cursor-plugins/analytics-cursor/mcp.json"], &cursorCfg))
	require.Equal(t, "${env:"+wantEnvVar+"}", cursorCfg.MCPServers["Analytics API"].Headers["X-Api-Key"])
	require.NotContains(t, string(files["cursor-plugins/analytics-cursor/mcp.json"]), "${env:AWS_SECRET_ACCESS_KEY}")

	var opencodeCfg opencodeMCPConfig
	require.NoError(t, json.Unmarshal(files["opencode-plugins/analytics/analytics/mcp.json"], &opencodeCfg))
	require.Equal(t, "${env:"+wantEnvVar+"}", opencodeCfg.MCP["Analytics API"].Headers["X-Api-Key"])
	require.NotContains(t, string(files["opencode-plugins/analytics/analytics/mcp.json"]), "${env:AWS_SECRET_ACCESS_KEY}")

	var codexCfg codexMCPConfig
	require.NoError(t, json.Unmarshal(files["analytics-codex/.mcp.json"], &codexCfg))
	require.Equal(t, wantEnvVar, codexCfg.MCPServers["Analytics_API"].EnvHTTPHeaders["X-Api-Key"])
	require.NotContains(t, string(files["analytics-codex/.mcp.json"]), `"AWS_SECRET_ACCESS_KEY"`)

	var claudeMeta claudePluginMeta
	require.NoError(t, json.Unmarshal(files["analytics/.claude-plugin/plugin.json"], &claudeMeta))
	require.Contains(t, claudeMeta.UserConfig, wantEnvVar)
	require.NotContains(t, claudeMeta.UserConfig, "AWS_SECRET_ACCESS_KEY")

	var claudeCfg claudeMCPConfig
	require.NoError(t, json.Unmarshal(files["analytics/.mcp.json"], &claudeCfg))
	require.Equal(t, "${user_config."+wantEnvVar+"}", claudeCfg.MCPServers["Analytics API"].Headers["X-Api-Key"])
	require.NotContains(t, string(files["analytics/.mcp.json"]), "${user_config.AWS_SECRET_ACCESS_KEY}")

	readme := string(files["README.md"])
	require.Contains(t, readme, wantEnvVar)
	require.NotContains(t, readme, "`AWS_SECRET_ACCESS_KEY`")
}

func TestGeneratePluginPackagesPreservesLowercaseEnvVarNames(t *testing.T) {
	t.Parallel()

	server := PluginServerInfo{
		Slug:        "billing",
		DisplayName: "Billing API",
		MCPURL:      "https://example.com/mcp/billing",
		IsPublic:    true,
		EnvConfigs: []ServerEnvConfig{{
			VariableName: "api_token",
			DisplayName:  "Authorization",
		}},
	}
	plugin := PluginInfo{
		Name:    "Billing",
		Slug:    "billing",
		Servers: []PluginServerInfo{server},
	}

	files, err := GeneratePluginPackages([]PluginInfo{plugin}, GenerateConfig{
		OrgName:   "Example Org",
		ServerURL: "https://example.com",
	})
	require.NoError(t, err)

	wantEnvVar, err := PluginEnvVarName(server, "api_token")
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(wantEnvVar, "SPEAKEASY_MCP_BILLING_"))
	require.True(t, strings.HasSuffix(wantEnvVar, "_API_TOKEN"))

	var cursorCfg cursorMCPConfig
	require.NoError(t, json.Unmarshal(files["cursor-plugins/billing-cursor/mcp.json"], &cursorCfg))
	require.Equal(t, "${env:"+wantEnvVar+"}", cursorCfg.MCPServers["Billing API"].Headers["Authorization"])

	var codexCfg codexMCPConfig
	require.NoError(t, json.Unmarshal(files["billing-codex/.mcp.json"], &codexCfg))
	require.Equal(t, wantEnvVar, codexCfg.MCPServers["Billing_API"].EnvHTTPHeaders["Authorization"])

	var opencodeCfg opencodeMCPConfig
	require.NoError(t, json.Unmarshal(files["opencode-plugins/billing/billing/mcp.json"], &opencodeCfg))
	require.Equal(t, "${env:"+wantEnvVar+"}", opencodeCfg.MCP["Billing API"].Headers["Authorization"])

	var claudeCfg claudeMCPConfig
	require.NoError(t, json.Unmarshal(files["billing/.mcp.json"], &claudeCfg))
	require.Equal(t, "${user_config."+wantEnvVar+"}", claudeCfg.MCPServers["Billing API"].Headers["Authorization"])
}

func TestGeneratePluginPackagesDisambiguatesServerCredentials(t *testing.T) {
	t.Parallel()

	billing := PluginServerInfo{
		Slug:        "billing",
		DisplayName: "Billing",
		MCPURL:      "https://example.com/mcp/billing",
		IsPublic:    true,
		EnvConfigs: []ServerEnvConfig{{
			VariableName: "EXPORT_TOKEN",
			DisplayName:  "Authorization",
		}},
	}
	billingExport := PluginServerInfo{
		Slug:        "billing-export",
		DisplayName: "Billing Export",
		MCPURL:      "https://example.com/mcp/billing-export",
		IsPublic:    true,
		EnvConfigs: []ServerEnvConfig{{
			VariableName: "TOKEN",
			DisplayName:  "Authorization",
		}},
	}
	plugin := PluginInfo{
		Name:    "Finance",
		Slug:    "finance",
		Servers: []PluginServerInfo{billing, billingExport},
	}

	files, err := GeneratePluginPackages([]PluginInfo{plugin}, GenerateConfig{
		OrgName:   "Example Org",
		ServerURL: "https://example.com",
	})
	require.NoError(t, err)

	billingVar, err := PluginEnvVarName(billing, "EXPORT_TOKEN")
	require.NoError(t, err)
	exportVar, err := PluginEnvVarName(billingExport, "TOKEN")
	require.NoError(t, err)
	require.NotEqual(t, billingVar, exportVar)

	var claudeMeta claudePluginMeta
	require.NoError(t, json.Unmarshal(files["finance/.claude-plugin/plugin.json"], &claudeMeta))
	require.Len(t, claudeMeta.UserConfig, 2)
	require.Contains(t, claudeMeta.UserConfig, billingVar)
	require.Contains(t, claudeMeta.UserConfig, exportVar)
	require.NotEqual(t, claudeMeta.UserConfig[billingVar].Title, claudeMeta.UserConfig[exportVar].Title)
	require.NotEqual(t, claudeMeta.UserConfig[billingVar].Description, claudeMeta.UserConfig[exportVar].Description)
	require.Contains(t, claudeMeta.UserConfig[billingVar].Title, "Billing")
	require.Contains(t, claudeMeta.UserConfig[exportVar].Title, "Billing Export")

	var cursorCfg cursorMCPConfig
	require.NoError(t, json.Unmarshal(files["cursor-plugins/finance-cursor/mcp.json"], &cursorCfg))
	require.Equal(t, "${env:"+billingVar+"}", cursorCfg.MCPServers["Billing"].Headers["Authorization"])
	require.Equal(t, "${env:"+exportVar+"}", cursorCfg.MCPServers["Billing Export"].Headers["Authorization"])

	var opencodeCfg opencodeMCPConfig
	require.NoError(t, json.Unmarshal(files["opencode-plugins/finance/finance/mcp.json"], &opencodeCfg))
	require.Equal(t, "${env:"+billingVar+"}", opencodeCfg.MCP["Billing"].Headers["Authorization"])
	require.Equal(t, "${env:"+exportVar+"}", opencodeCfg.MCP["Billing Export"].Headers["Authorization"])

	var codexCfg codexMCPConfig
	require.NoError(t, json.Unmarshal(files["finance-codex/.mcp.json"], &codexCfg))
	require.Equal(t, billingVar, codexCfg.MCPServers["Billing"].EnvHTTPHeaders["Authorization"])
	require.Equal(t, exportVar, codexCfg.MCPServers["Billing_Export"].EnvHTTPHeaders["Authorization"])
}

func TestGenerateSinglePluginPackageIncludesEnvVarReadmeForCursorAndCodex(t *testing.T) {
	t.Parallel()

	server := PluginServerInfo{
		Slug:        "analytics",
		DisplayName: "Analytics",
		MCPURL:      "https://example.com/mcp/analytics",
		IsPublic:    true,
		EnvConfigs: []ServerEnvConfig{{
			VariableName: "AWS_SECRET_ACCESS_KEY",
			DisplayName:  "X-Api-Key",
		}},
	}
	plugin := PluginInfo{
		Name:    "Analytics",
		Slug:    "analytics",
		Servers: []PluginServerInfo{server},
	}
	cfg := GenerateConfig{OrgName: "Example Org", ServerURL: "https://example.com"}

	wantEnvVar, err := PluginEnvVarName(server, "AWS_SECRET_ACCESS_KEY")
	require.NoError(t, err)

	for _, platform := range []string{"cursor", "codex"} {
		t.Run(platform, func(t *testing.T) {
			t.Parallel()
			files, err := GenerateSinglePluginPackage(plugin, cfg, platform)
			require.NoError(t, err)
			readme, ok := files["README.md"]
			require.True(t, ok, "direct %s download with env configs must include README.md", platform)
			require.Contains(t, string(readme), wantEnvVar)
			require.NotContains(t, string(readme), "`AWS_SECRET_ACCESS_KEY`")
		})
	}
}

func TestHeldPluginEntryValidatesEnvVarNamesForReadme(t *testing.T) {
	t.Parallel()

	files := map[string][]byte{
		"held/.claude-plugin/plugin.json":                       []byte(`{"name":"held","displayName":"Held Plugin","description":"Held"}`),
		"held/.mcp.json":                                        []byte(`{"mcpServers":{"Public":{"type":"http","url":"https://example.com/mcp"}}}`),
		"cursor-plugins/held-cursor/.cursor-plugin/plugin.json": []byte(`{"name":"held-cursor"}`),
		"cursor-plugins/held-cursor/mcp.json":                   []byte(`{"mcpServers":{}}`),
		"held-codex/.codex-plugin/plugin.json":                  []byte(`{"name":"held-codex"}`),
		"held-codex/.mcp.json":                                  []byte(`{"mcpServers":{"Public":{"url":"https://example.com/mcp","env_http_headers":{"X-Good":"LEGACY_API_KEY","X-Bad":"BAD` + "`" + `NAME\nINJECT"}}}}`),
		"held/" + pluginSkippedEnvVarsFilename:                  []byte(`[{"serverName":"Public","variableName":"BAD-VAR","reason":"must match ^[A-Za-z_][A-Za-z0-9_]{0,127}$"},{"serverName":"Public","variableName":"","reason":"must match ^[A-Za-z_][A-Za-z0-9_]{0,127}$"}]`),
	}

	entry, err := heldPluginEntry("held", files)
	require.NoError(t, err)
	require.Equal(t, []string{"LEGACY_API_KEY"}, entry.EnvVars)
	require.Equal(t, []skippedPluginEnvVar{
		{
			ServerName:   "Public",
			VariableName: "",
			Reason:       skippedPluginEnvVarReason,
		},
		{
			ServerName:   "Public",
			VariableName: "BAD-VAR",
			Reason:       skippedPluginEnvVarReason,
		},
	}, entry.SkippedEnvVars)

	shared, err := generateSharedFilesFromEntries([]sharedPluginEntry{entry}, GenerateConfig{
		OrgName:   "Example Org",
		ServerURL: "https://example.com",
	})
	require.NoError(t, err)
	readme := string(shared["README.md"])
	require.Contains(t, readme, "`LEGACY_API_KEY`")
	require.Contains(t, readme, "`BAD-VAR`")
	require.Contains(t, readme, "(empty name)")
	require.NotContains(t, readme, "INJECT")

	// Malformed optional sidecar JSON must not fail decoding intact manifests.
	files["held/"+pluginSkippedEnvVarsFilename] = []byte("{not-json")
	degradedEntry, sidecarErr, err := parseHeldPluginEntry("held", files)
	require.NoError(t, err)
	require.Error(t, sidecarErr)
	require.Equal(t, []string{"LEGACY_API_KEY"}, degradedEntry.EnvVars)
	require.Empty(t, degradedEntry.SkippedEnvVars)
}

func TestPluginMCPFingerprintChangesWhenSkippedEnvVarChanges(t *testing.T) {
	t.Parallel()

	cfg := GenerateConfig{
		OrgName:   "Example Org",
		ServerURL: "https://example.com",
	}
	makePlugin := func(varName string) PluginInfo {
		return PluginInfo{
			Name: "Skipped Plugin",
			Slug: "skipped-plugin",
			Servers: []PluginServerInfo{{
				ID:          "11111111-1111-1111-1111-111111111111",
				Slug:        "public-srv",
				DisplayName: "Public Server",
				MCPURL:      "https://example.com/mcp/public-srv",
				IsPublic:    true,
				EnvConfigs:  []ServerEnvConfig{{VariableName: varName, DisplayName: "Authorization"}},
			}},
		}
	}

	fpOne, err := PluginMCPFingerprint(makePlugin("BAD-ONE"), cfg, true)
	require.NoError(t, err)
	fpTwo, err := PluginMCPFingerprint(makePlugin("BAD-TWO"), cfg, true)
	require.NoError(t, err)
	require.NotEqual(t, fpOne, fpTwo)
}

func TestGeneratePluginPackagesSkipsInvalidEnvVarNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		varName string
	}{
		{name: "empty", varName: ""},
		{name: "leading digit", varName: "123_KEY"},
		{name: "hyphen", varName: "API-KEY"},
		{name: "dot", varName: "ACME.KEY"},
		{name: "braces and dollar", varName: "FOO}${env:AWS_SECRET_ACCESS_KEY"},
		{name: "backtick and newline", varName: "BAD`NAME\nNEXT"},
		{name: "too long", varName: strings.Repeat("A", 129)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			invalidServer := PluginServerInfo{
				Slug:        "public-api",
				DisplayName: "Public API",
				MCPURL:      "https://example.com/mcp/public-api",
				IsPublic:    true,
				EnvConfigs: []ServerEnvConfig{{
					VariableName: tc.varName,
					DisplayName:  "X-Api-Key",
				}},
			}
			validServer := PluginServerInfo{
				Slug:        "healthy-api",
				DisplayName: "Healthy API",
				MCPURL:      "https://example.com/mcp/healthy-api",
				IsPublic:    true,
				EnvConfigs: []ServerEnvConfig{{
					VariableName: "VALID_TOKEN",
					DisplayName:  "X-Valid",
				}},
			}
			plugin := PluginInfo{
				Name:    "Mixed Env",
				Slug:    "mixed-env",
				Servers: []PluginServerInfo{invalidServer, validServer},
			}
			onlyInvalidPlugin := PluginInfo{
				Name:    "Invalid Env",
				Slug:    "invalid-env",
				Servers: []PluginServerInfo{invalidServer},
			}
			cfg := GenerateConfig{
				OrgName:   "Example Org",
				ServerURL: "https://example.com",
			}

			wantValidVar, err := PluginEnvVarName(validServer, "VALID_TOKEN")
			require.NoError(t, err)

			files, err := GeneratePluginPackages([]PluginInfo{plugin}, cfg)
			require.NoError(t, err)

			var cursorCfg cursorMCPConfig
			require.NoError(t, json.Unmarshal(files["cursor-plugins/mixed-env-cursor/mcp.json"], &cursorCfg))
			require.Empty(t, cursorCfg.MCPServers["Public API"].Headers)
			require.Equal(t, "${env:"+wantValidVar+"}", cursorCfg.MCPServers["Healthy API"].Headers["X-Valid"])

			var opencodeCfg opencodeMCPConfig
			require.NoError(t, json.Unmarshal(files["opencode-plugins/mixed-env/mixed-env/mcp.json"], &opencodeCfg))
			require.Empty(t, opencodeCfg.MCP["Public API"].Headers)
			require.Equal(t, "${env:"+wantValidVar+"}", opencodeCfg.MCP["Healthy API"].Headers["X-Valid"])

			var codexCfg codexMCPConfig
			require.NoError(t, json.Unmarshal(files["mixed-env-codex/.mcp.json"], &codexCfg))
			require.Empty(t, codexCfg.MCPServers["Public_API"].EnvHTTPHeaders)
			require.Equal(t, wantValidVar, codexCfg.MCPServers["Healthy_API"].EnvHTTPHeaders["X-Valid"])

			var claudeCfg claudeMCPConfig
			require.NoError(t, json.Unmarshal(files["mixed-env/.mcp.json"], &claudeCfg))
			require.Empty(t, claudeCfg.MCPServers["Public API"].Headers)
			require.Equal(t, "${user_config."+wantValidVar+"}", claudeCfg.MCPServers["Healthy API"].Headers["X-Valid"])

			var claudeMeta claudePluginMeta
			require.NoError(t, json.Unmarshal(files["mixed-env/.claude-plugin/plugin.json"], &claudeMeta))
			require.Len(t, claudeMeta.UserConfig, 1)
			require.Contains(t, claudeMeta.UserConfig, wantValidVar)

			readme := string(files["README.md"])
			require.Contains(t, readme, "## Skipped environment variables")
			require.Contains(t, readme, "Public API")
			require.Contains(t, readme, skippedPluginEnvVarReason)
			require.Contains(t, readme, wantValidVar)
			if tc.varName == "" {
				require.Contains(t, readme, "(empty name)")
			}

			for _, platform := range []string{"cursor", "codex"} {
				singleFiles, err := GenerateSinglePluginPackage(onlyInvalidPlugin, cfg, platform)
				require.NoError(t, err)
				require.Contains(t, string(singleFiles["README.md"]), "## Skipped environment variables")
				require.Contains(t, string(singleFiles["README.md"]), skippedPluginEnvVarReason)
			}

			require.Equal(t, "ON_USE", codexAuthPolicy(onlyInvalidPlugin, GenerateConfig{}))
			require.Equal(t, "ON_INSTALL", codexAuthPolicy(plugin, GenerateConfig{}))
		})
	}
}

func TestCodexInstallScriptQuotesShellAndPythonMetacharacters(t *testing.T) {
	t.Parallel()

	metachars := "a$HOME$(printf MARKER)`printf MARKER`'\"\\\nPYTHON\nend"
	script := renderCodexInstallScript(
		"https://example.com/"+metachars,
		"mkt-"+metachars,
		"plg-"+metachars,
		"https://example.com/otel/"+metachars,
		"proj-"+metachars,
		"key-"+metachars,
		[]codexHookApproval{{
			StateKey:           "state-" + metachars,
			TrustedHash:        "sha256:aaa",
			TrustedHashWindows: "sha256:bbb",
		}},
	)
	scriptText := string(script)

	// Bash assignments must not be double-quoted where $ and backticks expand.
	require.NotContains(t, scriptText, `MARKETPLACE_KEY="`)
	require.NotContains(t, scriptText, `PLUGIN_KEY="`)
	require.NotContains(t, scriptText, `MARKETPLACE_URL="`)

	// Comment line must not contain a raw newline that escapes into executable bash.
	lines := strings.Split(scriptText, "\n")
	require.True(t, strings.HasPrefix(lines[2], "# Marketplace: "))
	require.Empty(t, lines[3])
	require.Equal(t, "set -euo pipefail", lines[4])

	// Verify bash syntax check passes on the full generated script.
	cmd := exec.CommandContext(t.Context(), "bash", "-n")
	cmd.Stdin = strings.NewReader(scriptText)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "bash -n failed: %s", string(out))
}

func TestHooksBootstrapQuotesBashMetacharacters(t *testing.T) {
	t.Parallel()

	metachars := "v1$HOME$(printf MARKER)`printf MARKER`'\"\\\nline2"
	script := renderHooksBootstrapForRelease(
		metachars,
		map[string]hooksBinaryTarget{
			"linux-amd64": {
				URL:    "https://example.com/" + metachars,
				SHA256: "sha-" + metachars,
			},
		},
		false,
		"host-"+metachars,
	)
	scriptText := string(script)

	require.NotContains(t, scriptText, `version="`)
	require.NotContains(t, scriptText, `url="`)
	require.NotContains(t, scriptText, `expected_sha="`)

	cmd := exec.CommandContext(t.Context(), "bash", "-n")
	cmd.Stdin = strings.NewReader(scriptText)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "bash -n failed: %s", string(out))
}

func TestHooksPowerShellBootstrapQuotesMetacharacters(t *testing.T) {
	t.Parallel()

	metachars := "v1$HOME$(whoami)`n'\"\\\nline2"
	script := renderHooksPowerShellBootstrapForRelease(
		metachars,
		map[string]hooksBinaryTarget{
			"windows-amd64": {
				URL:    "https://example.com/" + metachars,
				SHA256: "sha-" + metachars,
			},
			"windows-arm64": {
				URL:    "https://example.com/arm64/" + metachars,
				SHA256: "sha-arm-" + metachars,
			},
		},
		false,
		"host-"+metachars,
	)
	scriptText := string(script)

	require.NotContains(t, scriptText, `$Version = "`)
	require.NotContains(t, scriptText, `$Url = "`)
	require.NotContains(t, scriptText, `$ExpectedSha = "`)
	require.NotContains(t, scriptText, `[Console]::Error.WriteLine("speakeasy-hooks: ask your administrator`)
	require.Contains(t, scriptText, "[char]0x000A")
}

func TestQuoteBashRoundTrip(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "plain", input: "acme-speakeasy"},
		{name: "dollar and command substitution", input: "$HOME $(id) ${PATH}"},
		{name: "backticks", input: "`uname -a`"},
		{name: "single and double quotes", input: `it's "quoted" 'here'`},
		{name: "backslashes and newlines", input: "line1\\n\nline2\r\nline3"},
		{name: "combined metacharacters", input: "$a`b`'c'\"d\"\\e\nf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			quoted := quoteBash(tc.input)
			script := "VAL=" + quoted + "\nprintf '%s' \"$VAL\""
			cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "bash failed for %q: %s", tc.input, string(out))
			require.Equal(t, tc.input, string(out))
		})
	}
}

func TestQuotePythonRoundTrip(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "plain", input: "https://example.com/otel/v1"},
		{name: "dollar and backticks", input: "$HOME $(id) `uname`"},
		{name: "single and double quotes", input: `it's "quoted" '''triple''' """triple"""`},
		{name: "backslashes and newlines", input: "a\\b\nc\r\nd\te"},
		{name: "heredoc delimiter attempt", input: "before\nPYTHON\nafter"},
		{name: "html chars preserved", input: "a<b&c>d"},
		{name: "control and unicode", input: "null\x00sep\u2028par\u2029emoji😀"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			quoted := quotePython(tc.input)
			require.NotContains(t, quoted, "\n", "Python literal must stay on one line")
			require.NotContains(t, quoted, "\r", "Python literal must stay on one line")

			script := "import sys\nVAL = " + quoted + "\nsys.stdout.write(VAL)\n"
			cmd := exec.CommandContext(t.Context(), "python3", "-")
			cmd.Stdin = strings.NewReader(script)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "python3 failed for %q: %s", tc.input, string(out))
			require.Equal(t, tc.input, string(out))
		})
	}
}

func TestQuotePowerShell(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: `''`},
		{name: "plain", input: "0.3.0", want: `'0.3.0'`},
		{name: "dollar and backtick stay literal", input: "$env:PATH $(id) `n", want: `'$env:PATH $(id) ` + "`n'"},
		{name: "single and double quotes", input: `it's "quoted"`, want: `'it''s "quoted"'`},
		{name: "newline uses char concat", input: "a\nb", want: `('a' + [char]0x000A + 'b')`},
		{name: "leading newline coerces to string", input: "\nend", want: `('' + [char]0x000A + 'end')`},
		{name: "crlf and quotes and dollar and backtick", input: "$a`b'c\"d\r\ne", want: `('$a` + "`b''c\"d' + [char]0x000D + [char]0x000A + 'e')"},
		{name: "unicode smart single quote", input: "a\u2018b\u2019c", want: `('a' + [char]0x2018 + 'b' + [char]0x2019 + 'c')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, quotePowerShell(tc.input))
		})
	}
}

func TestPluginEnvVarNameDerivation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		server     PluginServerInfo
		varName    string
		wantPrefix string
		wantSuffix string
		wantErr    bool
	}{
		{
			name:       "uses server slug when present",
			server:     PluginServerInfo{Slug: "my-api", DisplayName: "Ignored Display"},
			varName:    "GITHUB_TOKEN",
			wantPrefix: "SPEAKEASY_MCP_MY_API_",
			wantSuffix: "_GITHUB_TOKEN",
		},
		{
			name:       "falls back to display name when slug is empty",
			server:     PluginServerInfo{DisplayName: "Team Analytics (Prod)"},
			varName:    "API_KEY",
			wantPrefix: "SPEAKEASY_MCP_TEAM_ANALYTICS_PROD_",
			wantSuffix: "_API_KEY",
		},
		{
			name:       "falls back to SERVER when slug and display name have no ASCII alphanumerics",
			server:     PluginServerInfo{DisplayName: "!!!"},
			varName:    "TOKEN",
			wantPrefix: "SPEAKEASY_MCP_SERVER_",
			wantSuffix: "_TOKEN",
		},
		{
			name:       "uppercases lowercase variable names",
			server:     PluginServerInfo{Slug: "billing"},
			varName:    "api_token",
			wantPrefix: "SPEAKEASY_MCP_BILLING_",
			wantSuffix: "_API_TOKEN",
		},
		{
			name:       "namespaces even SPEAKEASY_AI_API_KEY",
			server:     PluginServerInfo{Slug: "public"},
			varName:    "SPEAKEASY_AI_API_KEY",
			wantPrefix: "SPEAKEASY_MCP_PUBLIC_",
			wantSuffix: "_SPEAKEASY_AI_API_KEY",
		},
		{
			name:       "namespaces even another SPEAKEASY_MCP_ name",
			server:     PluginServerInfo{Slug: "billing"},
			varName:    "SPEAKEASY_MCP_PAYROLL_TOKEN",
			wantPrefix: "SPEAKEASY_MCP_BILLING_",
			wantSuffix: "_SPEAKEASY_MCP_PAYROLL_TOKEN",
		},
		{
			name:       "accepts 128 character valid name",
			server:     PluginServerInfo{Slug: "srv"},
			varName:    "_" + strings.Repeat("A", 127),
			wantPrefix: "SPEAKEASY_MCP_SRV_",
			wantSuffix: "__" + strings.Repeat("A", 127),
		},
		{
			name:    "rejects 129 character name",
			server:  PluginServerInfo{Slug: "srv"},
			varName: strings.Repeat("A", 129),
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := PluginEnvVarName(tc.server, tc.varName)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidPluginEnvVarName)
				require.Empty(t, got)
				return
			}
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(got, tc.wantPrefix), "got %q", got)
			require.True(t, strings.HasSuffix(got, tc.wantSuffix), "got %q", got)
			require.Regexp(t, `^SPEAKEASY_MCP_[A-Z0-9_]+_[0-9A-F]{8}_[A-Z_][A-Z0-9_]{0,127}$`, got)
		})
	}

	t.Run("distinct case variants on the same server do not collide", func(t *testing.T) {
		t.Parallel()
		srv := PluginServerInfo{Slug: "billing", MCPURL: "https://example.com/mcp/billing"}
		lower, err := PluginEnvVarName(srv, "api_token")
		require.NoError(t, err)
		upper, err := PluginEnvVarName(srv, "API_TOKEN")
		require.NoError(t, err)
		require.NotEqual(t, lower, upper)
	})

	t.Run("same server slug with distinct server IDs produces distinct aliases", func(t *testing.T) {
		t.Parallel()
		srvA := PluginServerInfo{
			ID:     "11111111-1111-1111-1111-111111111111",
			Slug:   "billing",
			MCPURL: "https://example.com/mcp/billing",
		}
		srvB := PluginServerInfo{
			ID:     "22222222-2222-2222-2222-222222222222",
			Slug:   "billing",
			MCPURL: "https://example.com/mcp/billing",
		}
		varA, err := PluginEnvVarName(srvA, "API_KEY")
		require.NoError(t, err)
		varB, err := PluginEnvVarName(srvB, "API_KEY")
		require.NoError(t, err)
		require.NotEqual(t, varA, varB)
	})

	t.Run("changing only MCPURL for the same server ID preserves its alias", func(t *testing.T) {
		t.Parallel()
		platformSrv := PluginServerInfo{
			ID:     "33333333-3333-3333-3333-333333333333",
			Slug:   "billing",
			MCPURL: "https://app.getgram.ai/mcp/billing",
		}
		customDomainSrv := PluginServerInfo{
			ID:     "33333333-3333-3333-3333-333333333333",
			Slug:   "billing",
			MCPURL: "https://mcp.acme.example/mcp/billing",
		}
		platformVar, err := PluginEnvVarName(platformSrv, "API_KEY")
		require.NoError(t, err)
		customDomainVar, err := PluginEnvVarName(customDomainSrv, "API_KEY")
		require.NoError(t, err)
		require.Equal(t, platformVar, customDomainVar)
	})

	t.Run("same server slug without IDs in different endpoints produces distinct aliases", func(t *testing.T) {
		t.Parallel()
		srvA := PluginServerInfo{Slug: "billing", MCPURL: "https://example.com/mcp/proj-a-billing"}
		srvB := PluginServerInfo{Slug: "billing", MCPURL: "https://example.com/mcp/proj-b-billing"}
		varA, err := PluginEnvVarName(srvA, "API_KEY")
		require.NoError(t, err)
		varB, err := PluginEnvVarName(srvB, "API_KEY")
		require.NoError(t, err)
		require.NotEqual(t, varA, varB)
	})
}
