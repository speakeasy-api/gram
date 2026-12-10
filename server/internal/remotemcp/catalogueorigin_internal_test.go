package remotemcp

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

func TestVersionListsURL(t *testing.T) {
	t.Parallel()
	v := catalogue.EntryVersion{Name: "example.test/x", Version: "1.0.0", Remotes: []catalogue.Remote{
		{Type: "streamable-http", URL: "https://mcp.example.test/mcp"},
		{Type: "streamable-http", URL: "https://mcp.example.test/tenant/{id}/mcp"},
	}}
	for url, want := range map[string]bool{
		"https://mcp.example.test/mcp":             true,
		"HTTPS://MCP.example.test/mcp/":            true,
		"https://mcp.example.test/other":           false,
		"https://mcp.example.test/tenant/42/mcp":   false,
		"https://mcp.example.test/tenant/{id}/mcp": false,
		"": false,
	} {
		require.Equal(t, want, versionListsURL(v, url), url)
	}
}

func TestNormalizeRemoteURLKeepsEscapedReservedBytes(t *testing.T) {
	t.Parallel()
	same := [][2]string{
		{"https://Example.com/mcp/", "https://example.com/mcp"},
		{"https://example.com/a%2fb", "https://example.com/a%2Fb"},
	}
	for _, pair := range same {
		require.Equal(t, normalizeRemoteURL(pair[0]), normalizeRemoteURL(pair[1]), pair)
	}
	different := [][2]string{
		{"https://example.com/mcp%2Ffm", "https://example.com/mcp/fm"},
		{"https://example.com/mcp%2F", "https://example.com/mcp"},
		{"https://example.com/mcp%3Bv", "https://example.com/mcp;v"},
		{"https://example.com/mcp?a=1", "https://example.com/mcp"},
		{"https://example.com/mcp?", "https://example.com/mcp"},
		{"https://example.com/mcp?", "https://example.com/mcp/"},
		{"https://example.com/mcp#one", "https://example.com/mcp#two"},
	}
	for _, pair := range different {
		require.NotEqual(t, normalizeRemoteURL(pair[0]), normalizeRemoteURL(pair[1]), pair)
	}
	require.Empty(t, normalizeRemoteURL("/no-host"))
}
