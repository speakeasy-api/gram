package catalogreader

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestProjectListServer_PreservesRepositoryAndPackages(t *testing.T) {
	t.Parallel()
	entries := []serverEntry{
		{
			Server: serverJSON{
				Name:        "linked-server",
				Description: "A server whose registry entry links its source",
				Version:     "1.0.0",
				Repository: &serverRepositoryJSON{
					URL:       "https://github.com/example/mcp-server",
					Source:    "github",
					Subfolder: "servers/thing",
				},
				Packages: []serverPackageJSON{
					{
						RegistryType: "npm",
						Identifier:   "@example/mcp-server",
						Version:      "1.2.3",
						RuntimeHint:  "npx",
						Transport: struct {
							Type string `json:"type"`
						}{Type: "stdio"},
						EnvironmentVariables: []serverPackageEnvironmentVariableJSON{
							{
								Name:        "EXAMPLE_API_KEY",
								Description: "API key for the example service",
								IsSecret:    true,
								IsRequired:  true,
							},
							// Nameless declarations identify nothing.
							{Description: "orphaned", IsSecret: true, IsRequired: true},
						},
					},
					// Too incomplete to identify an artifact: dropped,
					// not surfaced as an empty declaration.
					{RegistryType: "npm"},
				},
			},
			Meta: catalogServerMeta{
				Version: serverMetaVersion{Status: "active"},
			},
		},
		{
			Server: serverJSON{
				Name:        "bare-server",
				Description: "A server whose entry links nothing",
				Version:     "1.0.0",
			},
		},
	}
	registryID := uuid.New()

	linked, err := projectListServer(registryID, entries[0])
	require.NoError(t, err)
	require.NotNil(t, linked.Repository)
	require.Equal(t, "https://github.com/example/mcp-server", linked.Repository.URL)
	require.NotNil(t, linked.Repository.Source)
	require.Equal(t, "github", *linked.Repository.Source)
	require.NotNil(t, linked.Repository.Subfolder)
	require.Equal(t, "servers/thing", *linked.Repository.Subfolder)

	require.Len(t, linked.Packages, 1, "an unidentifiable package entry is dropped")
	require.Equal(t, "npm", linked.Packages[0].RegistryType)
	require.Equal(t, "@example/mcp-server", linked.Packages[0].Identifier)
	require.Equal(t, "1.2.3", linked.Packages[0].Version)
	require.NotNil(t, linked.Packages[0].RuntimeHint)
	require.Equal(t, "npx", *linked.Packages[0].RuntimeHint)
	require.Nil(t, linked.Packages[0].FileSha256)
	require.NotNil(t, linked.Packages[0].TransportType)
	require.Equal(t, "stdio", *linked.Packages[0].TransportType)

	// The demanded credential rides along: a required secret named by the
	// package is an approval signal in its own right.
	require.Len(t, linked.Packages[0].EnvironmentVariables, 1, "a nameless declaration is dropped")
	variable := linked.Packages[0].EnvironmentVariables[0]
	require.Equal(t, "EXAMPLE_API_KEY", variable.Name)
	require.True(t, variable.IsSecret)
	require.True(t, variable.IsRequired)
	require.NotNil(t, variable.Description)

	// A registry that links nothing surfaces as absent, never as empty links.
	bare, err := projectListServer(registryID, entries[1])
	require.NoError(t, err)
	require.Nil(t, bare.Repository)
	require.Empty(t, bare.Packages)
}

func TestProjectServerDetailsRemoteSelection(t *testing.T) {
	t.Parallel()
	var record serverDetailsEntry
	require.NoError(t, json.Unmarshal([]byte(`{"server":{"name":"io.example/server","version":"1","remotes":[{"type":"sse","url":"https://example.com/first"},{"type":"sse","url":"https://example.com/last","headers":[]},{"type":"streamable-http","url":"https://example.com/http-first","headers":[]},{"type":"streamable-http","url":"https://example.com/http-last"}]},"_meta":{"com.pulsemcp/server-version":{"remotes[1]":{"tools":[]},"remotes[2]":{"tools":[]}}}}`), &record))
	for _, tc := range []struct {
		name        string
		allowed     []string
		url         string
		emptySlices bool
	}{
		{name: "first HTTP", url: "https://example.com/http-first", emptySlices: true},
		{name: "empty allowlist", allowed: []string{}, url: "https://example.com/http-first", emptySlices: true},
		{name: "last SSE", allowed: []string{"https://example.com/first", "https://example.com/last"}, url: "https://example.com/last", emptySlices: true},
		{name: "nil slices", allowed: []string{"https://example.com/first"}, url: "https://example.com/first"},
		{name: "exact URL", allowed: []string{"https://example.com/http-first/"}},
		{name: "no match", allowed: []string{"https://example.com/unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			details := projectServerDetails(record, tc.allowed)
			require.Equal(t, "io.example/server", details.Name)
			require.Equal(t, "1", details.Version)
			require.Equal(t, tc.url, details.RemoteURL)
			if tc.emptySlices {
				require.NotNil(t, details.Headers)
				require.Empty(t, details.Headers)
			} else {
				require.Nil(t, details.Headers)
			}
		})
	}
}

func TestProjectListServer_PreservesOpaqueMetadata(t *testing.T) {
	t.Parallel()
	const metadata = `{
		"io.modelcontextprotocol.registry/official": {
			"status": "active",
			"publishedAt": "2026-01-01T00:00:00Z",
			"updatedAt": "2026-02-01T00:00:00Z"
		},
		"example.com/extension": {"nested": ["opaque", 42, true]},
		"com.pulsemcp/server-version": {"supportsDcr": true, "isReadOnly": true, "toolCount": 12}
	}`
	var entry serverEntry
	require.NoError(t, json.Unmarshal([]byte(`{"server":{"name":"example/server"},"_meta":`+metadata+`}`), &entry))
	server, err := projectListServer(uuid.New(), entry)
	require.NoError(t, err)
	encoded, err := json.Marshal(server.Meta)
	require.NoError(t, err)
	require.JSONEq(t, metadata, string(encoded))
	require.False(t, server.SupportsDcr)
	require.Equal(t, "unknown", *server.AuthSetup)
	require.Nil(t, server.IsReadOnly)
	require.Nil(t, server.ToolCount)
}
