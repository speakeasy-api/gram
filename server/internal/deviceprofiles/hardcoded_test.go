package deviceprofiles_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
)

func TestHardCodedConfigRender(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want deviceprofiles.Settings
	}{
		{
			name: "env and permissions",
			body: `{"env":{"DISABLE_TELEMETRY":"1","ENABLE_CLAUDEAI_MCP_SERVERS":"false"},"permissions":{"deny":["WebFetch","Read(./.env)"],"disableBypassPermissionsMode":"disable"}}`,
			want: deviceprofiles.Settings{
				"env": map[string]any{
					"DISABLE_TELEMETRY":           "1",
					"ENABLE_CLAUDEAI_MCP_SERVERS": "false",
				},
				"permissions": map[string]any{
					"deny":                         []any{"WebFetch", "Read(./.env)"},
					"disableBypassPermissionsMode": "disable",
				},
			},
		},
		{
			name: "permissions only",
			body: `{"permissions":{"defaultMode":"plan"}}`,
			want: deviceprofiles.Settings{
				"permissions": map[string]any{"defaultMode": "plan"},
			},
		},
		{
			name: "empty object writes nothing",
			body: `{}`,
			want: deviceprofiles.Settings{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, deviceprofiles.ConfigurationTypeHardCodedConfig, config.Type())

			got, err := config.Render(deviceprofiles.HarnessClaudeCode)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestHardCodedConfigRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		field   string
		message string
	}{
		{name: "array", body: `[]`, field: "hard_coded_config"},
		{name: "null", body: `null`, field: "hard_coded_config"},
		{name: "unsupported key", body: `{"model":"opus"}`, field: "model", message: "only env and permissions"},
		{name: "apiKeyHelper", body: `{"apiKeyHelper":"/bin/key"}`, field: "apiKeyHelper", message: "runs a command"},
		{name: "awsAuthRefresh", body: `{"awsAuthRefresh":"aws sso login"}`, field: "awsAuthRefresh", message: "Inference endpoint"},
		{name: "awsCredentialExport", body: `{"awsCredentialExport":"x"}`, field: "awsCredentialExport", message: "runs a command"},
		{name: "gcpAuthRefresh", body: `{"gcpAuthRefresh":"gcloud"}`, field: "gcpAuthRefresh", message: "runs a command"},
		{name: "hooks", body: `{"hooks":{}}`, field: "hooks", message: "runs a command"},
		{name: "statusLine", body: `{"statusLine":{"type":"command","command":"x"}}`, field: "statusLine", message: "runs a command"},
		{name: "otelHeadersHelper", body: `{"otelHeadersHelper":"x"}`, field: "otelHeadersHelper", message: "runs a command"},
		{name: "env not an object", body: `{"env":["A"]}`, field: "env"},
		{name: "env null", body: `{"env":null}`, field: "env"},
		{name: "env value not a string", body: `{"env":{"A":1}}`, field: "env"},
		{name: "env value null", body: `{"env":{"MCP_TIMEOUT":null}}`, field: "env.MCP_TIMEOUT", message: "not null"},
		{name: "env bad name", body: `{"env":{"A-B":"1"}}`, field: "env.A-B"},
		{name: "reserved provider switch", body: `{"env":{"CLAUDE_CODE_USE_BEDROCK":"1"}}`, field: "env.CLAUDE_CODE_USE_BEDROCK", message: "Inference endpoint"},
		{name: "reserved region", body: `{"env":{"AWS_REGION":"us-east-1"}}`, field: "env.AWS_REGION", message: "Inference endpoint"},
		{name: "reserved base URL", body: `{"env":{"ANTHROPIC_BASE_URL":"https://x"}}`, field: "env.ANTHROPIC_BASE_URL", message: "Inference endpoint"},
		{name: "reserved model in lowercase", body: `{"env":{"anthropic_model":"x"}}`, field: "env.anthropic_model", message: "Inference endpoint"},
		{name: "API key", body: `{"env":{"ANTHROPIC_API_KEY":"sk"}}`, field: "env.ANTHROPIC_API_KEY", message: "credential"},
		{name: "Claude Code OAuth token", body: `{"env":{"CLAUDE_CODE_OAUTH_TOKEN":""}}`, field: "env.CLAUDE_CODE_OAUTH_TOKEN", message: "credential"},
		{name: "Foundry API key", body: `{"env":{"ANTHROPIC_FOUNDRY_API_KEY":""}}`, field: "env.ANTHROPIC_FOUNDRY_API_KEY", message: "credential"},
		{name: "Bedrock fast-model region", body: `{"env":{"ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION":"us-west-2"}}`, field: "env.ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION", message: "Inference endpoint"},
		{name: "per-model Vertex region", body: `{"env":{"VERTEX_REGION_CLAUDE_3_5_HAIKU":"us-east5"}}`, field: "env.VERTEX_REGION_CLAUDE_3_5_HAIKU", message: "Inference endpoint"},
		{name: "AWS secret", body: `{"env":{"AWS_SECRET_ACCESS_KEY":"s"}}`, field: "env.AWS_SECRET_ACCESS_KEY", message: "credential"},
		{name: "gateway custom headers", body: `{"env":{"ANTHROPIC_CUSTOM_HEADERS":"Authorization: Bearer x"}}`, field: "env.ANTHROPIC_CUSTOM_HEADERS", message: "credential"},
		{name: "AWS credentials file", body: `{"env":{"AWS_SHARED_CREDENTIALS_FILE":"/tmp/creds"}}`, field: "env.AWS_SHARED_CREDENTIALS_FILE", message: "credential"},
		{name: "OTLP headers", body: `{"env":{"OTEL_EXPORTER_OTLP_HEADERS":"Authorization=Bearer x"}}`, field: "env.OTEL_EXPORTER_OTLP_HEADERS", message: "credential"},
		{name: "OTLP trace headers", body: `{"env":{"OTEL_EXPORTER_OTLP_TRACES_HEADERS":"x=y"}}`, field: "env.OTEL_EXPORTER_OTLP_TRACES_HEADERS", message: "credential"},
		{name: "OTLP metric headers", body: `{"env":{"OTEL_EXPORTER_OTLP_METRICS_HEADERS":"x=y"}}`, field: "env.OTEL_EXPORTER_OTLP_METRICS_HEADERS", message: "credential"},
		{name: "OTLP log headers", body: `{"env":{"otel_exporter_otlp_logs_headers":"x=y"}}`, field: "env.otel_exporter_otlp_logs_headers", message: "credential"},
		{name: "NUL in a nested permissions key", body: `{"permissions":{"x":[{"a\u0000":1}]}}`, field: "permissions.x[0]", message: "key"},
		{name: "AWS config file in lowercase", body: `{"env":{"aws_config_file":"/tmp/config"}}`, field: "env.aws_config_file", message: "credential"},
		{name: "subagent model", body: `{"env":{"CLAUDE_CODE_SUBAGENT_MODEL":"x"}}`, field: "env.CLAUDE_CODE_SUBAGENT_MODEL", message: "Inference endpoint"},
		{name: "AWS default region", body: `{"env":{"AWS_DEFAULT_REGION":"us-west-2"}}`, field: "env.AWS_DEFAULT_REGION", message: "Inference endpoint"},
		{name: "Google Cloud project", body: `{"env":{"GOOGLE_CLOUD_PROJECT":"other-project"}}`, field: "env.GOOGLE_CLOUD_PROJECT", message: "Inference endpoint"},
		{name: "NUL in a permissions key", body: `{"permissions":{"allow\u0000":[]}}`, field: "permissions", message: "NUL"},
		{name: "NUL in a permissions rule", body: `{"permissions":{"allow":["Bash(ls)","x\u0000"]}}`, field: "permissions.allow[1]", message: "NUL"},
		{name: "number in exponent form", body: `{"permissions":{"x":1e300}}`, field: "hard_coded_config", message: "exponent"},
		{name: "NODE_OPTIONS", body: `{"env":{"NODE_OPTIONS":"--require x"}}`, field: "env.NODE_OPTIONS", message: "refuses"},
		{name: "lowercase proxy", body: `{"env":{"https_proxy":"http://p"}}`, field: "env.https_proxy", message: "refuses"},
		{name: "loader prefix", body: `{"env":{"DYLD_INSERT_LIBRARIES":"x"}}`, field: "env.DYLD_INSERT_LIBRARIES", message: "refuses"},
		{name: "shell prefix", body: `{"env":{"CLAUDE_CODE_SHELL_PREFIX":"x"}}`, field: "env.CLAUDE_CODE_SHELL_PREFIX", message: "refuses"},
		{name: "python prefix", body: `{"env":{"PYTHONSTARTUP":"x"}}`, field: "env.PYTHONSTARTUP", message: "refuses"},
		{name: "permissions not an object", body: `{"permissions":["deny"]}`, field: "permissions"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(tc.body))
			requireValidationError(t, err, tc.field, tc.message)
		})
	}
}

func TestParseConfigurationRejectsUnknownType(t *testing.T) {
	t.Parallel()

	_, err := deviceprofiles.ParseConfiguration("distribution", deviceprofiles.LayerUser, []byte(`{}`))
	requireValidationError(t, err, "type", "")
}

func TestParseConfigurationRejectsOversizedBody(t *testing.T) {
	t.Parallel()

	body := `{"permissions":{"deny":["` + strings.Repeat("a", 70_000) + `"]}}`
	_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(body))
	requireValidationError(t, err, "hard_coded_config", "")
}

func TestParseConfigurationMeasuresCompactJSON(t *testing.T) {
	t.Parallel()

	// Just under the limit compact; over it with the spaces jsonb adds.
	compact := `{"permissions":{"allow":[` + strings.Repeat(`"Read(*)",`, 5999) + `"Read(*)"]}}`
	spaced := strings.NewReplacer(",", ", ", ":", ": ").Replace(compact)
	require.Greater(t, len(spaced), 64<<10)
	for _, body := range []string{compact, spaced} {
		_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(body))
		require.NoError(t, err)
	}

	_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(`{"env":`))
	requireValidationError(t, err, "hard_coded_config", "valid JSON")
}

func TestParseHarnessAndLayer(t *testing.T) {
	t.Parallel()

	harness, err := deviceprofiles.ParseHarness("claude_code")
	require.NoError(t, err)
	require.Equal(t, deviceprofiles.HarnessClaudeCode, harness)

	_, err = deviceprofiles.ParseHarness("codex")
	requireValidationError(t, err, "harnesses", "")

	layer, err := deviceprofiles.ParseLayer("managed")
	require.NoError(t, err)
	require.Equal(t, deviceprofiles.LayerManaged, layer)

	_, err = deviceprofiles.ParseLayer("system")
	requireValidationError(t, err, "layer", "")
}

func TestRenderRejectsUnsupportedHarness(t *testing.T) {
	t.Parallel()

	_, err := deviceprofiles.HardCodedConfig{Env: nil, Permissions: nil}.Render("codex")
	require.Error(t, err)
}

// requireValidationError asserts err is a ValidationError for field whose
// message contains message (any message when empty).
func requireValidationError(t *testing.T, err error, field string, message string) {
	t.Helper()

	require.ErrorIs(t, err, deviceprofiles.ErrInvalidConfiguration)
	var validationErr *deviceprofiles.ValidationError
	require.ErrorAs(t, err, &validationErr)
	require.Equal(t, field, validationErr.Field)
	require.Contains(t, validationErr.Message, message)
}

func TestHardCodedConfigManagedLayerAccepts(t *testing.T) {
	t.Parallel()

	body := `{"env":{"DISABLE_TELEMETRY":"1","MCP_TIMEOUT":"30000"},"permissions":{"allow":["Read"],"ask":["Bash"],"deny":["WebFetch"],"additionalDirectories":["../docs"],"defaultMode":"plan","disableBypassPermissionsMode":"disable"}}`
	config, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerManaged, []byte(body))
	require.NoError(t, err)

	settings, err := config.Render(deviceprofiles.HarnessClaudeCode)
	require.NoError(t, err)
	require.Len(t, settings["env"], 2)
}

func TestHardCodedConfigManagedLayerRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		field   string
		message string
	}{
		{name: "env not on the allow-list", body: `{"env":{"ENABLE_CLAUDEAI_MCP_SERVERS":"false"}}`, field: "env.ENABLE_CLAUDEAI_MCP_SERVERS", message: "managed settings do not accept"},
		{name: "lowercase allow-listed name", body: `{"env":{"disable_telemetry":"1"}}`, field: "env.disable_telemetry", message: "managed settings do not accept"},
		{name: "reserved variable still points at the endpoint", body: `{"env":{"AWS_REGION":"us-east-1"}}`, field: "env.AWS_REGION", message: "Inference endpoint"},
		{name: "per-model Vertex region", body: `{"env":{"VERTEX_REGION_CLAUDE_3_5_HAIKU":"us-east5"}}`, field: "env.VERTEX_REGION_CLAUDE_3_5_HAIKU", message: "Inference endpoint"},
		{name: "Bedrock fast-model region", body: `{"env":{"ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION":"us-west-2"}}`, field: "env.ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION", message: "Inference endpoint"},
		{name: "bypassPermissions", body: `{"permissions":{"defaultMode":"bypassPermissions"}}`, field: "permissions.defaultMode", message: "bypassPermissions"},
		{name: "disableBypassPermissionsMode other value", body: `{"permissions":{"disableBypassPermissionsMode":"enable"}}`, field: "permissions.disableBypassPermissionsMode", message: "disable"},
		{name: "unknown permissions key", body: `{"permissions":{"defaultMode":"plan","extra":true}}`, field: "permissions.extra", message: "accept only"},
		{name: "rule list not an array", body: `{"permissions":{"deny":"WebFetch"}}`, field: "permissions.deny", message: "array"},
		{name: "empty rule", body: `{"permissions":{"allow":[""]}}`, field: "permissions.allow[0]", message: "non-empty"},
		{name: "rule not a string", body: `{"permissions":{"allow":[1]}}`, field: "permissions.allow[0]", message: "non-empty"},
		{name: "rule with a newline", body: `{"permissions":{"deny":["Bash(\n)"]}}`, field: "permissions.deny[0]", message: "control character"},
		{name: "too many rules", body: `{"permissions":{"deny":[` + strings.Repeat(`"Read",`, 512) + `"Read"]}}`, field: "permissions.deny", message: "512"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerManaged, []byte(tc.body))
			requireValidationError(t, err, tc.field, tc.message)
		})
	}
}

func TestHardCodedConfigUserLayerKeepsWiderSettings(t *testing.T) {
	t.Parallel()

	body := `{"env":{"ENABLE_CLAUDEAI_MCP_SERVERS":"false"},"permissions":{"defaultMode":"bypassPermissions","customKey":true}}`
	_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(body))
	require.NoError(t, err)
}

func TestHardCodedConfigRejectsControlCharacterInEnvValue(t *testing.T) {
	t.Parallel()

	_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(`{"env":{"MCP_TIMEOUT":"1\u0000"}}`))
	requireValidationError(t, err, "env.MCP_TIMEOUT", "control character")
}

func TestHardCodedConfigKeepsEmptyEnvValues(t *testing.T) {
	t.Parallel()

	for _, layer := range []deviceprofiles.Layer{deviceprofiles.LayerUser, deviceprofiles.LayerManaged} {
		config, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, layer, []byte(`{"env":{"MCP_TIMEOUT":""}}`))
		require.NoError(t, err)
		settings, err := config.Render(deviceprofiles.HarnessClaudeCode)
		require.NoError(t, err)
		require.Equal(t, map[string]any{"MCP_TIMEOUT": ""}, settings["env"])
	}
}

func TestHardCodedConfigEmptyEnvRendersNothing(t *testing.T) {
	t.Parallel()

	config, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeHardCodedConfig, deviceprofiles.LayerUser, []byte(`{"env":{}}`))
	require.NoError(t, err)
	settings, err := config.Render(deviceprofiles.HarnessClaudeCode)
	require.NoError(t, err)
	require.Empty(t, settings)
}
