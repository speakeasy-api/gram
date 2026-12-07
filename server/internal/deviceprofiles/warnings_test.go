package deviceprofiles_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
)

func TestCheckRulesFlagsRuleOverriddenByEveryoneAbove(t *testing.T) {
	t.Parallel()

	everyone := newRule(0, "*", "Default", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"1","B":"1"},"permissions":{"deny":["WebFetch"]}}`),
	)
	team := newRule(1, "role:platform", "Team", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"2"},"permissions":{"allow":["Read"]}}`),
	)

	warnings, err := deviceprofiles.CheckRules([]deviceprofiles.Rule{everyone, team})
	require.NoError(t, err)
	require.Equal(t, []deviceprofiles.Warning{{
		Kind:    deviceprofiles.WarningRuleContributesNothing,
		Rule:    sourceFor(team),
		Message: "Rule 2 (Team) contributes nothing: higher rules override every value it sets for everyone it matches.",
	}}, warnings)
}

func TestCheckRulesFlagsRuleOverriddenBySameAudience(t *testing.T) {
	t.Parallel()

	first := newRule(0, "role:platform", "Bedrock", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, `{"provider":"gateway","base_url":"https://a.example.com"}`),
	)
	second := newRule(1, "role:platform", "Gateway", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, `{"provider":"gateway","base_url":"https://b.example.com"}`),
	)

	warnings, err := deviceprofiles.CheckRules([]deviceprofiles.Rule{first, second})
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	require.Equal(t, sourceFor(second), warnings[0].Rule)
}

func TestCheckRulesQuiet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		rules func(t *testing.T) []deviceprofiles.Rule
	}{
		{
			name: "rule adds a value the higher rule lacks",
			rules: func(t *testing.T) []deviceprofiles.Rule {
				t.Helper()

				return []deviceprofiles.Rule{
					newRule(0, "*", "Default", deviceprofiles.LayerUser, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"1"}}`)),
					newRule(1, "role:platform", "Team", deviceprofiles.LayerUser, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"2","B":"2"}}`)),
				}
			},
		},
		{
			name: "higher rule's audience is not known to include the lower one",
			rules: func(t *testing.T) []deviceprofiles.Rule {
				t.Helper()

				return []deviceprofiles.Rule{
					newRule(0, "role:platform", "Team", deviceprofiles.LayerUser, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"1"}}`)),
					newRule(1, "*", "Default", deviceprofiles.LayerUser, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"2"}}`)),
				}
			},
		},
		{
			name: "higher rule writes another layer",
			rules: func(t *testing.T) []deviceprofiles.Rule {
				t.Helper()

				return []deviceprofiles.Rule{
					newRule(0, "*", "Managed", deviceprofiles.LayerManaged, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"1"}}`)),
					newRule(1, "*", "User", deviceprofiles.LayerUser, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"2"}}`)),
				}
			},
		},
		{
			name: "empty catch-all rule",
			rules: func(t *testing.T) []deviceprofiles.Rule {
				t.Helper()

				return []deviceprofiles.Rule{
					newRule(0, "*", "Bedrock", deviceprofiles.LayerUser, mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"A":"1"}}`)),
					newRule(1, "*", "Default", deviceprofiles.LayerUser),
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			warnings, err := deviceprofiles.CheckRules(tc.rules(t))
			require.NoError(t, err)
			require.Empty(t, warnings)
		})
	}
}

func TestCheckRulesFlagsInferenceEndpointOutrankedAbove(t *testing.T) {
	t.Parallel()

	gateway := newRule(0, "*", "Gateway", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, `{"provider":"gateway","base_url":"https://llm.example.com"}`),
	)
	bedrock := newRule(1, "role:platform", "Bedrock", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, `{"provider":"bedrock","region":"us-east-1"}`),
	)
	bedrockWithEnv := newRule(2, "role:sales", "Bedrock and timeout", deviceprofiles.LayerUser,
		mustConfig(t, deviceprofiles.ConfigurationTypeInferenceEndpoint, `{"provider":"bedrock","region":"us-east-1"}`),
		mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{"MCP_TIMEOUT":"30000"}}`),
	)

	warnings, err := deviceprofiles.CheckRules([]deviceprofiles.Rule{gateway, bedrock, bedrockWithEnv})
	require.NoError(t, err)
	require.Len(t, warnings, 1)
	require.Equal(t, sourceFor(bedrock), warnings[0].Rule)
}

func TestCheckRulesStaysFastOnLargeLists(t *testing.T) {
	t.Parallel()

	// 50 same-audience rules, each setting 1,000 variables no other rule sets.
	rules := make([]deviceprofiles.Rule, 0, 50)
	for i := range 50 {
		env := make([]string, 0, 1000)
		for j := range 1000 {
			env = append(env, fmt.Sprintf(`"V_%d_%d":"1"`, i, j))
		}
		rules = append(rules, newRule(int32(i), "role:platform", fmt.Sprintf("Rule %d", i), deviceprofiles.LayerUser,
			mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, `{"env":{`+strings.Join(env, ",")+`}}`),
		))
	}

	start := time.Now()
	warnings, err := deviceprofiles.CheckRules(rules)
	require.NoError(t, err)
	require.Empty(t, warnings)
	require.Less(t, time.Since(start), 5*time.Second)
}
