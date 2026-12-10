package remotemcp

import (
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

func TestNewerVersionNeedsStrictSemver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		candidate, current string
		want               bool
	}{
		{"2.0.0", "1.0.0", true},
		{"1.0.0", "2.0.0", false},
		{"1.0.0", "1.0.0", false},
		{"2.0.0", "2.0.0-rc.1", true},
		{"2", "1.0.0", false},
		{"2.1", "1.0.0", false},
		{"v2.0.0", "1.0.0", false},
		{"02.0.0", "1.0.0", false},
		{"2.0.0", "01.0.0", false},
	} {
		require.Equal(t, tc.want, newerVersion(tc.candidate, tc.current), "%s over %s", tc.candidate, tc.current)
	}
}

func TestUpgradeViewFlagsAnyURLChange(t *testing.T) {
	t.Parallel()
	const current = "https://mcp.example.test/mcp"
	for _, tc := range []struct {
		next string
		want bool
	}{
		{current, false},
		{current + "/", true},
		{"https://mcp.example.test/v2", true},
	} {
		u := catalogueUpgrade{to: catalogue.EntryVersion{Version: "2.0.0"}, next: catalogue.Remote{Type: "streamable-http", URL: tc.next}}
		require.Equal(t, tc.want, u.view(current).ReconnectRequired, tc.next)
	}
}

func TestUpgradeForSkipsUnpublishedEntries(t *testing.T) {
	t.Parallel()
	const name = "example.test/hidden"
	version := func(v string) []byte {
		return []byte(`{"server":{"name":"` + name + `","description":"Hidden","version":"` + v + `","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/hidden"}]},"_meta":{"com.speakeasy.ai/catalog":{"supportsDcr":true}}}`)
	}
	entries, err := catalogue.LoadFS(fstest.MapFS{
		name + "/entry.json":          {Data: []byte(`{"published":false,"defaultVersion":"2.0.0"}`)},
		name + "/versions/1.0.0.json": {Data: version("1.0.0")},
		name + "/versions/2.0.0.json": {Data: version("2.0.0")},
	})
	require.NoError(t, err)
	cat, err := newVersionCatalogue(entries)
	require.NoError(t, err)

	_, ok, err := cat.upgradeFor(repo.RemoteMcpServer{
		TransportType:     "streamable-http",
		Url:               "https://mcp.example.test/hidden",
		RegistrySpecifier: pgtype.Text{String: name, Valid: true},
		RegistryVersion:   pgtype.Text{String: "1.0.0", Valid: true},
	})
	require.NoError(t, err)
	require.False(t, ok, "an unpublished entry offers no upgrade")
}
