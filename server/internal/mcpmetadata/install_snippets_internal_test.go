package mcpmetadata

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/require"
)

func TestNewInstallSnippetInputs_PlaceholderSkipsNamesInUse(t *testing.T) {
	t.Parallel()

	inputs := newInstallSnippetInputs([]securityInput{
		{SystemName: "MCP-FIRST", DisplayName: "Key'$(id)", Sensitive: true},
		{SystemName: "MCP-SECOND", DisplayName: "MCP_VARIABLE_1", Sensitive: true},
		{SystemName: "MCP-THIRD", DisplayName: "Api Region", Sensitive: true},
	})

	require.Equal(t, []installSnippetInput{
		{Header: "Mcp-First", EnvName: "MCP_VARIABLE_2"},
		{Header: "Mcp-Second", EnvName: "MCP_VARIABLE_1"},
		{Header: "Mcp-Third", EnvName: "API_REGION"},
	}, inputs)
}

func TestTOMLQuote_ParsesToTheSameString(t *testing.T) {
	t.Parallel()

	for _, value := range []string{
		`plain`,
		`quote " and backslash \ and apostrophe '`,
		"tab\tnewline\ncarriage\rformfeed\fbackspace\b",
		"nul\x00 unit\x1f delete\x7f",
		"$(id) `id` ; | &",
		"unicode é名  ",
	} {
		var decoded struct {
			Value string `toml:"value"`
		}
		_, err := toml.Decode("value = "+tomlQuote(value), &decoded)
		require.NoError(t, err, "quoted %q", value)
		require.Equal(t, value, decoded.Value)
	}
}

func TestNewInstallSnippetInputs_PlaceholderFollowsSystemNameOrder(t *testing.T) {
	t.Parallel()

	a, b := "MCP-"+strings.Repeat("A", 128), "MCP-"+strings.Repeat("B", 128)
	first := securityInput{SystemName: a, DisplayName: a, Sensitive: true}
	second := securityInput{SystemName: b, DisplayName: b, Sensitive: true}

	forward := newInstallSnippetInputs([]securityInput{first, second})
	reverse := newInstallSnippetInputs([]securityInput{second, first})

	require.NotEqual(t, forward[0].EnvName, forward[1].EnvName)
	require.ElementsMatch(t, forward, reverse)
	require.Equal(t, "MCP_VARIABLE_1", forward[0].EnvName)
}
