package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// publicOAuthAllowHeaders is the request headers a public OAuth endpoint read
// with method allows. Metadata discovery also carries the MCP protocol version.
func publicOAuthAllowHeaders(method string) string {
	if method == http.MethodGet {
		return "Content-Type, Authorization, MCP-Protocol-Version"
	}
	return "Content-Type, Authorization"
}

func TestCORSMiddleware_SharedOAuthPublicEndpoints(t *testing.T) {
	t.Parallel()

	for _, env := range []string{"local", "dev", "prod"} {
		for _, tc := range []struct {
			path   string
			method string
		}{
			{"/.well-known/oauth-authorization-server/oauth/usi/issuer", http.MethodGet},
			{"/oauth/usi/issuer/.well-known/oauth-authorization-server", http.MethodGet},
			{"/oauth/usi/issuer/token", http.MethodPost},
			{"/oauth/usi/issuer/register", http.MethodPost},
			{"/oauth/usi/issuer/revoke", http.MethodPost},
			{"/.well-known/oauth-authorization-server/channels/oauth", http.MethodGet},
			{"/.well-known/oauth-protected-resource/channels/example-org/example-project/mcp", http.MethodGet},
			{"/channels/oauth/register", http.MethodPost},
			{"/channels/oauth/token", http.MethodPost},
			{"/channels/oauth/revoke", http.MethodPost},
		} {
			for _, method := range []string{tc.method, http.MethodOptions} {
				t.Run(env+"/"+method+tc.path, func(t *testing.T) {
					t.Parallel()

					reached := false
					handler := CORSMiddleware(env, "https://platform.example", []string{"https://other-platform.example"}, nil)(newMCPSecurity(t)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						reached = true
						// OAuth errors must be readable too.
						w.WriteHeader(http.StatusBadRequest)
					})))
					req := httptest.NewRequest(method, tc.path, nil)
					req.Header.Set("Origin", "https://client.example")
					req.Header.Set("Sec-Fetch-Site", "cross-site")
					req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					req.Header.Set("Access-Control-Request-Method", tc.method)
					req.Header.Set("Access-Control-Request-Headers", "content-type, authorization")
					w := httptest.NewRecorder()
					w.Header().Add("Vary", "Accept-Encoding")
					handler.ServeHTTP(w, req)

					require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
					require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
					require.Equal(t, tc.method, w.Header().Get("Access-Control-Allow-Methods"))
					require.Equal(t, publicOAuthAllowHeaders(tc.method), w.Header().Get("Access-Control-Allow-Headers"))
					require.Contains(t, strings.Split(w.Header().Get("Access-Control-Expose-Headers"), ", "), "Retry-After", "a rate-limited client must be able to read when to retry")
					require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
					if method == http.MethodOptions {
						require.Equal(t, http.StatusNoContent, w.Code)
						require.False(t, reached)
					} else {
						require.Equal(t, http.StatusBadRequest, w.Code)
						require.True(t, reached)
					}
				})
			}
		}
	}
}

func TestCORSMiddleware_SharedOAuthPrivateRoutes(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/oauth/usi/issuer/authorize",
		"/oauth/usi/issuer/connect",
		"/oauth/usi/issuer/connect/remote-session",
		"/oauth/usi/issuer/connect/mcp",
		"/oauth/usi/issuer/future-endpoint",
		"/oauth/usi/issuer/token/extra",
		"/oauth/usi/issuer/token/",
		"/oauth/usi/issuer/tokenize",
		"/oauth/usi//token",
		"/oauth/usi/issuer",
		"/oauth/usi/",
		"/.well-known/oauth-authorization-server/oauth/usi/",
		"/.well-known/oauth-authorization-server/oauth/usi/issuer/extra",
		"/oauth/usi/issuer/.well-known/oauth-authorization-server/extra",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions, http.MethodDelete} {
			t.Run(method+path, func(t *testing.T) {
				t.Parallel()

				reached := false
				handler := CORSMiddleware("prod", "https://platform.example", nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reached = true
					w.WriteHeader(http.StatusOK)
				}))
				req := httptest.NewRequest(method, path, nil)
				req.Header.Set("Origin", "https://client.example")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)

				for name := range w.Header() {
					require.False(t, strings.HasPrefix(name, "Access-Control-"), "unexpected CORS header %s", name)
				}
				require.Equal(t, method != http.MethodOptions, reached)
			})
		}
	}
}

func TestCORSMiddleware_SharedOAuthDoesNotEchoRequestedHeaders(t *testing.T) {
	t.Parallel()

	handler := CORSMiddleware("prod", "https://platform.example", nil, nil)(http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodOptions, "/oauth/usi/issuer/token", nil)
	req.Header.Set("Origin", "https://client.example")
	req.Header.Set("Access-Control-Request-Method", http.MethodDelete)
	req.Header.Set("Access-Control-Request-Headers", "X-Arbitrary-Header")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	// The browser cannot approve a DELETE or the unlisted request header.
	require.Equal(t, http.MethodPost, w.Header().Get("Access-Control-Allow-Methods"))
	require.Equal(t, "Content-Type, Authorization", w.Header().Get("Access-Control-Allow-Headers"))
}

func TestCORSMiddleware_SharedOAuthLeavesOtherRoutesUnchanged(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/oauth/usi-other/issuer/token",
		"/oauth/other/token",
		"/rpc/example",
		"/mcp/example/token",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			handler := CORSMiddleware("prod", "https://platform.example", nil, nil)(http.NotFoundHandler())
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Origin", "https://client.example")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			require.Equal(t, "https://platform.example", w.Header().Get("Access-Control-Allow-Origin"))
			require.Equal(t, "true", w.Header().Get("Access-Control-Allow-Credentials"))
		})
	}
}

func TestCORSMiddleware_ChannelsConsentAndUnknownRoutesHaveNoCORS(t *testing.T) {
	t.Parallel()

	for _, env := range []string{"local", "dev", "prod"} {
		for _, path := range []string{
			"/channels/mcp",
			"/channels/api",
			"/channels/api/",
			"/channels/example-org/example-project/mcp/",
			"/channels/example-org/example-project/mcp/extra",
			"/channels/example-org/example-project/api/",
			"/channels/example-org/example-project/api/extra",
			"/channels//example-project/mcp",
			"/channels/example-org//mcp",
			"/channels/./example-project/mcp",
			"/channels/../example-project/api",
			"/channels/example-org/example-project/%6dcp",
			"/channels/example-org/example-project/%61pi",
			"/channels/example%2Dorg/example-project/mcp",
			"/channels/example%2Forg/example-project/mcp",
			"/channels/example%252Forg/example-project/mcp",
			"/channels/example%5Corg/example-project/api",
			"/%63hannels/example-org/example-project/mcp",
			"/.well-known/oauth-protected-resource/channels/mcp",
			"/.well-known/oauth-protected-resource/channels/example-org/example-project/mcp/",
			"/.well-known/oauth-protected-resource/channels/example-org/example-project/mcp/extra",
			"/.well-known/oauth-protected-resource/channels//example-project/mcp",
			"/.well-known/oauth-protected-resource/channels/example-org/example-project/%6dcp",
			"/channels",
			"/channels/",
			"/channels/oauth",
			"/channels/oauth/",
			"/channels/oauth/authorize",
			"/channels/oauth/connect",
			"/channels/oauth/future-endpoint",
			"/channels/oauth/token/",
			"/channels/oauth/token/extra",
			"/channels/oauth/tokenize",
			"/channels/oauth//token",
			"/channels//oauth/token",
			"/channels/oauth-other/token",
			"/channels/mcp/",
			"/channels/mcp/extra",
			"/channels/mcpx",
			"/channels/api/extra",
			"/.well-known/oauth-authorization-server/channels",
			"/.well-known/oauth-authorization-server/channels/oauth/",
			"/.well-known/oauth-authorization-server/channels/oauth/extra",
			"/.well-known/oauth-authorization-server/channels//oauth",
			"/.well-known/oauth-protected-resource/channels",
			"/.well-known/oauth-protected-resource/channels/mcp/",
			"/.well-known/oauth-protected-resource/channels/mcp/extra",
			"/.well-known/oauth-protected-resource/channels//mcp",
		} {
			for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
				t.Run(env+"/"+method+path, func(t *testing.T) {
					t.Parallel()
					for _, origin := range []string{"https://client.example", "https://other-platform.example"} {
						reached := false
						handler := CORSMiddleware(env, "https://platform.example", []string{"https://other-platform.example"}, nil)(newMCPSecurity(t)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
							reached = true
							w.WriteHeader(http.StatusNotFound)
						})))
						req := httptest.NewRequest(method, path, nil)
						req.Header.Set("Origin", origin)
						req.Header.Set("Sec-Fetch-Site", "cross-site")
						req.Header.Set("Access-Control-Request-Method", http.MethodPost)
						w := httptest.NewRecorder()
						handler.ServeHTTP(w, req)

						for name := range w.Header() {
							require.False(t, strings.HasPrefix(name, "Access-Control-"), "unexpected CORS header %s for origin %s", name, origin)
						}
						require.Equal(t, method != http.MethodOptions, reached)
						if method == http.MethodOptions {
							require.Equal(t, http.StatusNoContent, w.Code)
						} else {
							require.Equal(t, http.StatusNotFound, w.Code)
						}
					}
				})
			}
		}
	}
}

const testAuthenticationHost = "auth.example"

func onTestAuthenticationHost(r *http.Request) bool {
	return r.Host == testAuthenticationHost
}

func TestCORSMiddleware_AuthenticationHostPublicEndpoints(t *testing.T) {
	t.Parallel()

	for _, env := range []string{"local", "dev", "prod"} {
		for _, tc := range []struct {
			path   string
			method string
		}{
			{"/.well-known/oauth-authorization-server/mcp/example", http.MethodGet},
			{"/.well-known/oauth-authorization-server/mcp/gateway", http.MethodGet},
			{"/.well-known/oauth-authorization-server/mcp/gateway/example-org", http.MethodGet},
			{"/.well-known/oauth-authorization-server/mcp/gateway/example-org/projects/example-project", http.MethodGet},
			{"/mcp/example/token", http.MethodPost},
			{"/mcp/example/register", http.MethodPost},
			{"/mcp/example/revoke", http.MethodPost},
			{"/mcp/gateway/token", http.MethodPost},
			{"/mcp/gateway/example-org/token", http.MethodPost},
			{"/mcp/gateway/example-org/register", http.MethodPost},
			{"/mcp/gateway/example-org/revoke", http.MethodPost},
			{"/mcp/gateway/example-org/projects/example-project/token", http.MethodPost},
			{"/mcp/gateway/example-org/projects/example-project/register", http.MethodPost},
			{"/mcp/gateway/example-org/projects/example-project/revoke", http.MethodPost},
			{"/.well-known/oauth-authorization-server/oauth/usi/issuer", http.MethodGet},
			{"/oauth/usi/issuer/token", http.MethodPost},
		} {
			for _, method := range []string{tc.method, http.MethodOptions} {
				t.Run(env+"/"+method+tc.path, func(t *testing.T) {
					t.Parallel()

					reached := false
					handler := CORSMiddleware(env, "https://platform.example", []string{"https://other-platform.example"}, nil, WithAuthenticationHost(onTestAuthenticationHost))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						reached = true
						// OAuth errors must be readable too.
						w.WriteHeader(http.StatusBadRequest)
					}))
					req := httptest.NewRequest(method, "https://"+testAuthenticationHost+tc.path, nil)
					req.Header.Set("Origin", "https://client.example")
					req.Header.Set("Access-Control-Request-Method", tc.method)
					req.Header.Set("Access-Control-Request-Headers", "content-type, authorization")
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, req)

					require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
					require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
					require.Equal(t, tc.method, w.Header().Get("Access-Control-Allow-Methods"))
					require.Equal(t, publicOAuthAllowHeaders(tc.method), w.Header().Get("Access-Control-Allow-Headers"))
					require.Contains(t, strings.Split(w.Header().Get("Access-Control-Expose-Headers"), ", "), "Retry-After")
					require.Empty(t, w.Header().Values("Vary"))
					if method == http.MethodOptions {
						require.Equal(t, http.StatusNoContent, w.Code)
						require.False(t, reached)
					} else {
						require.Equal(t, http.StatusBadRequest, w.Code)
						require.True(t, reached)
					}
				})
			}
		}
	}
}

// Every route the authentication host does not classify as public, browser
// navigation and the consent page's own requests included, receives no CORS
// policy, and a preflight for one is answered without reaching the host.
func TestCORSMiddleware_AuthenticationHostPrivateRoutes(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/mcp/example/authorize",
		"/mcp/example/connect",
		"/mcp/example/connect/remote-session",
		"/mcp/example/connect/mcp",
		"/mcp/example/connect/first-party",
		"/mcp/gateway/example-org/authorize",
		"/mcp/gateway/example-org/connect",
		"/mcp/gateway/example-org/projects/example-project/connect",
		"/mcp/gateway/connect",
		"/mcp/consent-page-0123abcd.js",
		"/mcp/consent-tools-0123abcd.js",
		"/mcp/consent-fonts/example.woff2",
		"/mcp/example",
		"/mcp/gateway/example-org",
		"/mcp/token",
		"/mcp//token",
		"/mcp/example/token/",
		"/mcp/example/token/extra",
		"/mcp/example/tokenize",
		"/mcp/example/extra/token",
		"/mcp/gateway/example-org/extra/token",
		"/mcp/gateway/example-org/projects//token",
		"/mcp/gateway/example-org/projects/example-project/extra/token",
		"/.well-known/oauth-authorization-server/mcp",
		"/.well-known/oauth-authorization-server/mcp/",
		"/.well-known/oauth-authorization-server/mcp/example/extra",
		"/.well-known/oauth-protected-resource/mcp/example",
		"/.well-known/oauth-authorization-server/platform-mcp",
		"/oauth/usi/issuer/authorize",
		"/oauth/usi/issuer/connect",
		"/channels/example-org/example-project/mcp",
		"/rpc/example",
		"/openapi.yaml",
	} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodOptions} {
			t.Run(method+path, func(t *testing.T) {
				t.Parallel()

				reached := false
				handler := CORSMiddleware("prod", "https://platform.example", nil, nil, WithAuthenticationHost(onTestAuthenticationHost))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reached = true
					w.WriteHeader(http.StatusOK)
				}))
				req := httptest.NewRequest(method, "https://"+testAuthenticationHost+path, nil)
				req.Header.Set("Origin", "https://client.example")
				req.Header.Set("Access-Control-Request-Method", http.MethodPost)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)

				for name := range w.Header() {
					require.False(t, strings.HasPrefix(name, "Access-Control-"), "unexpected CORS header %s", name)
				}
				if method == http.MethodOptions {
					require.Equal(t, http.StatusNoContent, w.Code)
					require.False(t, reached)
				} else {
					require.True(t, reached)
				}
			})
		}
	}
}

// The authentication host policy applies to that host alone. The same paths on
// any other host keep their existing policy.
func TestCORSMiddleware_AuthenticationHostLeavesOtherHostsUnchanged(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		path        string
		origin      string
		credentials string
	}{
		{"/mcp/example/token", "https://platform.example", "true"},
		{"/mcp/example/authorize", "https://platform.example", "true"},
		{"/mcp/gateway/example-org/register", "https://platform.example", "true"},
		{"/.well-known/oauth-authorization-server/mcp/example", "*", ""},
		{"/.well-known/oauth-protected-resource/mcp/example", "*", ""},
		{"/channels/example-org/example-project/mcp", "*", ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()

			handler := CORSMiddleware("prod", "https://platform.example", nil, nil, WithAuthenticationHost(onTestAuthenticationHost))(http.NotFoundHandler())
			req := httptest.NewRequest(http.MethodPost, "https://platform.example"+tc.path, nil)
			req.Header.Set("Origin", "https://client.example")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			require.Equal(t, tc.origin, w.Header().Get("Access-Control-Allow-Origin"))
			require.Equal(t, tc.credentials, w.Header().Get("Access-Control-Allow-Credentials"))
		})
	}
}

// A request for another method than a public authentication host route's own
// reaches another handler, or none, so it receives no CORS policy. That
// includes a preflight that names no method.
func TestCORSMiddleware_AuthenticationHostRequiresTheRouteMethod(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name            string
		method          string
		path            string
		requestedMethod string
	}{
		{"consent font named like a token route", http.MethodGet, "/mcp/consent-fonts/token", ""},
		{"GET on a token route", http.MethodGet, "/mcp/example/token", ""},
		{"POST on metadata", http.MethodPost, "/.well-known/oauth-authorization-server/mcp/example", ""},
		{"preflight for GET on a token route", http.MethodOptions, "/mcp/example/token", http.MethodGet},
		{"preflight for POST on metadata", http.MethodOptions, "/.well-known/oauth-authorization-server/mcp/example", http.MethodPost},
		{"preflight naming no method", http.MethodOptions, "/mcp/example/token", ""},
		{"preflight for GET on a shared token route", http.MethodOptions, "/oauth/usi/issuer/token", http.MethodGet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			handler := CORSMiddleware("prod", "https://platform.example", nil, nil, WithAuthenticationHost(onTestAuthenticationHost))(http.NotFoundHandler())
			req := httptest.NewRequest(tc.method, "https://"+testAuthenticationHost+tc.path, nil)
			req.Header.Set("Origin", "https://client.example")
			if tc.requestedMethod != "" {
				req.Header.Set("Access-Control-Request-Method", tc.requestedMethod)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			for name := range w.Header() {
				require.False(t, strings.HasPrefix(name, "Access-Control-"), "unexpected CORS header %s", name)
			}
		})
	}
}

// Metadata discovery from an MCP client carries its protocol version, so the
// metadata preflight approves that header without credentials.
func TestCORSMiddleware_OAuthMetadataAllowsProtocolVersion(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		host string
		path string
	}{
		{testAuthenticationHost, "/.well-known/oauth-authorization-server/mcp/example"},
		{testAuthenticationHost, "/.well-known/oauth-authorization-server/mcp/gateway/example-org"},
		{testAuthenticationHost, "/oauth/usi/issuer/.well-known/oauth-authorization-server"},
		{"platform.example", "/.well-known/oauth-authorization-server/oauth/usi/issuer"},
		{"platform.example", "/.well-known/oauth-authorization-server/mcp/example"},
	} {
		t.Run(tc.host+tc.path, func(t *testing.T) {
			t.Parallel()

			handler := CORSMiddleware("prod", "https://platform.example", nil, nil, WithAuthenticationHost(onTestAuthenticationHost))(http.NotFoundHandler())
			req := httptest.NewRequest(http.MethodOptions, "https://"+tc.host+tc.path, nil)
			req.Header.Set("Origin", "https://client.example")
			req.Header.Set("Access-Control-Request-Method", http.MethodGet)
			req.Header.Set("Access-Control-Request-Headers", "mcp-protocol-version")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
			require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
			require.Contains(t, strings.Split(strings.ToLower(w.Header().Get("Access-Control-Allow-Headers")), ", "), "mcp-protocol-version")
		})
	}
}
