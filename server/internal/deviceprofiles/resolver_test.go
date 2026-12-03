package deviceprofiles_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
)

func mustConfig(t *testing.T, typ deviceprofiles.ConfigurationType, body string) deviceprofiles.Configuration {
	t.Helper()

	config, err := deviceprofiles.ParseConfiguration(typ, deviceprofiles.LayerUser, []byte(body))
	require.NoError(t, err)
	return config
}

func newRule(position int32, principal string, name string, layer deviceprofiles.Layer, configs ...deviceprofiles.Configuration) deviceprofiles.Rule {
	return deviceprofiles.Rule{
		ID:           uuid.New(),
		Position:     position,
		PrincipalURN: principal,
		Profile: deviceprofiles.Profile{
			ID:             uuid.New(),
			Name:           name,
			Layer:          layer,
			Harnesses:      []deviceprofiles.Harness{deviceprofiles.HarnessClaudeCode},
			Configurations: configs,
		},
	}
}

func sourceFor(rule deviceprofiles.Rule) deviceprofiles.Source {
	return deviceprofiles.Source{
		RuleID:       rule.ID,
		Position:     rule.Position,
		PrincipalURN: rule.PrincipalURN,
		ProfileID:    rule.Profile.ID,
		ProfileName:  rule.Profile.Name,
	}
}

func TestResolveMergesShallowlyAndCombinesEnv(t *testing.T) {
	t.Parallel()

	team := newRule(0, "role:platform", "Platform", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"DISABLE_TELEMETRY":"1"},"permissions":{"deny":["WebFetch"]}}`),
	)
	base := newRule(1, "*", "Default", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, `{"provider":"bedrock","region":"us-east-1","aws_profile":"dev"}`),
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"DISABLE_TELEMETRY":"0","MCP_TIMEOUT":"30000"},"permissions":{"allow":["Bash(ls:*)"]}}`),
	)

	// Given out of order: position decides precedence, not slice order.
	got, err := deviceprofiles.Resolve([]deviceprofiles.Rule{base, team})
	require.NoError(t, err)
	require.Len(t, got, 1)

	resolution := got[0]
	require.Equal(t, deviceprofiles.HarnessClaudeCode, resolution.Harness)
	require.Equal(t, deviceprofiles.LayerUser, resolution.Layer)
	require.Equal(t, deviceprofiles.Settings{
		"env": map[string]any{
			"DISABLE_TELEMETRY":       "1",
			"MCP_TIMEOUT":             "30000",
			"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_REGION":              "us-east-1",
			"AWS_PROFILE":             "dev",
		},
		"permissions":    map[string]any{"deny": []any{"WebFetch"}},
		"awsAuthRefresh": "aws sso login --profile dev",
	}, resolution.Settings)

	require.Equal(t, map[string]deviceprofiles.Source{
		"/env/DISABLE_TELEMETRY":       sourceFor(team),
		"/permissions":                 sourceFor(team),
		"/env/MCP_TIMEOUT":             sourceFor(base),
		"/env/CLAUDE_CODE_USE_BEDROCK": sourceFor(base),
		"/env/AWS_REGION":              sourceFor(base),
		"/env/AWS_PROFILE":             sourceFor(base),
		"/awsAuthRefresh":              sourceFor(base),
	}, resolution.Provenance)
	require.Empty(t, resolution.Overridden)
}

func TestResolveSeparatesLayers(t *testing.T) {
	t.Parallel()

	managed := newRule(0, "*", "Locked down", deviceprofiles.LayerManaged,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"permissions":{"disableBypassPermissionsMode":"disable"}}`),
	)
	user := newRule(1, "*", "Defaults", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"permissions":{"defaultMode":"plan"}}`),
	)

	got, err := deviceprofiles.Resolve([]deviceprofiles.Rule{managed, user})
	require.NoError(t, err)
	require.Len(t, got, 2)

	require.Equal(t, deviceprofiles.LayerManaged, got[0].Layer)
	require.Equal(t, deviceprofiles.Settings{"permissions": map[string]any{"disableBypassPermissionsMode": "disable"}}, got[0].Settings)
	require.Equal(t, deviceprofiles.LayerUser, got[1].Layer)
	require.Equal(t, deviceprofiles.Settings{"permissions": map[string]any{"defaultMode": "plan"}}, got[1].Settings)
}

func TestResolveReportsOverriddenRules(t *testing.T) {
	t.Parallel()

	top := newRule(0, "email:dev@example.com", "Person", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"1"},"permissions":{"deny":["WebFetch"]}}`),
	)
	shadowed := newRule(1, "role:platform", "Team", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"2"},"permissions":{"allow":["Read"]}}`),
	)
	empty := newRule(2, "*", "Default", deviceprofiles.LayerUser)

	got, err := deviceprofiles.Resolve([]deviceprofiles.Rule{top, shadowed, empty})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, []deviceprofiles.Source{sourceFor(shadowed)}, got[0].Overridden)
}

func TestResolveEmptyProfileYieldsEmptySettings(t *testing.T) {
	t.Parallel()

	got, err := deviceprofiles.Resolve([]deviceprofiles.Rule{newRule(0, "*", "Default", deviceprofiles.LayerUser)})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Empty(t, got[0].Settings)
	require.Empty(t, got[0].Provenance)
	require.Empty(t, got[0].Overridden)
}

func TestResolveNoRules(t *testing.T) {
	t.Parallel()

	got, err := deviceprofiles.Resolve(nil)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestPointersEscapeReferenceTokens(t *testing.T) {
	t.Parallel()

	require.Equal(t, "/a~1b~0c", deviceprofiles.KeyPointer("a/b~c"))
	require.Equal(t, "/env/AWS_REGION", deviceprofiles.EnvPointer("AWS_REGION"))
}
