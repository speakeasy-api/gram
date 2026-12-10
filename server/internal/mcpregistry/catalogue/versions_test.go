package catalogue_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
)

// versionedVendor is vendorVersion moved to a new URL as 2.0.0, the shape of
// a provider URL change.
func versionedVendor(t *testing.T, auth string) []catalogue.Entry {
	t.Helper()
	moved := strings.Replace(vendorVersion, `"version":"1.0.0"`, `"version":"2.0.0"`, 1)
	moved = strings.Replace(moved, "https://mcp.example.test/vendor", "https://mcp.example.test/vendor/v2", 1)
	moved = strings.Replace(moved, `"supportsDcr":true`, auth, 1)
	return fixture(t, fstest.MapFS{
		vendorName + "/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"2.0.0"}`)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
		vendorName + "/versions/2.0.0.json": {Data: []byte(moved)},
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
	})
}

func TestFindVersionResolvesHistoricalAndDefaultVersions(t *testing.T) {
	t.Parallel()
	entries := versionedVendor(t, `"supportsDcr":true`)

	old, ok, err := catalogue.FindVersion(entries, vendorName, "1.0.0")
	require.NoError(t, err)
	require.True(t, ok)
	require.False(t, old.Default)
	require.Equal(t, []catalogue.Remote{{Type: "streamable-http", URL: "https://mcp.example.test/vendor"}}, old.Remotes)
	require.JSONEq(t, vendorVersion, string(old.Record))

	current, ok, err := catalogue.FindVersion(entries, vendorName, "2.0.0")
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, current.Default)
	require.Equal(t, []catalogue.Remote{{Type: "streamable-http", URL: "https://mcp.example.test/vendor/v2"}}, current.Remotes)
	require.Empty(t, old.AuthChanges(current), "only the URL moved")

	plain, ok, err := catalogue.FindVersion(entries, plainName, "1.0.0")
	require.NoError(t, err)
	require.True(t, ok, "a record without catalog metadata still resolves")
	require.Empty(t, plain.AuthChanges(plain))
}

func TestFindVersionReportsAuthChanges(t *testing.T) {
	t.Parallel()
	entries := versionedVendor(t, `"supportsDcr":false,"authSetup":"manual"`)
	old, _, err := catalogue.FindVersion(entries, vendorName, "1.0.0")
	require.NoError(t, err)
	current, _, err := catalogue.FindVersion(entries, vendorName, "2.0.0")
	require.NoError(t, err)
	require.Equal(t, []string{"supportsDcr", "authSetup"}, old.AuthChanges(current))
}

func TestFindVersionReturnsACopyOfTheRecord(t *testing.T) {
	t.Parallel()
	entries := versionedVendor(t, `"supportsDcr":true`)
	first, _, err := catalogue.FindVersion(entries, vendorName, "1.0.0")
	require.NoError(t, err)
	first.Record[0] = '!'
	second, _, err := catalogue.FindVersion(entries, vendorName, "1.0.0")
	require.NoError(t, err)
	require.JSONEq(t, vendorVersion, string(second.Record))
}

func TestFindVersionMissing(t *testing.T) {
	t.Parallel()
	entries := versionedVendor(t, `"supportsDcr":true`)
	for _, tc := range []struct{ name, version string }{
		{vendorName, "3.0.0"},
		{"example.test/unknown", "1.0.0"},
	} {
		_, ok, err := catalogue.FindVersion(entries, tc.name, tc.version)
		require.NoError(t, err)
		require.False(t, ok, "%s %s", tc.name, tc.version)
	}
}

// TestLookupVersionReadsEmbeddedDefaults checks every embedded entry's
// default version resolves through the package-level lookup.
func TestLookupVersionReadsEmbeddedDefaults(t *testing.T) {
	t.Parallel()
	entries, err := catalogue.Load()
	require.NoError(t, err)
	require.NotEmpty(t, entries)
	for _, e := range entries {
		v, ok, err := catalogue.LookupVersion(e.Name, e.DefaultVersion)
		require.NoError(t, err, e.Name)
		require.True(t, ok, e.Name)
		require.True(t, v.Default, e.Name)
		require.NotEmpty(t, v.Remotes, e.Name)
	}
}
