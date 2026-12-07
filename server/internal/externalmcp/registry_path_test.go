package externalmcp

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestRegistryGetServerDetailsStaysUnderServersPrefix(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		serverName     string
		expectRejected bool
		wantEscaped    string
	}{
		{name: "scoped server name with slash", serverName: "app.linear/mcp", expectRejected: false, wantEscaped: "/v0.1/servers/app.linear%2Fmcp/versions/latest"},
		{name: "query delimiter", serverName: "srv?admin=true", expectRejected: false, wantEscaped: "/v0.1/servers/srv%3Fadmin=true/versions/latest"},
		{name: "fragment delimiter", serverName: "srv#frag", expectRejected: false, wantEscaped: "/v0.1/servers/srv%23frag/versions/latest"},
		{name: "parent dot segment", serverName: "..", expectRejected: true},
		{name: "dot segment with slash", serverName: "../other", expectRejected: true},
		{name: "current dot segment", serverName: ".", expectRejected: true},
		{name: "percent encoded dot segment", serverName: "%2e%2e", expectRejected: true},
		{name: "empty", serverName: "", expectRejected: true},
	}

	assertRequest := func(t *testing.T, expectRejected bool, wantEscaped string, reqURL *url.URL, err error) {
		t.Helper()
		if expectRejected {
			require.Error(t, err)
			require.Nil(t, reqURL, "rejected server name must not send an outbound request")
			return
		}
		require.NoError(t, err)
		require.NotNil(t, reqURL)
		require.Equal(t, wantEscaped, reqURL.EscapedPath())
		require.Empty(t, reqURL.RawQuery)
		require.Empty(t, reqURL.Fragment)
		cleaned := path.Clean(reqURL.Path)
		require.True(t, strings.HasPrefix(cleaned, "/v0.1/servers/"))
	}

	for _, tc := range cases {
		t.Run("RegistryClient/"+tc.name, func(t *testing.T) {
			t.Parallel()

			var captured atomic.Pointer[url.URL]
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"server":{"name":"example","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.com/mcp"}]}}`))
			}))
			t.Cleanup(srv.Close)

			tp := testenv.NewTracerProvider(t)
			policy, err := guardian.NewUnsafePolicy(tp, nil)
			require.NoError(t, err)
			client := NewRegistryClient(testenv.NewLogger(t), tp, policy, cache.NoopCache)
			client.httpClient = srv.Client()

			_, err = client.GetServerDetails(t.Context(), Registry{ID: uuid.New(), URL: srv.URL}, tc.serverName, nil)
			assertRequest(t, tc.expectRejected, tc.wantEscaped, captured.Load(), err)
		})

		t.Run("OfficialRegistryAdapter/"+tc.name, func(t *testing.T) {
			t.Parallel()

			var captured atomic.Pointer[url.URL]
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				u := *r.URL
				captured.Store(&u)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"server":{"name":"example","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.com/mcp"}]}}`))
			}))
			t.Cleanup(srv.Close)

			adapter := newOfficialRegistryAdapter(t)
			adapter.httpClient = srv.Client()
			_, err := adapter.GetServerDetails(t.Context(), Registry{ID: uuid.New(), URL: srv.URL}, tc.serverName, nil)
			assertRequest(t, tc.expectRejected, tc.wantEscaped, captured.Load(), err)
		})
	}
}
