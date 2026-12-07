package riskresultsplaintext_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/secretbackfills/riskresultsplaintext"
)

func TestScrubShadowMCPDescription(t *testing.T) {
	t.Parallel()

	cases := map[string]struct{ in, match, want string }{
		"url":             {`MCP server "s" is not Speakeasy-hosted (URL: https://s.example.test/x)`, "", `MCP server "s" is not Speakeasy-hosted`},
		"url and name":    {`MCP server "s" is blocked by policy (URL: https://s.example.test) (server: Docs)`, "", `MCP server "s" is blocked by policy (server: Docs)`},
		"command":         {`MCP server "s" is a local stdio server (command: npx s --token (abc)) (server: Local)`, "", `MCP server "s" is a local stdio server (server: Local)`},
		"command paren":   {`MCP server "s" is a local stdio server (command: sh -c "x (y)")`, "", `MCP server "s" is a local stdio server`},
		"no location":     {`MCP server "s" is not in the active configuration (server: Docs)`, "", `MCP server "s" is not in the active configuration (server: Docs)`},
		"name in parens":  {`Connector is not Speakeasy-hosted (URL: https://s.example.test/mcp) (server: Docs (staging))`, "https://s.example.test/mcp", `Connector is not Speakeasy-hosted (server: Docs (staging))`},
		"url in label":    {`MCP server "s" is not Speakeasy-hosted (URL: https://s.example.test/mcp) (server: Docs (URL: reference))`, "https://s.example.test/mcp", `MCP server "s" is not Speakeasy-hosted (server: Docs (URL: reference))`},
		"label rerun":     {`MCP server "s" is not Speakeasy-hosted (server: Docs (URL: reference))`, "", `MCP server "s" is not Speakeasy-hosted`},
		"marker in cmd":   {`MCP server "s" is a local stdio server (command: start --label 'Docs (server: staging)' --token example-secret)`, "start --label 'Docs (server: staging)' --token example-secret", `MCP server "s" is a local stdio server`},
		"marker in name":  {`Official server "Docs (server: staging)" is not allowed (URL: https://s.example.test/mcp?token=example-secret)`, "", `Official server "Docs (server: staging)" is not allowed`},
		"url as name":     {`Connector is not Speakeasy-hosted (URL: https://s.example.test/mcp?k=v) (server: https://s.example.test/mcp?k=v)`, "https://s.example.test/mcp?k=v", `Connector is not Speakeasy-hosted`},
		"raw url label":   {`MCP server is blocked by policy (URL: https://s.example.test/rpc) (server: https://s.example.test/rpc?token=x)`, "https://s.example.test/rpc?token=x", `MCP server is blocked by policy`},
		"url-like label":  {`MCP server is blocked by policy (URL: https://s.example.test/rpc) (server: https://S.example.test/rpc?token=x)`, "https://s.example.test/rpc?token=x", `MCP server is blocked by policy`},
		"label no match":  {`MCP server is blocked by policy (server: https://s.example.test/rpc?token=x)`, "", `MCP server is blocked by policy`},
		"paren url label": {`MCP server is blocked by policy (server: https://s.example.test/rpc(v1))`, "", `MCP server is blocked by policy`},
		"nested label":    {`MCP server is blocked by policy (URL: https://s.example.test/rpc) (server: https://s.example.test/rpc?token=x (server: staging))`, "https://s.example.test/rpc", `MCP server is blocked by policy`},
		"command parens":  {`MCP server "s" is a local stdio server (command: start --label 'Docs (staging)')`, "start --label 'Docs (staging)'", `MCP server "s" is a local stdio server`},
	}
	for name, tc := range cases {
		require.Equal(t, tc.want, riskresultsplaintext.ScrubShadowMCPDescription(tc.in, tc.match), name)
	}
}
