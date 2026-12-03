package deviceprofiles_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
)

func TestInferenceEndpointRender(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		want deviceprofiles.Settings
	}{
		{
			name: "bedrock with profile, models and custom URL",
			body: `{"provider":"bedrock","region":"us-east-1","aws_profile":"speakeasy-bedrock","models":{"main":"us.anthropic.claude-sonnet-4-5-20250929-v1:0","fast":"us.anthropic.claude-haiku-4-5-20251001-v1:0"},"base_url":"https://bedrock.example.com"}`,
			want: deviceprofiles.Settings{
				"env": map[string]any{
					"CLAUDE_CODE_USE_BEDROCK":    "1",
					"AWS_REGION":                 "us-east-1",
					"AWS_PROFILE":                "speakeasy-bedrock",
					"ANTHROPIC_MODEL":            "us.anthropic.claude-sonnet-4-5-20250929-v1:0",
					"ANTHROPIC_SMALL_FAST_MODEL": "us.anthropic.claude-haiku-4-5-20251001-v1:0",
					"ANTHROPIC_BEDROCK_BASE_URL": "https://bedrock.example.com",
				},
				"awsAuthRefresh": "aws sso login --profile speakeasy-bedrock",
			},
		},
		{
			name: "bedrock without profile has no refresh command",
			body: `{"provider":"bedrock","region":"eu-west-1"}`,
			want: deviceprofiles.Settings{
				"env": map[string]any{
					"CLAUDE_CODE_USE_BEDROCK": "1",
					"AWS_REGION":              "eu-west-1",
				},
			},
		},
		{
			name: "vertex",
			body: `{"provider":"vertex","region":"us-east5","vertex_project_id":"acme-ai-prod","models":{"main":"claude-sonnet-4-5@20250929"}}`,
			want: deviceprofiles.Settings{
				"env": map[string]any{
					"CLAUDE_CODE_USE_VERTEX":      "1",
					"CLOUD_ML_REGION":             "us-east5",
					"ANTHROPIC_VERTEX_PROJECT_ID": "acme-ai-prod",
					"ANTHROPIC_MODEL":             "claude-sonnet-4-5@20250929",
				},
				"gcpAuthRefresh": "gcloud auth application-default login",
			},
		},
		{
			name: "gateway",
			body: `{"provider":"gateway","base_url":"https://llm.example.com/anthropic","models":{"main":"claude-opus-4-1[1m]"}}`,
			want: deviceprofiles.Settings{
				"env": map[string]any{
					"ANTHROPIC_BASE_URL": "https://llm.example.com/anthropic",
					"ANTHROPIC_MODEL":    "claude-opus-4-1[1m]",
				},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeInferenceEndpoint, deviceprofiles.LayerUser, []byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, config.Type())

			got, err := config.Render(deviceprofiles.HarnessClaudeCode)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestInferenceEndpointRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		body  string
		field string
	}{
		{name: "not an object", body: `[]`, field: "inference_endpoint"},
		{name: "unknown field", body: `{"provider":"bedrock","region":"us-east-1","api_key":"x"}`, field: "api_key"},
		{name: "field name in another case", body: `{"Provider":"bedrock","region":"us-east-1"}`, field: "Provider"},
		{name: "repeated field", body: `{"provider":"gateway","base_url":"https://a.example.com","base_url":"https://b.example.com"}`, field: "base_url"},
		{name: "repeated models objects", body: `{"provider":"gateway","base_url":"https://a.example.com","models":{"main":"a"},"models":{"fast":"b"}}`, field: "models"},
		{name: "model name in another case", body: `{"provider":"gateway","base_url":"https://a.example.com","models":{"Main":"a"}}`, field: "models.Main"},
		{name: "repeated model", body: `{"provider":"gateway","base_url":"https://a.example.com","models":{"main":"a","main":"b"}}`, field: "models.main"},
		{name: "models not an object", body: `{"provider":"gateway","base_url":"https://a.example.com","models":[]}`, field: "models"},
		{name: "trailing data", body: `{"provider":"gateway","base_url":"https://a.example.com"} {}`, field: "inference_endpoint"},
		{name: "trailing bracket", body: `{"provider":"gateway","base_url":"https://a.example.com"}]`, field: "inference_endpoint"},
		{name: "trailing brace", body: `{"provider":"gateway","base_url":"https://a.example.com"}}`, field: "inference_endpoint"},
		{name: "missing provider", body: `{}`, field: "provider"},
		{name: "unknown provider", body: `{"provider":"foundry"}`, field: "provider"},
		{name: "bedrock without region", body: `{"provider":"bedrock"}`, field: "region"},
		{name: "bedrock bad region", body: `{"provider":"bedrock","region":"US East"}`, field: "region"},
		{name: "bedrock profile with shell syntax", body: `{"provider":"bedrock","region":"us-east-1","aws_profile":"x; rm -rf ~"}`, field: "aws_profile"},
		{name: "bedrock profile read as an option", body: `{"provider":"bedrock","region":"us-east-1","aws_profile":"-example-profile"}`, field: "aws_profile"},
		{name: "bedrock region too long", body: `{"provider":"bedrock","region":"us-` + strings.Repeat("a", 2048) + `-1"}`, field: "region"},
		{name: "bedrock profile too long", body: `{"provider":"bedrock","region":"us-east-1","aws_profile":"` + strings.Repeat("a", 65) + `"}`, field: "aws_profile"},
		{name: "bedrock with vertex project", body: `{"provider":"bedrock","region":"us-east-1","vertex_project_id":"acme-ai-prod"}`, field: "vertex_project_id"},
		{name: "vertex without project", body: `{"provider":"vertex","region":"us-east5"}`, field: "vertex_project_id"},
		{name: "vertex without region", body: `{"provider":"vertex","vertex_project_id":"acme-ai-prod"}`, field: "region"},
		{name: "vertex with aws profile", body: `{"provider":"vertex","region":"us-east5","vertex_project_id":"acme-ai-prod","aws_profile":"p"}`, field: "aws_profile"},
		{name: "gateway without URL", body: `{"provider":"gateway"}`, field: "base_url"},
		{name: "gateway with region", body: `{"provider":"gateway","base_url":"https://a.example.com","region":"us-east-1"}`, field: "region"},
		{name: "URL port out of range", body: `{"provider":"gateway","base_url":"https://example.com:65536"}`, field: "base_url"},
		{name: "URL without a hostname", body: `{"provider":"gateway","base_url":"https://:443"}`, field: "base_url"},
		{name: "http URL", body: `{"provider":"gateway","base_url":"http://a.example.com"}`, field: "base_url"},
		{name: "URL with credentials", body: `{"provider":"gateway","base_url":"https://user:pw@a.example.com"}`, field: "base_url"},
		{name: "URL with query", body: `{"provider":"gateway","base_url":"https://a.example.com/?key=x"}`, field: "base_url"},
		{name: "URL with empty query", body: `{"provider":"gateway","base_url":"https://a.example.com/?"}`, field: "base_url"},
		{name: "URL with empty fragment", body: `{"provider":"gateway","base_url":"https://a.example.com/#"}`, field: "base_url"},
		{name: "model with whitespace", body: `{"provider":"gateway","base_url":"https://a.example.com","models":{"main":"claude sonnet"}}`, field: "models.main"},
		{name: "fast model with shell syntax", body: `{"provider":"gateway","base_url":"https://a.example.com","models":{"fast":"$(id)"}}`, field: "models.fast"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := deviceprofiles.ParseConfiguration(deviceprofiles.ConfigurationTypeInferenceEndpoint, deviceprofiles.LayerUser, []byte(tc.body))
			requireValidationError(t, err, tc.field, "")
		})
	}
}

// TestInferenceEndpointRendersOnlyReservedEnv keeps the renderer, ReservedEnv
// and the managed allow-list in step: every variable the renderer can write
// must be one the hard coded config validator refuses and one the device
// helper accepts in managed settings.
func TestInferenceEndpointRendersOnlyReservedEnv(t *testing.T) {
	t.Parallel()

	bodies := []string{
		`{"provider":"bedrock","region":"us-east-1","aws_profile":"p","models":{"main":"m","fast":"f"},"base_url":"https://b.example.com"}`,
		`{"provider":"vertex","region":"global","vertex_project_id":"acme-ai-prod","models":{"main":"m","fast":"f"},"base_url":"https://v.example.com"}`,
		`{"provider":"gateway","base_url":"https://g.example.com","models":{"main":"m","fast":"f"}}`,
	}
	for _, body := range bodies {
		config, err := deviceprofiles.ParseInferenceEndpoint([]byte(body))
		require.NoError(t, err)

		settings, err := config.Render(deviceprofiles.HarnessClaudeCode)
		require.NoError(t, err)

		env, ok := settings["env"].(map[string]any)
		require.True(t, ok)
		for name := range env {
			require.True(t, slices.Contains(deviceprofiles.ReservedEnv, name), "%s is rendered but not reserved", name)
			require.True(t, slices.Contains(deviceprofiles.ManagedEnvAllowList, name), "%s is rendered but the device helper refuses it in managed settings", name)
		}
	}
}

func TestAWSAuthRefreshCommand(t *testing.T) {
	t.Parallel()

	require.Equal(t, "aws sso login --profile dev.bedrock_1", deviceprofiles.AWSAuthRefreshCommand("dev.bedrock_1"))
}
