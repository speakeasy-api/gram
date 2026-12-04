package urls_test

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/urls"
)

func TestJoinPath(t *testing.T) {
	t.Parallel()

	t.Run("escapes special characters and stays under base path", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name        string
			base        string
			segments    []string
			wantURL     string
			wantEscaped string
		}{
			{
				name:        "plain segments",
				base:        "https://api.example.com/v1",
				segments:    []string{"orgs", "org-123", "roles"},
				wantURL:     "https://api.example.com/v1/orgs/org-123/roles",
				wantEscaped: "/v1/orgs/org-123/roles",
			},
			{
				name:        "slash in segment is percent encoded",
				base:        "https://api.example.com/v1",
				segments:    []string{"servers", "app.linear/mcp", "versions", "latest"},
				wantURL:     "https://api.example.com/v1/servers/app.linear%2Fmcp/versions/latest",
				wantEscaped: "/v1/servers/app.linear%2Fmcp/versions/latest",
			},
			{
				name:        "query and fragment delimiters are percent encoded",
				base:        "https://api.example.com/v1",
				segments:    []string{"items", "id?admin=true#frag"},
				wantURL:     "https://api.example.com/v1/items/id%3Fadmin=true%23frag",
				wantEscaped: "/v1/items/id%3Fadmin=true%23frag",
			},
			{
				name:        "preserves base query and trailing slash",
				base:        "https://api.example.com/v1/?version=2",
				segments:    []string{"users", "café"},
				wantURL:     "https://api.example.com/v1/users/caf%C3%A9?version=2",
				wantEscaped: "/v1/users/caf%C3%A9",
			},
			{
				name:        "allows leading dot filename and internal double dot",
				base:        "https://api.example.com",
				segments:    []string{"repos", "owner", "repo", "contents", ".claude-plugin", "a..b.json"},
				wantURL:     "https://api.example.com/repos/owner/repo/contents/.claude-plugin/a..b.json",
				wantEscaped: "/repos/owner/repo/contents/.claude-plugin/a..b.json",
			},
			{
				name:        "encodes literal percent without dot segment",
				base:        "https://api.example.com/v1",
				segments:    []string{"items", "100%20done"},
				wantURL:     "https://api.example.com/v1/items/100%2520done",
				wantEscaped: "/v1/items/100%2520done",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := urls.JoinPath(tc.base, tc.segments...)
				require.NoError(t, err)
				require.Equal(t, tc.wantURL, got.String())
				require.Equal(t, tc.wantEscaped, got.EscapedPath())
			})
		}
	})

	t.Run("rejects empty and dot segments", func(t *testing.T) {
		t.Parallel()

		badSegments := []string{
			"",
			".",
			"..",
			"../admin",
			"./admin",
			"a/../b",
			`..\admin`,
			"%2e",
			"%2e%2e",
			"%2E%2E",
			"%2e%2e/admin",
			"%2e%2e%2fadmin",
			"%2e%2e%5cadmin",
			"%252e%252e",
			"%25252525252e%25252525252e",
			"%25252525252520",
		}

		for _, bad := range badSegments {
			t.Run(bad, func(t *testing.T) {
				t.Parallel()
				_, err := urls.JoinPath("https://api.example.com/v1", "items", bad)
				require.ErrorIs(t, err, urls.ErrInvalidPathSegment)
			})
		}
	})

	t.Run("rejects invalid or nil base URL", func(t *testing.T) {
		t.Parallel()

		_, err := urls.JoinURLPath(nil, "items")
		require.Error(t, err)

		for _, badBase := range []string{"", "/relative/only", "mailto:user@example.com"} {
			_, err := urls.JoinPath(badBase, "items")
			require.Error(t, err, "base %q must be rejected", badBase)
		}
	})

	t.Run("does not mutate base URL", func(t *testing.T) {
		t.Parallel()

		base, err := url.Parse("https://api.example.com/v1")
		require.NoError(t, err)
		got, err := urls.JoinURLPath(base, "items", "abc")
		require.NoError(t, err)
		require.Equal(t, "https://api.example.com/v1/items/abc", got.String())
		require.Equal(t, "https://api.example.com/v1", base.String())
	})
}

func TestSplitRelativePath(t *testing.T) {
	t.Parallel()

	t.Run("splits valid relative paths", func(t *testing.T) {
		t.Parallel()

		parts, err := urls.SplitRelativePath("my-plugin/.claude-plugin/plugin.json")
		require.NoError(t, err)
		require.Equal(t, []string{"my-plugin", ".claude-plugin", "plugin.json"}, parts)
	})

	t.Run("rejects invalid relative paths", func(t *testing.T) {
		t.Parallel()

		for _, bad := range []string{
			"",
			"/",
			"/leading/slash",
			"trailing/slash/",
			"double//slash",
			".",
			"..",
			"../secret",
			"dir/../secret",
			"dir/./file",
			"dir/%2e%2e/secret",
			`dir\file`,
		} {
			t.Run(bad, func(t *testing.T) {
				t.Parallel()
				_, err := urls.SplitRelativePath(bad)
				require.ErrorIs(t, err, urls.ErrInvalidPathSegment)
			})
		}
	})
}
