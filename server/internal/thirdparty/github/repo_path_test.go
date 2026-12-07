package github

import (
	"encoding/base64"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newCapturingGitHubClient(t *testing.T, respond func(req *http.Request) (*http.Response, error)) (*Client, *[]*http.Request) {
	t.Helper()
	var mu sync.Mutex
	var requests []*http.Request
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, req)
		mu.Unlock()
		return respond(req)
	})
	client := &Client{
		appID:      1,
		privateKey: nil,
		httpClient: &http.Client{Transport: transport},
		mu:         sync.Mutex{},
		tokens:     map[installationTokenKey]cachedToken{{installationID: 1, repositoryID: 0}: {token: "test-token", expiresAt: time.Now().Add(time.Hour)}},
	}
	return client, &requests
}

func TestRepoEndpointsEscapeAndValidatePathSegments(t *testing.T) {
	t.Parallel()

	segmentCases := []struct {
		name           string
		value          string
		expectRejected bool
	}{
		{name: "parent dot segment", value: "..", expectRejected: true},
		{name: "dot segment with slash", value: "../other", expectRejected: true},
		{name: "current dot segment", value: ".", expectRejected: true},
		{name: "percent encoded dot segment", value: "%2e%2e", expectRejected: true},
		{name: "empty segment", value: "", expectRejected: true},
		{name: "slash", value: "a/b", expectRejected: false},
		{name: "query delimiter", value: "a?x=1", expectRejected: false},
		{name: "fragment delimiter", value: "a#frag", expectRejected: false},
	}

	assertSingleSegmentRequest := func(t *testing.T, expectRejected bool, reqs []*http.Request, err error, wantPrefix string, wantSegments int, wantQuery string) {
		t.Helper()
		if expectRejected {
			require.Error(t, err)
			require.Empty(t, reqs, "rejected input must not send an outbound request")
			return
		}
		require.NoError(t, err)
		require.Len(t, reqs, 1)
		req := reqs[0]
		escaped := req.URL.EscapedPath()
		require.True(t, strings.HasPrefix(escaped, wantPrefix), "escaped path %q must stay under %q", escaped, wantPrefix)
		parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
		require.Len(t, parts, wantSegments, "escaped path %q must have %d segments", escaped, wantSegments)
		require.Equal(t, wantQuery, req.URL.RawQuery)
		require.Empty(t, req.URL.Fragment)
		cleaned := path.Clean(req.URL.Path)
		require.True(t, strings.HasPrefix(cleaned, wantPrefix), "cleaned path %q must stay under %q", cleaned, wantPrefix)
	}

	for _, tc := range segmentCases {
		t.Run("GetRepoFiles/owner/"+tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, map[string]any{"tree": []any{}, "truncated": false}), nil
			})
			_, err := client.GetRepoFiles(t.Context(), 1, tc.value, "repo", "main", nil)
			assertSingleSegmentRequest(t, tc.expectRejected, *reqs, err, "/repos/", 6, "recursive=1")
		})

		t.Run("getBlob/sha/"+tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, map[string]string{
					"content":  base64.StdEncoding.EncodeToString([]byte("ok")),
					"encoding": "base64",
				}), nil
			})
			_, err := client.getBlob(t.Context(), 1, "owner", "repo", tc.value)
			assertSingleSegmentRequest(t, tc.expectRejected, *reqs, err, "/repos/owner/repo/git/blobs/", 6, "")
		})

		t.Run("AddCollaborator/repo/"+tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusCreated, map[string]any{}), nil
			})
			err := client.AddCollaborator(t.Context(), 1, "owner", tc.value, "octocat", "pull")
			assertSingleSegmentRequest(t, tc.expectRejected, *reqs, err, "/repos/owner/", 5, "")
		})
	}
}

func TestRepoBranchEndpointsPreserveSlashesAndRejectDotSegments(t *testing.T) {
	t.Parallel()

	branchCases := []struct {
		name           string
		branch         string
		expectRejected bool
		wantSuffix     string
	}{
		{name: "simple branch", branch: "main", expectRejected: false, wantSuffix: "main"},
		{name: "slash branch feature/x", branch: "feature/x", expectRejected: false, wantSuffix: "feature/x"},
		{name: "slash branch release/1.2", branch: "release/1.2", expectRejected: false, wantSuffix: "release/1.2"},
		{name: "query delimiter in branch", branch: "feature/x?admin=true", expectRejected: false, wantSuffix: "feature/x%3Fadmin=true"},
		{name: "fragment delimiter in branch", branch: "feature/x#frag", expectRejected: false, wantSuffix: "feature/x%23frag"},
		{name: "parent dot segment", branch: "..", expectRejected: true},
		{name: "nested parent dot segment", branch: "feature/../other", expectRejected: true},
		{name: "current dot segment", branch: ".", expectRejected: true},
		{name: "percent encoded dot segment", branch: "feature/%2e%2e/other", expectRejected: true},
		{name: "leading slash", branch: "/main", expectRejected: true},
		{name: "trailing slash", branch: "feature/", expectRejected: true},
		{name: "empty branch", branch: "", expectRejected: true},
		{name: "backslash separator", branch: `feature\x`, expectRejected: true},
	}

	assertBranchRequest := func(t *testing.T, expectRejected bool, reqs []*http.Request, err error, wantPrefix, wantSuffix, wantQuery string) {
		t.Helper()
		if expectRejected {
			require.Error(t, err)
			require.Empty(t, reqs, "rejected branch must not send an outbound request")
			return
		}
		require.NoError(t, err)
		require.Len(t, reqs, 1)
		req := reqs[0]
		require.Equal(t, wantPrefix+wantSuffix, req.URL.EscapedPath())
		require.Equal(t, wantQuery, req.URL.RawQuery)
		require.Empty(t, req.URL.Fragment)
		cleaned := path.Clean(req.URL.Path)
		require.True(t, strings.HasPrefix(cleaned, wantPrefix), "cleaned path %q must stay under %q", cleaned, wantPrefix)
	}

	for _, tc := range branchCases {
		t.Run("GetRepoFiles/"+tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, map[string]any{"tree": []any{}, "truncated": false}), nil
			})
			_, err := client.GetRepoFiles(t.Context(), 1, "owner", "repo", tc.branch, nil)
			assertBranchRequest(t, tc.expectRejected, *reqs, err, "/repos/owner/repo/git/trees/", tc.wantSuffix, "recursive=1")
		})

		t.Run("getRef/"+tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, map[string]any{"object": map[string]string{"sha": "abc"}}), nil
			})
			_, err := client.getRef(t.Context(), 1, "owner", "repo", tc.branch)
			assertBranchRequest(t, tc.expectRejected, *reqs, err, "/repos/owner/repo/git/ref/heads/", tc.wantSuffix, "")
		})

		t.Run("updateRef/"+tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, map[string]any{}), nil
			})
			err := client.updateRef(t.Context(), 1, "owner", "repo", tc.branch, "abc123")
			assertBranchRequest(t, tc.expectRejected, *reqs, err, "/repos/owner/repo/git/refs/heads/", tc.wantSuffix, "")
		})
	}
}

func TestGetFileContentEscapesSegmentsAndRejectsDotSegments(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		filePath       string
		expectRejected bool
		wantEscaped    string
	}{
		{name: "nested plugin path", filePath: "my-plugin/.claude-plugin/plugin.json", expectRejected: false, wantEscaped: "/repos/owner/repo/contents/my-plugin/.claude-plugin/plugin.json"},
		{name: "segment with space and query and hash", filePath: "dir/file name?v=1#top", expectRejected: false, wantEscaped: "/repos/owner/repo/contents/dir/file%20name%3Fv=1%23top"},
		{name: "parent dot segment", filePath: "..", expectRejected: true},
		{name: "nested parent dot segment", filePath: "dir/../secret", expectRejected: true},
		{name: "leading dot segment", filePath: "./plugin.json", expectRejected: true},
		{name: "percent encoded dot segment", filePath: "dir/%2e%2e/secret", expectRejected: true},
		{name: "leading slash", filePath: "/etc/passwd", expectRejected: true},
		{name: "trailing slash", filePath: "dir/", expectRejected: true},
		{name: "empty path", filePath: "", expectRejected: true},
		{name: "backslash separator", filePath: `dir\..\secret`, expectRejected: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, reqs := newCapturingGitHubClient(t, func(_ *http.Request) (*http.Response, error) {
				return jsonResponse(t, http.StatusOK, map[string]string{
					"content":  base64.StdEncoding.EncodeToString([]byte("ok")),
					"encoding": "base64",
				}), nil
			})

			_, err := client.GetFileContent(t.Context(), 1, "owner", "repo", "feature/x", tc.filePath)
			if tc.expectRejected {
				require.Error(t, err)
				require.Empty(t, *reqs, "rejected file path must not send an outbound request")
				return
			}
			require.NoError(t, err)
			require.Len(t, *reqs, 1)
			req := (*reqs)[0]
			require.Equal(t, tc.wantEscaped, req.URL.EscapedPath())
			require.Equal(t, "ref=feature%2Fx", req.URL.RawQuery)
			require.Empty(t, req.URL.Fragment)
		})
	}
}
