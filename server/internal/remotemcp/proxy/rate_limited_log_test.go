package proxy_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// rateLimitedLines is every rate-limit line the proxy logged.
func rateLimitedLines(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	scanner := bufio.NewScanner(logs)
	for scanner.Scan() {
		var line map[string]any
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &line))
		msg, _ := line["msg"].(string)
		if strings.Contains(msg, "rate limited") {
			// One search must find every 429 once: no other line may name it.
			require.Equal(t, proxy.RateLimitedLogMessage, msg)
			lines = append(lines, line)
		}
	}
	require.NoError(t, scanner.Err())
	return lines
}

func newRateLimitLoggingProxy(t *testing.T, upstreamURL string, logs *bytes.Buffer) *proxy.Proxy {
	t.Helper()
	p := newProxyForTest(t, upstreamURL)
	p.Logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil}))
	p.Identity = proxy.ServerIdentity{RemoteMCPServerID: "srv-abc", TunneledMCPServerID: "", McpServerID: "mcp-abc", MetaMCPServerID: ""}
	p.Owner = proxy.ServerOwner{OrganizationID: "org-abc", OrganizationSlug: "acme", ProjectID: "proj-abc", ProjectSlug: "default", McpServerSlug: "tickets"}
	p.Metrics = proxy.NewMetrics(sdkmetric.NewMeterProvider().Meter("test"), testenv.NewLogger(t))
	return p
}

func postAs(t *testing.T, p *proxy.Proxy, body string, userID string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if userID != "" {
		ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: "org-abc", UserID: userID, Email: new("person@example.com")})
	}
	return postWith(t, p, body, ctx)
}

func postWith(t *testing.T, p *proxy.Proxy, body string, ctx context.Context) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/id", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	require.NoError(t, p.Post(rec, req))
	return rec
}

// Every shape of 429 logs one line naming the server, its owner, the person and the host,
// and the app's answer is marked as the server's, whichever way it is written.
func TestProxy_Post_LogsEveryRateLimit(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		contentType string
		body        string
		gateway     string
		appStatus   int
	}{
		{name: "plain text answered as a JSON-RPC error", contentType: "text/plain", body: "rate limit exceeded", appStatus: http.StatusOK},
		{name: "JSON-RPC error relayed", contentType: "application/json", body: `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"slow down"}}`, appStatus: http.StatusTooManyRequests},
		{name: "event stream relayed", contentType: "text/event-stream", body: "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"error\":{\"code\":-32000,\"message\":\"slow down\"}}\n\n", appStatus: http.StatusTooManyRequests},
		{name: "gateway keeps the 429", contentType: "text/plain", body: "rate limit exceeded", gateway: "gateway-abc", appStatus: http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(upstream.Close)

			var logs bytes.Buffer
			p := newRateLimitLoggingProxy(t, upstream.URL, &logs)
			p.Identity.MetaMCPServerID = tc.gateway
			p.KeepRateLimitStatus = tc.gateway != ""

			for range 2 {
				rec := postAs(t, p, initializeRequest, "user-abc")
				require.Equal(t, tc.appStatus, rec.Code)
				require.Equal(t, "1", rec.Header().Get(constants.HeaderProxiedResponse))
			}

			lines := rateLimitedLines(t, &logs)
			require.Len(t, lines, 2)
			for _, line := range lines {
				require.Equal(t, "WARN", line["level"])
				require.Equal(t, "mcp-abc", line["gram.mcp_server.id"])
				require.Equal(t, "tickets", line["gram.mcp_server.slug"])
				require.Equal(t, "srv-abc", line["gram.remote_mcp_server.id"])
				require.Equal(t, "org-abc", line["gram.org.id"])
				require.Equal(t, "acme", line["gram.org.slug"])
				require.Equal(t, "proj-abc", line["gram.project.id"])
				require.Equal(t, "default", line["gram.project.slug"])
				require.Equal(t, "127.0.0.1", line["gram.remote_mcp.proxy.upstream_host"])
				require.Equal(t, "user-abc", line["user.id"])
				require.Equal(t, "initialize", line["gram.mcp.method"])
				require.Equal(t, tc.gateway != "", line["gram.remote_mcp.proxy.via_gateway"])
				require.Equal(t, true, line["gram.http.response.external"])
				require.InDelta(t, float64(http.StatusTooManyRequests), line["http.response.status_code"], 0)
				for _, value := range line {
					require.NotEqual(t, "person@example.com", value)
				}
			}
		})
	}
}

// Only a 429 is logged as a rate limit.
func TestProxy_Post_LogsOnlyRateLimits(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
			}))
			t.Cleanup(upstream.Close)

			var logs bytes.Buffer
			p := newRateLimitLoggingProxy(t, upstream.URL, &logs)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
			req.Header.Set("Content-Type", "application/json")
			_ = p.Post(httptest.NewRecorder(), req)

			require.Empty(t, rateLimitedLines(t, &logs))
		})
	}
}

// A slug the proxy was not given is printed as its id, what an organization names is escaped for
// Slack, an anonymous caller names no person, and a tunnel's address is not the server's host.
func TestProxy_Post_RateLimitLineFallsBackAndEscapes(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(upstream.Close)

	var logs bytes.Buffer
	p := newRateLimitLoggingProxy(t, upstream.URL, &logs)
	p.Identity = proxy.ServerIdentity{RemoteMCPServerID: "", TunneledMCPServerID: "tun-abc", McpServerID: "mcp-abc", MetaMCPServerID: ""}
	p.Owner = proxy.ServerOwner{OrganizationID: "org-abc", OrganizationSlug: "<!channel> & co", ProjectID: "proj-abc", ProjectSlug: "", McpServerSlug: ""}

	postAs(t, p, initializeRequest, "")

	lines := rateLimitedLines(t, &logs)
	require.Len(t, lines, 1)
	require.Equal(t, "&lt;!channel&gt; &amp; co", lines[0]["gram.org.slug"])
	require.Equal(t, "proj-abc", lines[0]["gram.project.slug"])
	require.Equal(t, "mcp-abc", lines[0]["gram.mcp_server.slug"])
	require.Equal(t, "tun-abc", lines[0]["gram.tunneled_mcp_server.id"])
	require.NotContains(t, lines[0], "gram.remote_mcp.proxy.upstream_host")
	require.NotContains(t, lines[0], "user.id")
}

// A synthetic probe is not user traffic: its 429 is neither counted nor logged.
func TestProxy_Post_DoesNotLogAProbesRateLimit(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(upstream.Close)

	var logs bytes.Buffer
	p := newRateLimitLoggingProxy(t, upstream.URL, &logs)
	p.Metrics = nil

	postAs(t, p, initializeRequest, "user-abc")

	require.Empty(t, rateLimitedLines(t, &logs))
}

// Only a signed-in person is named: an API key's creator, an agent and a workload are not.
func TestProxy_Post_RateLimitLineNamesOnlyAPerson(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(upstream.Close)

	person := uuid.NewString()
	keyAuth := &contextvalues.AuthContext{ActiveOrganizationID: "org-abc", UserID: uuid.NewString(), APIKeyID: uuid.NewString()}
	sessionAuth := &contextvalues.AuthContext{ActiveOrganizationID: "org-abc", UserID: person}
	for _, tc := range []struct {
		name   string
		auth   func(context.Context) context.Context
		person string
	}{
		{name: "shared API key", auth: func(ctx context.Context) context.Context {
			return contextvalues.WithLegacyAPIKeyAuthorization(ctx, keyAuth)
		}, person: ""},
		{name: "signed-in person", auth: func(ctx context.Context) context.Context {
			return contextvalues.WithAuthenticatedActor(ctx, sessionAuth, urn.NewPrincipal(urn.PrincipalTypeUser, person))
		}, person: person},
		{name: "agent", auth: func(ctx context.Context) context.Context {
			return contextvalues.WithAuthenticatedActor(ctx, sessionAuth, urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString()))
		}, person: ""},
		{name: "workload", auth: func(ctx context.Context) context.Context {
			return contextvalues.WithAuthenticatedActor(ctx, sessionAuth, urn.NewWorkloadPrincipal(uuid.New(), "job"))
		}, person: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var logs bytes.Buffer
			p := newRateLimitLoggingProxy(t, upstream.URL, &logs)
			postWith(t, p, initializeRequest, tc.auth(t.Context()))

			lines := rateLimitedLines(t, &logs)
			require.Len(t, lines, 1)
			if tc.person == "" {
				require.NotContains(t, lines[0], "user.id")
				return
			}
			require.Equal(t, tc.person, lines[0]["user.id"])
		})
	}
}
