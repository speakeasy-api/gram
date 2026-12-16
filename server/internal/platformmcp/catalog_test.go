package platformmcp

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
)

func TestEntryHasAllowedStreamableHTTPRemote(t *testing.T) {
	t.Parallel()

	entry := &types.ExternalMCPServerEntry{
		Remotes: []*types.ExternalMCPRemote{
			{URL: "https://example.test/sse", TransportType: "sse"},
			{URL: "https://example.test/mcp", TransportType: "streamable-http"},
		},
	}

	require.True(t, entryHasAllowedStreamableHTTPRemote(entry, "https://example.test/mcp"))
	require.False(t, entryHasAllowedStreamableHTTPRemote(entry, "http://example.test/mcp"))
	require.False(t, entryHasAllowedStreamableHTTPRemote(entry, "https://user:password@example.test/mcp"))
	require.False(t, entryHasAllowedStreamableHTTPRemote(entry, "https://example.test/sse"))
	require.False(t, entryHasAllowedStreamableHTTPRemote(entry, "https://other.test/mcp"))
	require.False(t, entryHasAllowedStreamableHTTPRemote(entry, "https://example.test/{region}/mcp"))
}

func TestHTTPSURLRejectsUnsafeURLs(t *testing.T) {
	t.Parallel()

	require.True(t, isHTTPSURL("https://example.test/mcp"))
	require.False(t, isHTTPSURL("http://example.test/mcp"))
	require.False(t, isHTTPSURL("https://user:password@example.test/mcp"))
	require.False(t, isHTTPSURL("https://:443/mcp"))
	require.False(t, isHTTPSURL("https://example.test/mcp#fragment"))
	require.False(t, isHTTPSURL("javascript:alert(1)"))
}

func TestHasUnresolvedRemoteTemplate(t *testing.T) {
	t.Parallel()

	require.True(t, hasUnresolvedRemoteTemplate("https://example.test/{region}/mcp"))
	require.True(t, hasUnresolvedRemoteTemplate("https://example.test/mcp?tenant={tenant}"))
	require.False(t, hasUnresolvedRemoteTemplate("https://example.test/mcp"))
}

func TestCatalogDetailsUseSnakeCaseJSONKeys(t *testing.T) {
	t.Parallel()

	encoded, err := json.Marshal(CatalogDetails{CatalogCandidate: CatalogCandidate{
		ProviderKey: "provider", CatalogRef: "reviewed/mcp", ToolCount: new(1), SetupIntent: "authorize", SupportsCIMD: true, AuthSetup: "cimd",
	}, Transport: "streamable-http", ToolNames: []string{"tool"}})

	require.NoError(t, err)
	require.JSONEq(t, `{"provider_key":"provider","catalog_ref":"reviewed/mcp","name":"","description":"","version":"","tool_count":1,"setup_intent":"authorize","transport":"streamable-http","tool_names":["tool"],"configuration":null,"requires_dashboard_setup":false,"supports_dcr":false,"supports_cimd":true,"auth_setup":"cimd"}`, string(encoded))
}

func TestCatalogConfigurationRejectsSecretAndUndeclaredValues(t *testing.T) {
	t.Parallel()

	details := CatalogDetails{
		CatalogCandidate: CatalogCandidate{CatalogRef: "example.test/mcp", Version: "2.0.0"},
		Configuration: []CatalogConfigurationField{
			{Key: "header:x-label", Kind: "header", Name: "X-Label", Required: true},
			{Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Required: true, Secret: true},
			{Key: "url_variable:region", Kind: "url_variable", Name: "region", Required: true, Choices: []string{"us", "eu"}},
		},
		remoteURLTemplate: "https://example.test/{region}/mcp",
	}

	_, err := details.resolveConfiguration(CatalogConfigurationValues{
		"header:x-label":      "label",
		"header:x-api-key":    "never-accepted",
		"url_variable:region": "us",
	})
	require.ErrorIs(t, err, ErrCatalogConfigurationRejected)

	_, err = details.resolveConfiguration(CatalogConfigurationValues{
		"header:x-label":       "label",
		"url_variable:unknown": "value",
		"url_variable:region":  "us",
	})
	require.ErrorIs(t, err, ErrCatalogConfigurationRejected)

	resolved, err := details.resolveConfiguration(CatalogConfigurationValues{
		"header:x-label":      "label",
		"url_variable:region": "eu",
	})
	require.NoError(t, err)
	require.Equal(t, "https://example.test/eu/mcp", resolved.remoteURL)
	require.Equal(t, "example.test/mcp", resolved.catalogRef, "the remote source records the entry it came from")
	require.Equal(t, "2.0.0", resolved.version)
	require.Equal(t, []resolvedCatalogHeader{
		{name: "X-Label", required: true, value: "label"},
		{name: "X-API-Key", required: true, secret: true},
	}, resolved.headers)
	require.Equal(t, []CatalogConfigurationField{{Key: "header:x-api-key", Kind: "header", Name: "X-API-Key", Required: true, Secret: true}}, resolved.pendingSecretFields)
}

func TestCatalogConfigurationRejectsSecretURLVariables(t *testing.T) {
	t.Parallel()

	_, err := (CatalogDetails{
		Configuration: []CatalogConfigurationField{{
			Key: "url_variable:tenant", Kind: "url_variable", Name: "tenant", Required: true, Secret: true,
		}},
		remoteURLTemplate: "https://example.test/{tenant}/mcp",
	}).resolveConfiguration(nil)

	require.ErrorIs(t, err, ErrCatalogConfigurationRejected)
}

func TestCatalogConfigurationHashesAreDeterministicAndDistinct(t *testing.T) {
	t.Parallel()

	first := CatalogConfigurationValues{
		"header:x-label":      "label",
		"url_variable:region": "eu",
	}
	second := CatalogConfigurationValues{
		"url_variable:region": "eu",
		"header:x-label":      "label",
	}

	firstHash := catalogConfigurationHash(first)
	require.NotEmpty(t, firstHash)
	require.Equal(t, firstHash, catalogConfigurationHash(second))
	require.NotEqual(t, firstHash, catalogConfigurationHash(CatalogConfigurationValues{
		"header:x-label":      "other-label",
		"url_variable:region": "eu",
	}))
	require.Empty(t, catalogConfigurationHash(nil))

	registrationHash := catalogRegistrationInputHash("project", "catalog", "provider", "reviewed/mcp", firstHash)
	require.NotEqual(t, registrationHash, catalogRegistrationInputHash("project", "catalog", "provider", "reviewed/mcp", catalogConfigurationHash(CatalogConfigurationValues{
		"header:x-label":      "other-label",
		"url_variable:region": "eu",
	})))
}

func TestBrowserCatalogProviderKeyRequiresValidRegistryUUID(t *testing.T) {
	t.Parallel()

	require.True(t, isBrowserCatalogProviderKey("browser-catalog-registry-7e966bfa-4df0-43ef-a54c-9c8c2e5f1b0d"))
	require.False(t, isBrowserCatalogProviderKey("browser-catalog-registry-not-a-uuid"))
	require.False(t, isBrowserCatalogProviderKey("provider-7e966bfa-4df0-43ef-a54c-9c8c2e5f1b0d"))
}

func TestBrowserCatalogDescriptorUsesRegistryScopedOpaqueIdentity(t *testing.T) {
	t.Parallel()

	registry := catalogreader.Registry{ID: uuid.MustParse("7e966bfa-4df0-43ef-a54c-9c8c2e5f1b0d"), URL: "https://catalogue.example.test"}
	descriptor := BrowserCatalogDescriptor(registry)

	require.Equal(t, registry, descriptor.Registry)
	require.Equal(t, "browser-catalog-registry-7e966bfa-4df0-43ef-a54c-9c8c2e5f1b0d", descriptor.ProviderKey)
	require.Equal(t, "dashboard_source_settings", descriptor.SetupIntent)
	require.Empty(t, descriptor.CanonicalRef)
	require.Empty(t, descriptor.AllowedRemoteURL)
}

func TestCatalogCandidateFromEntryUsesConfiguredIdentity(t *testing.T) {
	t.Parallel()

	title := "Reviewed MCP"
	candidate := catalogCandidateFromEntry(CatalogDescriptor{
		ProviderKey:  "reviewed-provider",
		CanonicalRef: "reviewed/mcp",
		SetupIntent:  "authorize",
	}, &types.ExternalMCPServerEntry{
		RegistrySpecifier: "untrusted/entry",
		Title:             &title,
		Description:       "description",
		Version:           "1.2.3",
	})

	require.Equal(t, "reviewed-provider", candidate.ProviderKey)
	require.Equal(t, "untrusted/entry", candidate.CatalogRef)
	require.Equal(t, "Reviewed MCP", candidate.Name)
	require.Nil(t, candidate.ToolCount)
	require.Equal(t, "authorize", candidate.SetupIntent)
}

func TestCatalogUnknownToolEvidenceIsOmitted(t *testing.T) {
	t.Parallel()
	details, err := projectCatalogDetails(CatalogDescriptor{}, "example/mcp", &catalogreader.ServerDetails{
		RemoteURL: "https://example.test/mcp", TransportType: "streamable-http",
	})
	require.NoError(t, err)
	for _, value := range []any{details, CandidateInspection{ToolNames: details.ToolNames, ToolCount: details.ToolCount}} {
		raw, err := json.Marshal(value)
		require.NoError(t, err)
		require.NotContains(t, string(raw), `"tool_count"`)
		require.NotContains(t, string(raw), `"tool_names"`)
	}
}

// A registry server's title, such as "Linear", names it on its card and in
// the dashboard; its reverse-DNS registry name is the fallback.
func TestCatalogDetailsNameTheServerByItsTitle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ title, want string }{
		{title: "Linear", want: "Linear"},
		{title: "  ", want: "app.linear/mcp"},
		{title: "", want: "app.linear/mcp"},
	} {
		details, err := projectCatalogDetails(CatalogDescriptor{}, "app.linear/mcp", &catalogreader.ServerDetails{
			Name: "app.linear/mcp", Title: tc.title, RemoteURL: "https://mcp.linear.app/mcp", TransportType: "streamable-http",
		})
		require.NoError(t, err)
		require.Equal(t, tc.want, details.Name)
	}
}
