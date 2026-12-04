package anthropic

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestComplianceEndpointsStayUnderExpectedPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		id             string
		expectRejected bool
	}{
		{name: "parent dot segment", id: "..", expectRejected: true},
		{name: "dot segment with slash", id: "../other", expectRejected: true},
		{name: "current dot segment", id: ".", expectRejected: true},
		{name: "percent encoded dot segment", id: "%2e%2e", expectRejected: true},
		{name: "empty", id: "", expectRejected: true},
		{name: "slash", id: "id/extra", expectRejected: false},
		{name: "query delimiter", id: "id?admin=true", expectRejected: false},
		{name: "fragment delimiter", id: "id#frag", expectRejected: false},
	}

	assertRequest := func(t *testing.T, expectRejected bool, reqURL *url.URL, err error, wantPrefix, wantSuffix string, wantSegments int) {
		t.Helper()
		if expectRejected {
			require.Error(t, err)
			require.Nil(t, reqURL, "rejected input must not send an outbound request")
			return
		}
		require.NoError(t, err)
		require.NotNil(t, reqURL)
		escaped := reqURL.EscapedPath()
		require.True(t, strings.HasPrefix(escaped, wantPrefix), "escaped path %q must stay under %q", escaped, wantPrefix)
		require.True(t, strings.HasSuffix(escaped, wantSuffix), "escaped path %q must end with %q", escaped, wantSuffix)
		parts := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
		require.Len(t, parts, wantSegments, "escaped path %q must have %d segments", escaped, wantSegments)
		require.Empty(t, reqURL.Fragment)
		cleaned := path.Clean(reqURL.Path)
		require.True(t, strings.HasPrefix(cleaned, wantPrefix), "cleaned path %q must stay under %q", cleaned, wantPrefix)
	}

	for _, tc := range cases {
		t.Run("GetChatMessages/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte(`{"data":[],"has_more":false}`))
			}))
			t.Cleanup(srv.Close)

			client := New(testGuardianPolicy(t), WithBaseURL(srv.URL), WithAPIKey("anthropic-key"))
			_, err := client.GetChatMessages(t.Context(), GetChatMessagesParams{ClaudeChatID: tc.id})
			reqURL := captured.Load()
			assertRequest(t, tc.expectRejected, reqURL, err, "/v1/compliance/apps/chats/", "/messages", 6)
			if !tc.expectRejected {
				require.Empty(t, reqURL.Query().Get("admin"))
			}
		})

		t.Run("DownloadChatFile/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte("ok"))
			}))
			t.Cleanup(srv.Close)

			client := New(testGuardianPolicy(t), WithBaseURL(srv.URL), WithAPIKey("anthropic-key"))
			dl, err := client.DownloadChatFile(t.Context(), tc.id)
			if dl != nil && dl.Body != nil {
				t.Cleanup(func() { _ = dl.Body.Close() })
			}
			reqURL := captured.Load()
			assertRequest(t, tc.expectRejected, reqURL, err, "/v1/compliance/apps/chats/files/", "/content", 7)
			if !tc.expectRejected {
				require.Empty(t, reqURL.RawQuery)
			}
		})

		t.Run("DownloadGeneratedFile/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte("ok"))
			}))
			t.Cleanup(srv.Close)

			client := New(testGuardianPolicy(t), WithBaseURL(srv.URL), WithAPIKey("anthropic-key"))
			dl, err := client.DownloadGeneratedFile(t.Context(), tc.id)
			if dl != nil && dl.Body != nil {
				t.Cleanup(func() { _ = dl.Body.Close() })
			}
			reqURL := captured.Load()
			assertRequest(t, tc.expectRejected, reqURL, err, "/v1/compliance/apps/chats/generated-files/", "/content", 7)
			if !tc.expectRejected {
				require.Empty(t, reqURL.RawQuery)
			}
		})

		t.Run("DownloadArtifact/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var captured atomic.Pointer[url.URL]
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				_, _ = w.Write([]byte("ok"))
			}))
			t.Cleanup(srv.Close)

			client := New(testGuardianPolicy(t), WithBaseURL(srv.URL), WithAPIKey("anthropic-key"))
			dl, err := client.DownloadArtifact(t.Context(), tc.id)
			if dl != nil && dl.Body != nil {
				t.Cleanup(func() { _ = dl.Body.Close() })
			}
			reqURL := captured.Load()
			assertRequest(t, tc.expectRejected, reqURL, err, "/v1/compliance/apps/artifacts/", "/content", 6)
			if !tc.expectRejected {
				require.Empty(t, reqURL.RawQuery)
			}
		})
	}
}
