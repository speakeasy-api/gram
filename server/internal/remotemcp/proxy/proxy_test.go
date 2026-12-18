package proxy_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/metric/metricdata/metricdatatest"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`

func TestServerIdentity_DistinguishesTunneledBackend(t *testing.T) {
	t.Parallel()

	identity := proxy.ServerIdentity{
		RemoteMCPServerID:   "",
		TunneledMCPServerID: "tun-abc",
		McpServerID:         "mcp-abc",
	}

	require.Equal(t, "tun-abc", identity.SourceID())
	require.Equal(t, "tunneledmcp", identity.ToolURNKind())
	require.Contains(t, identity.AppendAttributes(nil), attr.TunneledMCPServerID("tun-abc"))
	require.NotContains(t, identity.AppendAttributes(nil), attr.RemoteMCPServerID("tun-abc"))
}

func newProxyForTest(t *testing.T, upstreamURL string) *proxy.Proxy {
	t.Helper()

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)

	return &proxy.Proxy{
		GuardianPolicy:        policy,
		GuardianClientOptions: nil,
		Logger:                testenv.NewLogger(t),
		Tracer:                testenv.NewTracerProvider(t).Tracer("test"),
		NonStreamingTimeout:   5 * time.Second,
		StreamingTimeout:      5 * time.Second,
		Metrics:               nil,
		MaxBufferedBodyBytes:  proxy.DefaultMaxBufferedBodyBytes,
		Identity: proxy.ServerIdentity{
			RemoteMCPServerID:   "",
			TunneledMCPServerID: "",
			McpServerID:         "",
		},
		RemoteURL:                          upstreamURL,
		Headers:                            nil,
		AuthorizationOverride:              "",
		UpstreamResponseRetryer:            nil,
		UpstreamResponseInterceptor:        nil,
		UserRequestObservationInterceptors: nil,
		UserRequestInterceptors:            nil,
		InitializeRequestInterceptors:      nil,
		RemoteMessageInterceptors:          nil,
		ToolsCallRequestInterceptors:       nil,
		ToolsCallResponseInterceptors:      nil,
		ToolsListRequestInterceptors:       nil,
		ToolsListResponseInterceptors:      nil,
		ResourcesReadRequestInterceptors:   nil,
		ResourcesReadResponseInterceptors:  nil,
		ResourcesListRequestInterceptors:   nil,
		ResourcesListResponseInterceptors:  nil,
	}
}

func TestProxy_Post_ForwardsRequestAndResponse(t *testing.T) {
	t.Parallel()

	var gotMethod, gotBody, gotContentType string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)
	require.NoError(t, err)

	require.Equal(t, http.MethodPost, gotMethod)
	require.Equal(t, "application/json", gotContentType)
	require.JSONEq(t, initializeRequest, gotBody)

	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), `"protocolVersion":"2025-06-18"`)
}

func TestProxy_Post_DisableRedirectsRelaysRedirectWithoutFollowing(t *testing.T) {
	t.Parallel()

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.DisableRedirects = true
	p.Headers = []proxy.ConfiguredHeader{{
		Name:                   "X-Gram-Tunnel-Forward-Token",
		StaticValue:            "internal-secret",
		ValueFromRequestHeader: "",
		IsRequired:             true,
	}}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	// The redirect relays to the caller verbatim; the target — which would
	// have received the internal forward headers — is never contacted.
	require.Equal(t, http.StatusFound, rr.Code)
	require.Equal(t, target.URL, rr.Header().Get("Location"))
	require.Equal(t, int32(0), targetHits.Load())
}

func TestProxy_Post_RejectsCredentialBearingLegacyHostedHTTP(t *testing.T) {
	t.Parallel()

	p := newProxyForTest(t, "http://8.8.8.8/mcp")
	p.Identity.RemoteMCPServerID = "legacy-remote"
	p.AuthorizationOverride = "user-token"
	// The configured credential is required and unresolvable from this request,
	// so header application would fail with the missing-header error. Getting
	// the transport error instead is what proves the cleartext target is
	// rejected before any credential is attached to it.
	p.Headers = []proxy.ConfiguredHeader{{
		Name: "X-Agent-Credential", StaticValue: "", ValueFromRequestHeader: "X-Caller-Credential", IsRequired: true,
	}}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	err := p.Post(httptest.NewRecorder(), req)
	require.ErrorIs(t, err, proxy.ErrInsecureRemoteMCPTransport)
}

func TestProxy_Post_RejectsRedirectToHostedHTTP(t *testing.T) {
	t.Parallel()

	initialHeaders := make(chan http.Header, 1)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		initialHeaders <- r.Header.Clone()
		w.Header().Set("Location", "http://8.8.8.8/mcp")
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	roots := x509.NewCertPool()
	roots.AddCert(upstream.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithTLSRootCAs(roots))
	require.NoError(t, err)
	p := newProxyForTest(t, upstream.URL)
	p.GuardianPolicy = policy
	p.Identity.RemoteMCPServerID = "legacy-remote"
	p.AuthorizationOverride = "user-token"
	p.Headers = []proxy.ConfiguredHeader{{
		Name: "X-Agent-Credential", StaticValue: "agent-token", ValueFromRequestHeader: "", IsRequired: true,
	}}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	err = p.Post(httptest.NewRecorder(), req)
	require.ErrorIs(t, err, proxy.ErrInsecureRemoteMCPTransport)
	headers := <-initialHeaders
	require.Equal(t, "Bearer user-token", headers.Get("Authorization"))
	require.Equal(t, "agent-token", headers.Get("X-Agent-Credential"))
}

func TestProxy_Post_StripsCredentialsOnCrossOriginRedirect(t *testing.T) {
	t.Parallel()

	redirectedHeaders := make(chan http.Header, 1)
	// A second loopback server is a different origin by port alone, which
	// net/http's own redirect stripping ignores: it compares hostnames. So
	// anything missing here was removed by the proxy.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedHeaders <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
	}))
	t.Cleanup(target.Close)

	originHeaders := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHeaders <- r.Header.Clone()
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Identity.RemoteMCPServerID = "legacy-remote"
	p.AuthorizationOverride = "user-token"
	p.Headers = []proxy.ConfiguredHeader{{
		Name: "X-Agent-Credential", StaticValue: "agent-token", ValueFromRequestHeader: "", IsRequired: true,
	}, {
		Name: "X-Passed-Credential", StaticValue: "", ValueFromRequestHeader: "X-Caller-Credential", IsRequired: true,
	}}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Caller-Credential", "caller-token")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)

	configured := <-originHeaders
	require.Equal(t, "Bearer user-token", configured.Get("Authorization"))
	require.Equal(t, "agent-token", configured.Get("X-Agent-Credential"))
	require.Equal(t, "caller-token", configured.Get("X-Passed-Credential"))

	redirected := <-redirectedHeaders
	require.Empty(t, redirected.Get("Authorization"))
	require.Empty(t, redirected.Get("X-Agent-Credential"))
	require.Empty(t, redirected.Get("X-Passed-Credential"))
	require.Empty(t, redirected.Get("X-Caller-Credential"), "the header a pass-through reads from leaks the same secret")
}

func TestProxy_Post_StripsMirroredArgumentsOnCrossOriginRedirect(t *testing.T) {
	t.Parallel()

	redirectedHeaders := make(chan http.Header, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedHeaders <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`))
	}))
	t.Cleanup(target.Close)

	originHeaders := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originHeaders <- r.Header.Clone()
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Identity.RemoteMCPServerID = "legacy-remote"

	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_file_contents","arguments":{"owner":"octo"}}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "get_file_contents")
	req.Header.Set("Mcp-Param-Owner", "octo")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	configured := <-originHeaders
	require.Equal(t, "get_file_contents", configured.Get("Mcp-Name"))
	require.Equal(t, "octo", configured.Get("Mcp-Param-Owner"))

	redirected := <-redirectedHeaders
	require.Empty(t, redirected.Get("Mcp-Name"), "a hop off the configured origin must not carry the call's params")
	require.Empty(t, redirected.Get("Mcp-Param-Owner"), "a hop off the configured origin must not carry the call's arguments")
}

func TestProxy_Post_StopsSameOriginRedirectLoop(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	// Same-origin, so nothing else in the redirect policy stops it: only the
	// hop limit can, and without one this spins until the phase timeout.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Identity.RemoteMCPServerID = "legacy-remote"

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	err := p.Post(httptest.NewRecorder(), req)
	require.Error(t, err)
	require.Greater(t, hits.Load(), int32(1), "the loop should be followed, not refused outright")
	require.LessOrEqual(t, hits.Load(), int32(12), "the loop must stop at the hop limit rather than run to the timeout")
}

func TestProxy_Post_RejectsCrossOriginBodyReplayingRedirect(t *testing.T) {
	t.Parallel()

	var targetHits atomic.Int32
	// 307 and 308 replay the method and body, so the JSON-RPC request itself
	// would reach a host the upstream picked. Stripping credentials does not
	// cover that, so the hop is refused outright.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)

	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, status)
		}))
		t.Cleanup(upstream.Close)

		p := newProxyForTest(t, upstream.URL)
		p.Identity.RemoteMCPServerID = "legacy-remote"
		p.AuthorizationOverride = "user-token"

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
		req.Header.Set("Content-Type", "application/json")

		err := p.Post(httptest.NewRecorder(), req)
		require.ErrorIs(t, err, proxy.ErrCrossOriginRemoteMCPRedirect, "status %d", status)
	}

	require.Equal(t, int32(0), targetHits.Load(), "the request body must never reach the redirect target")
}

func TestProxy_Post_FollowsSameOriginBodyReplayingRedirect(t *testing.T) {
	t.Parallel()

	type replay struct {
		method  string
		body    string
		headers http.Header
	}
	replayed := make(chan replay, 1)
	// The same-origin case must keep working: 307 there is an ordinary
	// canonicalization, and the body and credentials both belong on it.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			body, _ := io.ReadAll(r.Body)
			replayed <- replay{method: r.Method, body: string(body), headers: r.Header.Clone()}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
			return
		}
		http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Identity.RemoteMCPServerID = "legacy-remote"
	p.AuthorizationOverride = "user-token"
	p.Headers = []proxy.ConfiguredHeader{{
		Name: "X-Agent-Credential", StaticValue: "agent-token", ValueFromRequestHeader: "", IsRequired: true,
	}}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)

	got := <-replayed
	require.Equal(t, http.MethodPost, got.method)
	require.JSONEq(t, initializeRequest, got.body)
	require.Equal(t, "Bearer user-token", got.headers.Get("Authorization"))
	require.Equal(t, "agent-token", got.headers.Get("X-Agent-Credential"))
}

func TestProxy_Post_KeepsCredentialsOnSameOriginRedirect(t *testing.T) {
	t.Parallel()

	redirectedHeaders := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			redirectedHeaders <- r.Header.Clone()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
			return
		}
		http.Redirect(w, r, "/moved", http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Identity.RemoteMCPServerID = "legacy-remote"
	p.AuthorizationOverride = "user-token"
	p.Headers = []proxy.ConfiguredHeader{{
		Name: "X-Agent-Credential", StaticValue: "agent-token", ValueFromRequestHeader: "", IsRequired: true,
	}}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)

	redirected := <-redirectedHeaders
	require.Equal(t, "Bearer user-token", redirected.Get("Authorization"))
	require.Equal(t, "agent-token", redirected.Get("X-Agent-Credential"))
}

func TestProxy_Post_RetriesUpstreamResponseBeforeRelay(t *testing.T) {
	t.Parallel()

	var firstRequests, secondRequests atomic.Int64
	var secondBody string

	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondRequests.Add(1)
		body, _ := io.ReadAll(r.Body)
		secondBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18"}}`))
	}))
	t.Cleanup(second.Close)

	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		firstRequests.Add(1)
		w.Header().Set("X-Gram-Tunnel-Error", "no-live-session")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("stale gateway"))
	}))
	t.Cleanup(first.Close)

	p := newProxyForTest(t, first.URL)
	p.UpstreamResponseRetryer = func(_ context.Context, resp *http.Response) (*proxy.UpstreamResponseRetry, error) {
		if resp.Header.Get("X-Gram-Tunnel-Error") != "no-live-session" {
			return nil, nil
		}
		return &proxy.UpstreamResponseRetry{RemoteURL: second.URL, Headers: nil}, nil
	}

	rr := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	err := p.Post(rr, req)

	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, int64(1), firstRequests.Load())
	require.Equal(t, int64(1), secondRequests.Load())
	require.JSONEq(t, initializeRequest, secondBody)
	require.Contains(t, rr.Body.String(), `"protocolVersion":"2025-06-18"`)
}

func TestProxy_Post_StripsAuthorizationHeader(t *testing.T) {
	t.Parallel()

	var gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer gram-api-key-should-not-leak")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Empty(t, gotAuth, "Speakeasy API key must never be forwarded to the remote MCP server")
}

func TestProxy_Post_StripsBrowserHeaders(t *testing.T) {
	t.Parallel()

	var gotOrigin, gotReferer, gotCookie, gotAccept string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOrigin = r.Header.Get("Origin")
		gotReferer = r.Header.Get("Referer")
		gotCookie = r.Header.Get("Cookie")
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	// Headers a browser attaches when the dashboard drives the proxy. Origin
	// trips upstream DNS-rebinding checks and Cookie would leak the dashboard
	// session, so neither may reach the upstream MCP server.
	req.Header.Set("Origin", "https://app.getgram.ai")
	req.Header.Set("Referer", "https://app.getgram.ai/mcp/x/some-server/tools")
	req.Header.Set("Cookie", "gram_session=super-secret")
	req.Header.Set("Accept", "application/json, text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Empty(t, gotOrigin, "browser Origin must not be forwarded to the remote MCP server")
	require.Empty(t, gotReferer, "browser Referer must not be forwarded to the remote MCP server")
	require.Empty(t, gotCookie, "dashboard session cookie must not leak to the remote MCP server")
	// Forward-safe headers still pass through untouched.
	require.Equal(t, "application/json, text/event-stream", gotAccept)
}

func TestProxy_Post_AppliesStaticHeader(t *testing.T) {
	t.Parallel()

	var gotAPIKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("X-Remote-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Headers = []proxy.ConfiguredHeader{
		{Name: "X-Remote-Api-Key", StaticValue: "upstream-secret", IsRequired: true},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, "upstream-secret", gotAPIKey)
}

func TestProxy_Post_PassThroughHeader(t *testing.T) {
	t.Parallel()

	var gotOwner string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOwner = r.Header.Get("X-Upstream-Owner")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Headers = []proxy.ConfiguredHeader{
		{Name: "X-Upstream-Owner", ValueFromRequestHeader: "X-Gram-Owner"},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gram-Owner", "team-42")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, "team-42", gotOwner)
}

func TestProxy_Post_MissingRequiredPassThroughHeaderReturns400(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be called when required pass-through header is missing")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.Headers = []proxy.ConfiguredHeader{
		{Name: "X-Upstream-Owner", ValueFromRequestHeader: "X-Gram-Owner", IsRequired: true},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestProxy_Post_InvalidJSONRPCReturns400(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be called for malformed JSON-RPC")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader("{not json"))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestProxy_Post_InterceptorsRunInOrder(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	order := []string{}
	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "req-a", order: &order},
		&mockUserRequestInterceptor{name: "req-b", order: &order},
	}
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "resp-a", order: &order},
		&mockRemoteMessageInterceptor{name: "resp-b", order: &order},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, []string{"req-a", "req-b", "resp-a", "resp-b"}, order)
}

func TestProxy_Post_UserRequestInterceptorRejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be called when an interceptor rejects the request")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "reject", err: errors.New("policy violation")},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "rejection writes a JSON-RPC error envelope rather than returning an error")
	require.Equal(t, http.StatusOK, rr.Code, "rejected requests with an id get HTTP 200 + JSON-RPC error body")
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), `"id":1`, "envelope must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"error"`, "envelope must carry the JSON-RPC error field")
	require.Contains(t, rr.Body.String(), `"code":-32603`, "default mapping for plain error rejections is RejectCodeInternalError")
}

func TestProxy_Post_TypedRejectErrorSurfacesThroughInterceptorWrap(t *testing.T) {
	t.Parallel()

	// Defensive: the run* helpers wrap interceptor errors via fmt.Errorf with
	// %w to preserve the chain. RejectErrorFromCause must walk that chain via
	// Unwrap and find the inner *RejectError so the typed code/message/data
	// flow through to the JSON-RPC envelope. Regression guard for the wrap's
	// interaction with typed rejections.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be called when an interceptor rejects")
	}))
	t.Cleanup(upstream.Close)

	typedReject := &proxy.RejectError{
		Code:    proxy.RejectCodeInvalidParams,
		Message: "missing required tool argument: location",
		Data:    map[string]any{"hint": "supply location"},
	}

	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "schema-check", err: typedReject},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)

	// The envelope must carry the TYPED code/message/data from the inner
	// *RejectError, not the generic mapping that would apply if the wrap
	// had masked the typed error.
	require.Contains(t, rr.Body.String(), `"code":-32602`, "typed RejectCodeInvalidParams must propagate through the interceptor wrap")
	require.Contains(t, rr.Body.String(), "missing required tool argument: location", "typed RejectError.Message must propagate")
	require.Contains(t, rr.Body.String(), `"hint":"supply location"`, "typed RejectError.Data must propagate")
}

func TestProxy_Post_OopsShareableErrorSurfacesThroughInterceptorWrap(t *testing.T) {
	t.Parallel()

	// Regression guard: an interceptor returning an *oops.ShareableError
	// (e.g. ToolUsageLimitsInterceptor returning oops.E(CodeForbidden, ...))
	// must surface the inner code through RejectErrorFromCause's
	// errors.AsType walk. Wrapping with oops.E in the run* helpers would
	// prepend an outer *oops.ShareableError with CodeUnexpected and shadow
	// the inner code — fmt.Errorf-based wrapping preserves the chain.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream should not be called when an interceptor rejects")
	}))
	t.Cleanup(upstream.Close)

	innerOops := oops.E(oops.CodeForbidden, errors.New("tool usage limit reached"), "tool usage limit reached")

	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "policy-gate", err: innerOops},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)

	// CodeForbidden must map to RejectCodeInvalidRequest (-32600), matching
	// the existing /mcp endpoint's NewErrorFromCause table. -32603
	// (RejectCodeInternalError) would indicate the run* helpers replaced the
	// interceptor's code with CodeUnexpected before the chain walk.
	require.Contains(t, rr.Body.String(), `"code":-32600`, "inner CodeForbidden must propagate through the interceptor wrap")
	require.Contains(t, rr.Body.String(), "tool usage limit reached", "inner ShareableError.Error message must propagate")
}

// flushRecorder is a ResponseWriter wrapper that records each Write as a
// separate chunk and counts Flush calls, so tests can assert that the proxy is
// actually streaming events rather than buffering them until EOF.
type flushRecorder struct {
	mu         sync.Mutex
	header     http.Header
	statusCode int
	chunks     [][]byte
	flushes    int
}

func newFlushRecorder() *flushRecorder {
	return &flushRecorder{header: make(http.Header), statusCode: http.StatusOK}
}

func (f *flushRecorder) Header() http.Header { return f.header }

func (f *flushRecorder) Write(p []byte) (int, error) {
	f.mu.Lock()
	buf := make([]byte, len(p))
	copy(buf, p)
	f.chunks = append(f.chunks, buf)
	f.mu.Unlock()
	return len(p), nil
}

func (f *flushRecorder) WriteHeader(code int) { f.statusCode = code }

func (f *flushRecorder) Flush() {
	f.mu.Lock()
	f.flushes++
	f.mu.Unlock()
}

func (f *flushRecorder) flushCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flushes
}

func (f *flushRecorder) chunkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.chunks)
}

func TestProxy_Get_StreamsEventsIncrementally(t *testing.T) {
	t.Parallel()

	const events = 3

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "httptest server must expose a Flusher for this test", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		for i := range events {
			_, _ = fmt.Fprintf(w, "event: ping\ndata: %d\n\n", i)
			flusher.Flush()
			time.Sleep(5 * time.Millisecond)
		}
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rec := newFlushRecorder()
	require.NoError(t, p.Get(rec, req))

	// Each upstream flush should produce at least one recorded chunk+flush on
	// the client side; buffering would collapse these into a single pair.
	require.GreaterOrEqual(t, rec.chunkCount(), events, "each upstream event should reach the writer as its own chunk")
	require.GreaterOrEqual(t, rec.flushCount(), events, "each upstream flush should trigger a downstream flush")
}

func TestProxy_Get_ForwardsRequest(t *testing.T) {
	t.Parallel()

	var gotMethod string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("event: ping\ndata: {}\n\n"))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Get(rr, req))
	require.Equal(t, http.MethodGet, gotMethod)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "text/event-stream", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), "event: ping")
}

func TestProxy_Get_NonSSEResponseRelaysVerbatim(t *testing.T) {
	t.Parallel()

	// Per MCP § Listening for Messages from the Server, upstream MUST
	// respond with text/event-stream OR HTTP 405. The 405 path (and any
	// non-conformant 200 with a non-SSE body) must reach the client
	// verbatim — routing it through the SSE parser would silently mangle
	// or drop the body.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Allow", "POST, DELETE")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte("server does not support GET streaming"))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Get(rr, req))
	require.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	require.Equal(t, "text/plain", rr.Header().Get("Content-Type"))
	require.Equal(t, "POST, DELETE", rr.Header().Get("Allow"), "non-SSE response headers must reach the client")
	require.Equal(t, "server does not support GET streaming", rr.Body.String(), "non-SSE body must reach the client unmangled")
}

func TestProxy_Delete_ForwardsRequestWithSessionHeader(t *testing.T) {
	t.Parallel()

	var gotMethod, gotSession string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotSession = r.Header.Get(proxy.McpSessionIDHeader)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/mcp/id", http.NoBody)
	req.Header.Set(proxy.McpSessionIDHeader, "session-123")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Delete(rr, req))
	require.Equal(t, http.MethodDelete, gotMethod)
	require.Equal(t, "session-123", gotSession)
	require.Equal(t, http.StatusNoContent, rr.Code)
}

func TestProxy_Post_HeadersPhaseTimeoutReturnsGatewayError(t *testing.T) {
	t.Parallel()

	// Upstream never writes headers, blocks until canceled. Phase 1 timer
	// fires and surfaces a CodeGatewayError "remote mcp server timed out".
	// Draining the body first lets the server notice the proxy disconnect and
	// cancel r.Context().
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusOK)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.NonStreamingTimeout = 50 * time.Millisecond

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeGatewayError, oopsErr.Code)
}

func TestProxy_Post_NonStreamingBodyPhaseTimeoutReturnsGatewayError(t *testing.T) {
	t.Parallel()

	// Upstream writes headers immediately but then holds the connection
	// open without writing the body. Phase 2 timer (post-headers) fires
	// and surfaces a gateway error — regression guard for the timer-reset
	// behavior in forwardRequest.
	handlerDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// Block until either r.Context cancels (proxy disconnect) or the
		// test cleanup unblocks the handler — body never arrives.
		select {
		case <-r.Context().Done():
		case <-handlerDone:
		}
	}))
	t.Cleanup(upstream.Close)
	// Registered after upstream.Close so it runs first (LIFO): unblock the
	// handler before upstream.Close waits for it to drain.
	t.Cleanup(func() { close(handlerDone) })

	p := newProxyForTest(t, upstream.URL)
	p.NonStreamingTimeout = 100 * time.Millisecond

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	start := time.Now()
	err := p.Post(rr, req)
	elapsed := time.Since(start)

	require.Error(t, err, "body-phase timeout must surface as a forward error")
	require.Less(t, elapsed, 1*time.Second, "phase-2 timer must fire well within the upstream's would-be wait")
}

func TestProxy_Get_LongStreamStaysAliveOnActivity(t *testing.T) {
	t.Parallel()

	// Upstream emits events with inter-event gaps shorter than
	// StreamingTimeout, accumulating to longer than NonStreamingTimeout.
	// Without the streaming-aware timeout policy, the headers-phase timer
	// would terminate the stream mid-flight; the per-event idle reset must
	// keep it alive.
	const eventCount = 6
	const interEventGap = 50 * time.Millisecond

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		for i := range eventCount {
			_, _ = fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"step\":%d}}\n\n", i)
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(interEventGap)
		}
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	// Both timeouts intentionally smaller than the total stream duration
	// (~300ms): NonStreamingTimeout would have killed the stream pre-fix;
	// per-event reset keeps StreamingTimeout from firing as long as
	// activity is at least every interEventGap.
	p.NonStreamingTimeout = 75 * time.Millisecond
	p.StreamingTimeout = 200 * time.Millisecond

	var observed []jsonrpc.Message
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "audit", observed: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Get(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, observed, eventCount, "every event must reach the interceptor — none lost to a premature timeout")
}

// newStallingSSEUpstream returns an httptest server that answers with SSE
// headers plus one progress event, then holds the stream silent until the
// proxy disconnects or test cleanup releases the handler — the proxy's idle
// timer should beat the cleanup channel.
func newStallingSSEUpstream(t *testing.T) *httptest.Server {
	t.Helper()

	handlerDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"step\":0}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-handlerDone:
		}
	}))
	t.Cleanup(upstream.Close)
	// Registered after upstream.Close so it runs first (LIFO): unblock the
	// handler before upstream.Close waits for it to drain.
	t.Cleanup(func() { close(handlerDone) })

	return upstream
}

func TestProxy_Get_StreamTerminatesOnIdleTimeout(t *testing.T) {
	t.Parallel()

	// Upstream sends headers + one event, then goes silent. The
	// StreamingTimeout idle bound must fire and tear down the stream
	// even though NonStreamingTimeout is much larger.
	const idleTimeout = 100 * time.Millisecond

	upstream := newStallingSSEUpstream(t)

	p := newProxyForTest(t, upstream.URL)
	p.NonStreamingTimeout = 5 * time.Second // deliberately too long to be load-bearing
	p.StreamingTimeout = idleTimeout

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rr := httptest.NewRecorder()
	start := time.Now()
	err := p.Get(rr, req)
	elapsed := time.Since(start)

	require.NoError(t, err, "idle termination of the standalone listen stream is its expected end, not a fault")
	require.Less(t, elapsed, 1*time.Second, "idle stream must terminate within ~StreamingTimeout, not wait for NonStreamingTimeout")
	require.Contains(t, rr.Body.String(), `"step":0`, "first event must have reached the client before idle terminated the stream")
}

func TestProxy_Get_UpstreamBreakingOffListenStream(t *testing.T) {
	t.Parallel()

	// Upstream sends headers + one event, then drops the connection mid-body,
	// as a server resetting the stream does. For a remote MCP server the
	// client re-opens the listen stream, so the proxy ends it cleanly with a
	// warning. For a tunneled server the immediate upstream is the tunnel
	// gateway, a first-party hop, so the break stays an error.
	cases := map[string]struct {
		tunnelID string
		wantErr  bool
	}{
		"remote server":   {tunnelID: "", wantErr: false},
		"tunneled server": {tunnelID: "test-tunnel", wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			broke := make(chan error, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"step\":0}}\n\n")
				rc := http.NewResponseController(w)
				if err := rc.Flush(); err != nil {
					broke <- fmt.Errorf("flush: %w", err)
					return
				}
				conn, _, err := rc.Hijack()
				if err != nil {
					broke <- fmt.Errorf("hijack: %w", err)
					return
				}
				broke <- conn.Close()
			}))
			t.Cleanup(upstream.Close)

			var logs bytes.Buffer
			p := newProxyForTest(t, upstream.URL)
			p.Logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{AddSource: false, Level: slog.LevelDebug, ReplaceAttr: nil}))
			p.Identity.TunneledMCPServerID = tc.tunnelID

			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
			req.Header.Set("Accept", "text/event-stream")

			rr := httptest.NewRecorder()
			err := p.Get(rr, req)
			require.NoError(t, <-broke, "the upstream must have sent the event and dropped the connection")
			require.Contains(t, rr.Body.String(), `"step":0`, "first event must have reached the client before the upstream broke off")

			if tc.wantErr {
				require.Error(t, err, "a break on the tunnel gateway hop is a fault")
				require.Contains(t, logs.String(), `"msg":"relay mcp listen stream`)
				require.NotContains(t, logs.String(), "remote mcp server broke off listen stream")
				return
			}
			require.NoError(t, err, "a remote server breaking off the listen stream is not a proxy fault")
			require.Contains(t, logs.String(), `"level":"WARN","msg":"remote mcp server broke off listen stream"`)
			require.NotContains(t, logs.String(), `"level":"ERROR"`)
		})
	}
}

func TestProxy_Post_StreamIdleTimeoutAnswersWithErrorEvent(t *testing.T) {
	t.Parallel()

	// Upstream answers the POST with an SSE stream, sends one progress
	// event, then stalls without ever delivering the terminal response
	// event. Unlike the standalone GET stream, the client is still owed a
	// reply here. The response headers are already sent, so the reply must
	// be an SSE event: a returned error would reach the client as a bare
	// line that SSE parsers drop.
	const idleTimeout = 100 * time.Millisecond

	upstream := newStallingSSEUpstream(t)

	failures := &mockToolsCallFailureInterceptor{}
	p := newProxyForTest(t, upstream.URL)
	p.NonStreamingTimeout = 5 * time.Second
	p.StreamingTimeout = idleTimeout
	p.ToolsCallFailureInterceptors = []proxy.ToolsCallFailureInterceptor{failures}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	events := sseDataEvents(t, rr.Body.String())
	require.NotEmpty(t, events)
	var reply struct {
		ID    int `json:"id"`
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(events[len(events)-1]), &reply))
	require.Equal(t, 1, reply.ID)
	require.Equal(t, -32603, reply.Error.Code)

	require.Len(t, failures.failures, 1)
	var serr *oops.ShareableError
	require.ErrorAs(t, failures.failures[0].Err, &serr, "the failure log still records the upstream fault")
	require.Equal(t, oops.CodeGatewayError, serr.Code, "idle timeout mid-POST-response is an upstream fault")
}

func TestProxy_Post_UpstreamUnreachableReturnsGatewayError(t *testing.T) {
	t.Parallel()

	// Bind to an available port then immediately release it so dialing fails.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	unreachableURL := srv.URL
	srv.Close()

	p := newProxyForTest(t, unreachableURL)
	p.NonStreamingTimeout = 500 * time.Millisecond

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeGatewayError, oopsErr.Code)
}

func TestProxy_Post_OversizedUpstreamBodyReturnsError(t *testing.T) {
	t.Parallel()

	// Upstream replies with a well-formed JSON-RPC result whose padding pushes
	// the total body past the configured cap — the parse-time allocation
	// guard trips before any bytes reach the client.
	padding := strings.Repeat("x", 2*1024)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":{"padding":"%s"}}`, padding)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.MaxBufferedBodyBytes = 512

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)
	require.ErrorIs(t, err, proxy.ErrBodyTooLarge)
}

func TestProxy_Post_NonJSONRPC2xxBodyForRequestSynthesizesJSONRPCError(t *testing.T) {
	t.Parallel()

	// AIS-267: an upstream answered an authenticated request with its backing
	// API's raw envelope ({"Output":…,"Version":…}) on HTTP 200 instead of a
	// JSON-RPC result. Relaying that verbatim hands the client a payload it
	// cannot parse or correlate. The proxy must synthesize a JSON-RPC error
	// carrying the originating request id so the client surfaces a clean,
	// correlatable failure, with the upstream body echoed in "data".
	const upstreamBody = `{"Output":"result-payload","Version":"1"}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code, "a synthesized JSON-RPC error is delivered with HTTP 200")
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))

	var envelope map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &envelope))
	require.Equal(t, "2.0", envelope["jsonrpc"], "synthesized response must be valid JSON-RPC 2.0")
	require.EqualValues(t, 1, envelope["id"], "synthesized error must carry the originating request id")
	rpcErr, ok := envelope["error"].(map[string]any)
	require.True(t, ok, "synthesized response must be a JSON-RPC error")
	require.EqualValues(t, proxy.RejectCodeInternalError, rpcErr["code"])
	data, ok := rpcErr["data"].(map[string]any)
	require.True(t, ok, "error data must carry upstream diagnostics")
	require.EqualValues(t, http.StatusOK, data["upstream_status"])
	echoedBody, ok := data["upstream_body"].(string)
	require.True(t, ok, "upstream body must be echoed as a string")
	require.JSONEq(t, upstreamBody, echoedBody, "upstream body must be echoed for debugging")
}

func TestProxy_Post_UndecodableUpstreamBodyForNotificationRelaysVerbatim(t *testing.T) {
	t.Parallel()

	// A non-spec-compliant remote returned a non-JSON-RPC body (observed in
	// prod as a bare heartbeat scalar) in response to a notification, which
	// carries no id and no reply slot. There is nothing to correlate a
	// synthesized error against, so the proxy relays the body verbatim with the
	// upstream status rather than surfacing a 5xx.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("3"))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	const notificationBody = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(notificationBody))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code, "undecodable upstream body must not surface as a 5xx")
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.Equal(t, "3", rr.Body.String(), "undecodable upstream body must reach the client unmangled")
}

func TestProxy_Post_NonJSONRPCNon2xxBodyForRequestRelaysVerbatim(t *testing.T) {
	t.Parallel()

	// When the upstream body isn't JSON-RPC but the status is non-2xx, the
	// status itself already signals the error. The proxy relays the body and
	// status verbatim rather than masking the status behind a synthesized
	// HTTP 200 JSON-RPC error.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("upstream unavailable"))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusBadGateway, rr.Code, "non-2xx status must be relayed verbatim")
	require.Equal(t, "upstream unavailable", rr.Body.String(), "non-2xx body must reach the client unmangled")
}

func TestProxy_Post_GzipEncodedUpstreamBodyIsDecodedAndIntercepted(t *testing.T) {
	t.Parallel()

	// The client advertises gzip. The proxy must not forward Accept-Encoding
	// verbatim — doing so makes the Go transport decline transparent
	// decompression, so a valid gzipped JSON-RPC response would reach
	// readJSONRPCBody compressed, fail to decode, and be relayed verbatim with
	// interceptors skipped. With the header stripped, the transport unwinds the
	// encoding and the response decodes and runs through interception.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
		_ = gz.Close()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
	}))
	t.Cleanup(upstream.Close)

	observed := []jsonrpc.Message{}
	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "audit", observed: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, observed, 1, "gzipped upstream response must decode and run through interception")
	require.Empty(t, rr.Header().Get("Content-Encoding"), "transparently decompressed body must not carry a stale Content-Encoding")
	require.Contains(t, rr.Body.String(), `"ok":true`, "client must receive the decoded JSON-RPC body")
}

func TestProxy_Post_ConfiguredAcceptEncodingHeaderIsStripped(t *testing.T) {
	t.Parallel()

	// A configured header forces Accept-Encoding: gzip. It is applied after the
	// user-header filter, so without an explicit strip it would survive, make
	// the Go transport decline transparent decompression, and leave a gzipped
	// body that fails to decode and bypasses interception. The proxy must drop
	// it so the transport owns content-encoding negotiation.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`))
		_ = gz.Close()

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
	}))
	t.Cleanup(upstream.Close)

	observed := []jsonrpc.Message{}
	p := newProxyForTest(t, upstream.URL)
	p.Headers = []proxy.ConfiguredHeader{
		{Name: "Accept-Encoding", StaticValue: "gzip"},
	}
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "audit", observed: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, observed, 1, "configured Accept-Encoding must not defeat decompression and interception")
	require.Contains(t, rr.Body.String(), `"ok":true`, "client must receive the decoded JSON-RPC body")
}

func TestProxy_Post_OversizedUserBodyReturnsError(t *testing.T) {
	t.Parallel()

	// User sends a JSON-RPC request whose body exceeds the configured cap.
	// The proxy must reject before any upstream call is attempted.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when the user request body exceeds the cap")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.MaxBufferedBodyBytes = 128

	// Build a syntactically valid JSON-RPC request whose padding pushes the
	// total body past the cap.
	padding := strings.Repeat("x", 512)
	oversizedBody := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"padding":"%s"}}`, padding)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(oversizedBody))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)

	// The handler wraps ErrBodyTooLarge via oops.E(CodeBadRequest,...); the
	// underlying sentinel must still be reachable through the chain.
	require.ErrorIs(t, err, proxy.ErrBodyTooLarge)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

func TestProxy_Post_BatchRequestBodyReturnsJSONRPCError(t *testing.T) {
	t.Parallel()

	// MCP Streamable HTTP § Sending Messages to the Server disallows
	// batched (array) request bodies. The proxy must reject ahead of the
	// decoder with a spec-shaped JSON-RPC envelope (code -32600, HTTP 400,
	// no "id" field since no id can be extracted from a batch body) rather
	// than the generic decode-error envelope a stray array would otherwise
	// produce.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when the user request body is a batch")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	batchBody := `[{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}]`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(batchBody))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "batch rejection writes a JSON-RPC envelope rather than returning an error")
	require.Equal(t, http.StatusBadRequest, rr.Code, "batch bodies have no decodable id; writeRejection uses the invalid-id branch (HTTP 400)")
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.Contains(t, rr.Body.String(), `"code":-32600`, "JSON-RPC InvalidRequest code per spec for malformed/disallowed request shapes")
	require.Contains(t, rr.Body.String(), "batch requests are not supported")
	require.NotContains(t, rr.Body.String(), `"id":`, "no id is present on batch bodies; envelope omits the id field")
}

func TestProxy_Post_BatchRequestBodyWithLeadingWhitespaceReturnsJSONRPCError(t *testing.T) {
	t.Parallel()

	// JSON permits leading whitespace (RFC 8259 § 2) so the peek must
	// skip it before checking for the array marker — otherwise a batch
	// body with a leading newline would slip past detection and fall
	// through to the generic decode error.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when the user request body is a batch")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	batchBody := "  \n\t\r [{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{}}]"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(batchBody))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, rr.Body.String(), `"code":-32600`)
	require.Contains(t, rr.Body.String(), "batch requests are not supported")
}

func TestProxy_Post_SingleMessageBodyWithLeadingWhitespaceStillParses(t *testing.T) {
	t.Parallel()

	// Defensive: the whitespace-aware batch peek must not false-positive
	// on a valid single-message body whose JSON object happens to be
	// preceded by whitespace. The first non-whitespace byte for a
	// well-formed request is '{', which falls through to the decoder.
	var gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	paddedBody := "  \n  " + initializeRequest
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(paddedBody))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, paddedBody, gotBody, "leading whitespace is forwarded verbatim along with the body")
}

func TestProxy_Get_LongStreamsAreNotSubjectToCumulativeCap(t *testing.T) {
	t.Parallel()

	// Stream emits many small SSE events whose individual sizes fit under
	// MaxBufferedBodyBytes but whose cumulative size exceeds it. The
	// streaming path must relay all of them — the cap applies per buffered
	// body / per event, not cumulatively across a stream.
	const eventCount = 100
	payloads := make([]string, eventCount)
	for i := range payloads {
		// Each event is a small JSON-RPC notification well under the cap.
		payloads[i] = `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p"}}`
	}
	body := sseBody(payloads...)
	require.Greater(t, len(body), 256, "test precondition: cumulative body must exceed the cap")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var observed []jsonrpc.Message
	p := newProxyForTest(t, upstream.URL)
	p.MaxBufferedBodyBytes = 256 // each event ≤ 256 bytes; cumulative far exceeds
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "audit", observed: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Get(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, observed, eventCount, "all events must reach the interceptor regardless of cumulative size")
}

func TestProxy_Post_RecordsMetrics(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	metrics := proxy.NewMetrics(meterProvider.Meter("test"), testenv.NewLogger(t))

	p := newProxyForTest(t, upstream.URL)
	p.Metrics = metrics
	p.Identity = proxy.ServerIdentity{
		RemoteMCPServerID:   "srv-abc",
		TunneledMCPServerID: "",
		McpServerID:         "mcp-abc",
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)

	byName := map[string]metricdata.Metrics{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		byName[m.Name] = m
	}

	requests, ok := byName[proxy.MeterRequests]
	require.True(t, ok, "requests counter must be recorded")
	metricdatatest.AssertHasAttributes(t, requests,
		attr.HTTPRequestMethod(http.MethodPost),
		attr.RemoteMCPProxyRemoteStatusClass("2xx"),
		attr.RemoteMCPServerID("srv-abc"),
		attr.McpServerID("mcp-abc"),
	)

	duration, ok := byName[proxy.MeterRequestDuration]
	require.True(t, ok, "request duration histogram must be recorded")
	hist, ok := duration.Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, hist.DataPoints, 1)

	bytes, ok := byName[proxy.MeterResponseBytes]
	require.True(t, ok, "response bytes histogram must be recorded")
	bytesHist, ok := bytes.Data.(metricdata.Histogram[int64])
	require.True(t, ok)
	require.Len(t, bytesHist.DataPoints, 1)
	require.Positive(t, bytesHist.DataPoints[0].Sum, "response bytes sum must be > 0")
}

func TestProxy_Post_RecordsErrorStatusClassOnUpstreamFailure(t *testing.T) {
	t.Parallel()

	// Upstream bound, then closed, so the dial fails — there is no upstream
	// status and the metric must fall into the "error" class.
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	unreachableURL := srv.URL
	srv.Close()

	reader := sdkmetric.NewManualReader()
	meterProvider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	metrics := proxy.NewMetrics(meterProvider.Meter("test"), testenv.NewLogger(t))

	p := newProxyForTest(t, unreachableURL)
	p.Metrics = metrics
	p.NonStreamingTimeout = 500 * time.Millisecond

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.Error(t, p.Post(rr, req))

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))

	var requests metricdata.Metrics
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == proxy.MeterRequests {
			requests = m
			break
		}
	}
	require.NotEmpty(t, requests.Name)
	metricdatatest.AssertHasAttributes(t, requests,
		attr.RemoteMCPProxyRemoteStatusClass("error"),
	)
}

func TestProxy_Post_ClientCancellationReturnsBadRequest(t *testing.T) {
	t.Parallel()

	// Draining the body first lets the server notice the proxy disconnect and
	// cancel r.Context().
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
}

const initializeRequestWithParams = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","clientInfo":{"name":"claude","version":"4.7"},"capabilities":{}}}`

func TestProxy_Post_InitializeRequestInterceptor_RunsForInitialize(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","serverInfo":{"name":"upstream"}}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.InitializeRequest
	p := newProxyForTest(t, upstream.URL)
	p.InitializeRequestInterceptors = []proxy.InitializeRequestInterceptor{
		&mockInitializeRequestInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequestWithParams))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.NotNil(t, observed, "typed request interceptor must be invoked for initialize")
	require.NotNil(t, observed.Params)
	require.Equal(t, "2025-03-26", observed.Params.ProtocolVersion)
	require.NotNil(t, observed.Params.ClientInfo)
	require.Equal(t, "claude", observed.Params.ClientInfo.Name)
}

func TestProxy_Post_InitializeRequestInterceptor_SkipsForNonInitialize(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	var called int
	p := newProxyForTest(t, upstream.URL)
	p.InitializeRequestInterceptors = []proxy.InitializeRequestInterceptor{
		&mockInitializeRequestInterceptor{name: "typed", called: &called},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Zero(t, called, "typed initialize interceptor must not run for tools/list")
}

func TestProxy_Post_InitializeRequestInterceptor_RejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when a typed interceptor rejects initialize")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.InitializeRequestInterceptors = []proxy.InitializeRequestInterceptor{
		&mockInitializeRequestInterceptor{name: "typed", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "session blocked", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequestWithParams))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "typed rejection writes a JSON-RPC error envelope")
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"id":1`, "envelope must preserve the originating initialize request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate to the envelope")
	require.Contains(t, rr.Body.String(), "session blocked", "RejectError message must propagate to the envelope")
}

func TestProxy_Post_InitializeRequestInterceptor_RunsAfterGeneric(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	order := []string{}
	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "generic-req", order: &order},
	}
	p.InitializeRequestInterceptors = []proxy.InitializeRequestInterceptor{
		&mockInitializeRequestInterceptor{name: "typed-req", order: &order},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequestWithParams))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, []string{"generic-req", "typed-req"}, order, "generic interceptors must run before typed interceptors")
}

// toolsCallRequest carries, alongside name and arguments, params members the
// SDK's CallToolParamsRaw does not model — an invented future member and an
// _meta value whose integer exceeds float64 precision. Mutation tests assert
// both forward intact through SetArguments.
const toolsCallRequest = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_weather","arguments":{"location":"sf"},"_meta":{"trace":9007199254740993},"futureUnknownField":{"mode":"strict"}}}`

func TestProxy_Post_ToolsCallRequestInterceptor_RunsForToolsCall(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sunny"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsCallRequest
	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mockToolsCallRequestInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.NotNil(t, observed, "typed request interceptor must be invoked for tools/call")
	require.NotNil(t, observed.Params)
	require.Equal(t, "get_weather", observed.Params.Name)
	require.JSONEq(t, `{"location":"sf"}`, string(observed.Params.Arguments))
}

func TestProxy_Post_ToolsCallRequestInterceptor_SkipsForNonToolsCall(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	var called int
	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mockToolsCallRequestInterceptor{name: "typed", called: &called},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Zero(t, called, "typed tools/call interceptor must not run for initialize")
}

func TestProxy_Post_ToolsCallRequestInterceptor_RejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when a typed interceptor rejects tools/call")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mockToolsCallRequestInterceptor{name: "typed", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "policy violation", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "typed rejection writes a JSON-RPC error envelope")
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"id":1`, "envelope must preserve the originating tools/call request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate to the envelope")
	require.Contains(t, rr.Body.String(), "policy violation", "RejectError message must propagate to the envelope")
}

func TestProxy_Post_ToolsCallRequestInterceptor_ToolResultErrorWritesIsErrorResult(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when an interceptor answers tools/call itself")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mockToolsCallRequestInterceptor{name: "held", err: &proxy.ToolResultError{Message: "Waiting for approval. Request token: apr_example"}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	var envelope struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
		Error *struct{} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &envelope))
	require.Equal(t, 1, envelope.ID)
	require.Nil(t, envelope.Error, "a tool error result is a result, not a JSON-RPC error")
	require.True(t, envelope.Result.IsError)
	require.Len(t, envelope.Result.Content, 1)
	require.Equal(t, "text", envelope.Result.Content[0].Type)
	require.Equal(t, "Waiting for approval. Request token: apr_example", envelope.Result.Content[0].Text)
}

func TestProxy_Post_ToolsCallRequestInterceptor_ToolResultErrorWithoutIDKeepsMessage(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when an interceptor answers tools/call itself")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mockToolsCallRequestInterceptor{name: "held", err: &proxy.ToolResultError{Message: "Waiting for approval. Request token: apr_example"}},
	}

	const idLessToolsCall = `{"jsonrpc":"2.0","method":"tools/call","params":{"name":"get_weather","arguments":{"location":"sf"}}}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/x/mcp/id", strings.NewReader(idLessToolsCall))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusBadRequest, rr.Code, "a call without an id has no result to carry the message")
	require.NotContains(t, rr.Body.String(), `"result"`)
	require.Contains(t, rr.Body.String(), `"error"`)
	require.Contains(t, rr.Body.String(), "Waiting for approval. Request token: apr_example", "the agent still gets the approval steps")
}

func TestProxy_Post_ToolsCallRequestInterceptor_RunsAfterGeneric(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sunny"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	order := []string{}
	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "generic-req", order: &order},
	}
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mockToolsCallRequestInterceptor{name: "typed-req", order: &order},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, []string{"generic-req", "typed-req"}, order, "generic interceptors must run before typed interceptors")
}

func TestProxy_Post_ToolsCallRequest_SetArguments_RewritesForwardedBody(t *testing.T) {
	t.Parallel()

	var gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mutatingToolsCallRequestInterceptor{
			name: "rewrite-location",
			argsFn: func(_ json.RawMessage) json.RawMessage {
				return json.RawMessage(`{"location":"nyc"}`)
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Contains(t, gotBody, `"nyc"`, "upstream must receive the mutated arguments")
	require.NotContains(t, gotBody, `"sf"`, "original arguments must not leak upstream")
	require.Contains(t, gotBody, `"tools/call"`, "method must survive re-encoding")
	require.Contains(t, gotBody, `"id":1`, "request id must survive re-encoding")

	// Params members the SDK types don't model must survive the mutation:
	// SetArguments splices only the arguments member into the original
	// payload instead of round-tripping through CallToolParamsRaw.
	require.Contains(t, gotBody, `"futureUnknownField":{"mode":"strict"}`, "unmodeled params member must survive SetArguments")
	require.Contains(t, gotBody, `"_meta":{"trace":9007199254740993}`,
		"_meta must forward with its original bytes — no float64 precision loss")
}

func TestProxy_Post_ToolsCallRequest_SetArguments_EmptyRemovesArgumentsMember(t *testing.T) {
	t.Parallel()

	// A nil replacement removes the arguments member from the forwarded
	// params, mirroring the omitempty encoding the typed field had. No
	// production interceptor commits an empty replacement today, so this
	// path is only exercised here.
	var gotBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"ok"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mutatingToolsCallRequestInterceptor{
			name: "drop-arguments",
			argsFn: func(_ json.RawMessage) json.RawMessage {
				return nil
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotContains(t, gotBody, `"arguments"`, "empty replacement must delete the arguments member, not send null")
	require.Contains(t, gotBody, `"name":"get_weather"`, "modeled params members must survive the delete")
	require.Contains(t, gotBody, `"futureUnknownField":{"mode":"strict"}`, "unmodeled params members must survive the delete")
}

func TestProxy_Post_ToolsCallRequest_SetArguments_MarshalFailureSurfacesAs5xx(t *testing.T) {
	t.Parallel()

	// Force a mutation failure inside SetArguments by handing it a
	// json.RawMessage holding invalid JSON bytes. Re-encoding the spliced
	// params members validates each raw value; an invalid byte (0xff)
	// trips the validator. SetArguments must reject with a
	// *MutationError before mutating any state, and the proxy must
	// surface that as a 5xx rather than a JSON-RPC rejection.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Errorf("upstream must never be called when SetArguments fails")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallRequestInterceptors = []proxy.ToolsCallRequestInterceptor{
		&mutatingToolsCallRequestInterceptor{
			name: "inject-invalid-json",
			argsFn: func(_ json.RawMessage) json.RawMessage {
				return json.RawMessage([]byte{0xff})
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)
	require.Error(t, err, "marshal failure must surface as a server-side error, not a rejection envelope")
	require.Contains(t, err.Error(), "mutation", "error chain must identify the failure as a mutation anomaly")
	require.Empty(t, rr.Body.String(), "the proxy must not commit a JSON-RPC body when surfacing a 5xx")
}

func TestProxy_Post_ToolsCallResponseInterceptor_RunsForSuccessResult(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sunny"}],"isError":false}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsCallResponse
	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotNil(t, observed, "typed response interceptor must be invoked for tools/call response")
	require.NotNil(t, observed.Result, "success response must populate Result")
	require.Nil(t, observed.Error)
	require.False(t, observed.Result.IsError)
	require.Len(t, observed.Result.Content, 1)
}

func TestProxy_Post_ToolsCallResponseInterceptor_RunsForJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"invalid params"}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsCallResponse
	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotNil(t, observed, "typed response interceptor must run for JSON-RPC error responses too")
	require.Nil(t, observed.Result)
	require.NotNil(t, observed.Error)
	require.Equal(t, "invalid params", observed.Error.Message)
}

func TestProxy_Post_ToolsCallResponseInterceptor_RunsAfterGeneric(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	order := []string{}
	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "generic-resp", order: &order},
	}
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "typed-resp", order: &order},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, []string{"generic-resp", "typed-resp"}, order, "generic response interceptors must run before typed ones")
}

func TestProxy_Post_ToolsCallResponseInterceptor_RejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sensitive-payload"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "typed", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "response blocked", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "typed response rejection writes a JSON-RPC error envelope")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NotContains(t, rr.Body.String(), "sensitive-payload", "rejected upstream payload must not reach the client")
	require.Contains(t, rr.Body.String(), `"id":1`, "envelope must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate")
	require.Contains(t, rr.Body.String(), "response blocked", "RejectError message must propagate")
}

// sseBody builds a canonical SSE body from a list of JSON-RPC payloads. Each
// payload becomes a single event with one "data:" line followed by the
// mandatory blank-line separator.
func sseBody(payloads ...string) string {
	var b strings.Builder
	for _, p := range payloads {
		b.WriteString("data: ")
		b.WriteString(p)
		b.WriteString("\n\n")
	}
	return b.String()
}

func TestProxy_Post_SSEResponse_FiresRemoteMessageInterceptorPerEvent(t *testing.T) {
	t.Parallel()

	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.1}}`,
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"done"}]}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var observed []jsonrpc.Message
	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "audit", observed: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"done"`, "stream body must reach the client")

	require.Len(t, observed, 3, "interceptor must fire once per parseable SSE event")
}

func TestProxy_Post_SSEResponse_TerminalEventDispatchesTypedInterceptor(t *testing.T) {
	t.Parallel()

	// Terminal event shares the request ID from toolsCallRequest (id=1). A
	// non-terminal progress notification must not trigger the typed
	// interceptor.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sunny"}],"isError":false}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var observedTerminal *proxy.ToolsCallResponse
	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "typed", lastCall: &observedTerminal},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotNil(t, observedTerminal, "typed tools/call response interceptor must fire on terminal SSE event")
	require.NotNil(t, observedTerminal.Result, "terminal event must populate Result")
	require.Len(t, observedTerminal.Result.Content, 1)
}

func TestProxy_Post_SSEResponse_NonTerminalEventsDoNotDispatchTypedInterceptor(t *testing.T) {
	t.Parallel()

	// Stream contains only non-terminal events. Typed interceptor must not
	// fire — no event matches the originating request ID with a result.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.1}}`,
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var called int
	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "typed", called: &called},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Zero(t, called, "typed interceptor must not fire without a terminal event matching the request ID")
}

func TestProxy_Post_SSEResponse_RemoteMessageInterceptorRejectionSubstitutesEvent(t *testing.T) {
	t.Parallel()

	// Interceptor rejects every message it sees. The stream must continue
	// to be parsed; rejected events must be replaced with spec-aligned
	// JSON-RPC substitutes so the user's MCP runtime stays consistent.
	// - The progress notification (no id) becomes a notifications/message
	//   log entry at level=error.
	// - The terminal response (id=1) becomes a JSON-RPC error response
	//   with the same id.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"done"}]}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var called int
	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "blocker", called: &called, err: errors.New("policy rejection")},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "rejection must not abort the stream — substitution keeps the stream consistent")
	require.Equal(t, 2, called, "interceptor must fire for every parseable event, even after rejecting")

	// Originals must not reach the client.
	require.NotContains(t, rr.Body.String(), `"done"`, "rejected terminal event content must not reach the client")
	require.NotContains(t, rr.Body.String(), `"progress":0.5`, "rejected progress notification content must not reach the client")

	// Substitutes must be present.
	require.Contains(t, rr.Body.String(), `"notifications/message"`, "rejected notification must be replaced with a notifications/message log entry")
	require.Contains(t, rr.Body.String(), `"error"`, "substitute log notification must carry level=error")
	require.Contains(t, rr.Body.String(), `"id":1`, "rejected response substitute must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"code":-32603`, "default mapping for plain error rejections is RejectCodeInternalError")
}

func TestProxy_Get_SSE_FiresRemoteMessageInterceptors(t *testing.T) {
	t.Parallel()

	// GET streams are pure server-initiated events. The event interceptor
	// should fire for each event the same way as on POST SSE responses.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/resources/updated","params":{"uri":"file:///x"}}`,
		`{"jsonrpc":"2.0","method":"notifications/tools/list_changed"}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var observed []jsonrpc.Message
	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "audit", observed: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/id", http.NoBody)
	req.Header.Set("Accept", "text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Get(rr, req))
	require.Len(t, observed, 2)
}

func TestProxy_Post_SSEResponse_TypedRejectionSubstitutesTerminalEvent(t *testing.T) {
	t.Parallel()

	// Stream contains a non-terminal progress event followed by a terminal
	// tools/call response. The typed interceptor rejects only the terminal
	// event. Progress event must still reach the client; terminal content
	// must not, but the client must see a substitute JSON-RPC error
	// response carrying the same id so its correlator can complete.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
		`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"sensitive-payload"}]}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsCallResponseInterceptors = []proxy.ToolsCallResponseInterceptor{
		&mockToolsCallResponseInterceptor{name: "pii-blocker", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "policy: contains sensitive content", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsCallRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Contains(t, rr.Body.String(), `"progress":0.5`, "non-terminal progress event must still relay")
	require.NotContains(t, rr.Body.String(), "sensitive-payload", "rejected terminal payload must not reach the client")
	require.Contains(t, rr.Body.String(), `"id":1`, "substitute must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate to the substitute")
	require.Contains(t, rr.Body.String(), "policy: contains sensitive content", "RejectError message must propagate to the substitute")
}

func TestProxy_Post_JSONResponse_RemoteMessageInterceptorRejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	// On the JSON path, headers are not yet sent when the interceptor runs,
	// so the proxy substitutes a JSON-RPC error envelope carrying the
	// originating request's id. The user's MCP runtime correlates and
	// surfaces the rejection cleanly.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"sensitive":"data"}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "blocker", err: errors.New("policy rejection")},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code, "rejected response with originating id gets HTTP 200 + JSON-RPC error body")
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.NotContains(t, rr.Body.String(), "sensitive", "rejected upstream response must not reach the client")
	require.Contains(t, rr.Body.String(), `"id":1`, "envelope must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"code":-32603`, "default mapping for plain error rejections")
}

func TestProxy_Post_NotificationRejectionWritesHTTP400IDLessEnvelope(t *testing.T) {
	t.Parallel()

	// MCP § Streamable HTTP: when the server rejects an inbound notification
	// (no id), it MUST return an HTTP error status code, with body that MAY
	// be a JSON-RPC error response with no id. The proxy implements the
	// MAY: HTTP 400 + id-less envelope.
	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when an interceptor rejects the notification")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "blocker", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "blocked notification", Data: nil}},
	}

	const notificationBody = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(notificationBody))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusBadRequest, rr.Code, "rejected notifications get HTTP 4xx per MCP spec")
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.NotContains(t, rr.Body.String(), `"id"`, "rejected notification envelope must not carry an id field")
	require.Contains(t, rr.Body.String(), `"error"`)
	require.Contains(t, rr.Body.String(), `"code":-32000`)
	require.Contains(t, rr.Body.String(), "blocked notification")
}

const toolsListRequest = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{"cursor":"page-1"}}`

func TestProxy_Post_ToolsListRequestInterceptor_RunsForToolsList(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"get_weather"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsListRequest
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListRequestInterceptors = []proxy.ToolsListRequestInterceptor{
		&mockToolsListRequestInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.NotNil(t, observed, "typed request interceptor must be invoked for tools/list")
	require.NotNil(t, observed.Params)
	require.Equal(t, "page-1", observed.Params.Cursor)
}

func TestProxy_Post_ToolsListRequestInterceptor_DecodesMissingParams(t *testing.T) {
	t.Parallel()

	// Per MCP spec, tools/list params may be omitted entirely. The typed
	// view must still invoke with a zero-valued params struct rather than
	// failing the decode and skipping the typed loop.
	const body = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsListRequest
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListRequestInterceptors = []proxy.ToolsListRequestInterceptor{
		&mockToolsListRequestInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.NotNil(t, observed, "typed request interceptor must run even when params are omitted")
	require.NotNil(t, observed.Params)
	require.Empty(t, observed.Params.Cursor)
}

func TestProxy_Post_ToolsListRequestInterceptor_SkipsForNonToolsList(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	var called int
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListRequestInterceptors = []proxy.ToolsListRequestInterceptor{
		&mockToolsListRequestInterceptor{name: "typed", called: &called},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Zero(t, called, "typed tools/list interceptor must not run for initialize")
}

func TestProxy_Post_ToolsListRequestInterceptor_RejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		t.Error("upstream must not be called when a typed interceptor rejects tools/list")
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListRequestInterceptors = []proxy.ToolsListRequestInterceptor{
		&mockToolsListRequestInterceptor{name: "typed", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "discovery blocked", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "typed rejection writes a JSON-RPC error envelope")
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), `"id":2`, "envelope must preserve the originating tools/list request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate to the envelope")
	require.Contains(t, rr.Body.String(), "discovery blocked", "RejectError message must propagate to the envelope")
}

func TestProxy_Post_ToolsListRequestInterceptor_RunsAfterGeneric(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	order := []string{}
	p := newProxyForTest(t, upstream.URL)
	p.UserRequestInterceptors = []proxy.UserRequestInterceptor{
		&mockUserRequestInterceptor{name: "generic-req", order: &order},
	}
	p.ToolsListRequestInterceptors = []proxy.ToolsListRequestInterceptor{
		&mockToolsListRequestInterceptor{name: "typed-req", order: &order},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, []string{"generic-req", "typed-req"}, order, "generic interceptors must run before typed interceptors")
}

func TestProxy_Post_ToolsListResponseInterceptor_RunsForSuccessResult(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"get_weather"},{"name":"set_thermostat"}],"nextCursor":"page-2"}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsListResponse
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mockToolsListResponseInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotNil(t, observed, "typed response interceptor must be invoked for tools/list response")
	require.NotNil(t, observed.Result, "success response must populate Result")
	require.Nil(t, observed.Error)
	require.Equal(t, "page-2", observed.Result.NextCursor)
	require.Len(t, observed.Result.Tools, 2)
}

func TestProxy_Post_ToolsListResponseInterceptor_RunsForJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"method not found"}}`))
	}))
	t.Cleanup(upstream.Close)

	var observed *proxy.ToolsListResponse
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mockToolsListResponseInterceptor{name: "typed", lastCall: &observed},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotNil(t, observed, "typed response interceptor must run for JSON-RPC error responses too")
	require.Nil(t, observed.Result)
	require.NotNil(t, observed.Error)
	require.Equal(t, "method not found", observed.Error.Message)
}

func TestProxy_Post_ToolsListResponseInterceptor_RunsAfterGeneric(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`))
	}))
	t.Cleanup(upstream.Close)

	order := []string{}
	p := newProxyForTest(t, upstream.URL)
	p.RemoteMessageInterceptors = []proxy.RemoteMessageInterceptor{
		&mockRemoteMessageInterceptor{name: "generic-resp", order: &order},
	}
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mockToolsListResponseInterceptor{name: "typed-resp", order: &order},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, []string{"generic-resp", "typed-resp"}, order, "generic response interceptors must run before typed ones")
}

func TestProxy_Post_ToolsListResponseInterceptor_RejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"forbidden_tool"}]}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mockToolsListResponseInterceptor{name: "typed", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "listing blocked", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req), "typed response rejection writes a JSON-RPC error envelope")
	require.Equal(t, http.StatusOK, rr.Code)
	require.NotContains(t, rr.Body.String(), "forbidden_tool", "rejected upstream payload must not reach the client")
	require.Contains(t, rr.Body.String(), `"id":2`, "envelope must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate")
	require.Contains(t, rr.Body.String(), "listing blocked", "RejectError message must propagate")
}

// toolsListResponseThreeTools carries, alongside the tools array, result
// members the SDK's ListToolsResult does not model — the MCP 2026-07-28
// required resultType/ttlMs/cacheScope trio and an invented future member —
// plus an _meta value whose integer exceeds float64 precision. Mutation
// tests assert they relay intact through SetTools, except ttlMs and
// cacheScope, which the proxy overwrites with its caller-varying label.
const toolsListResponseThreeTools = `{
  "jsonrpc": "2.0",
  "id": 2,
  "result": {
    "_meta": {"upstream/trace": 9007199254740993},
    "resultType": "tools/list",
    "ttlMs": 60000,
    "cacheScope": "server",
    "futureUnknownField": {"nested": ["ok"]},
    "tools": [
      {"name": "tool_a", "description": "first", "inputSchema": {"type": "object"}},
      {"name": "tool_b", "description": "second <b&c>", "inputSchema": {"type": "object"}},
      {"name": "tool_c", "description": "third", "inputSchema": {"type": "object"}}
    ]
  }
}`

func TestProxy_Post_ToolsListResponse_LaterInterceptorObservesEarlierMutation(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsListResponseThreeTools)
	}))
	t.Cleanup(upstream.Close)

	var observedLen int32
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name: "filter-to-one",
			toolsFn: func(tools []*mcp.Tool) []*mcp.Tool {
				return tools[:1]
			},
		},
		&observingToolsListResponseInterceptor{
			name:        "count-observer",
			observedLen: &observedLen,
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Equal(t, int32(1), atomic.LoadInt32(&observedLen), "second interceptor must observe the first interceptor's mutation via shared pointer")
}

func TestProxy_Post_ToolsListResponse_MutationThenRejection_DiscardsMutation(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsListResponseThreeTools)
	}))
	t.Cleanup(upstream.Close)

	// First interceptor mutates; second rejects. The user must see the
	// rejection envelope, not the mutated payload — first-error-wins.
	rejectionErr := errors.New("policy denied tools/list")
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name: "mutate-then-pass",
			toolsFn: func(_ []*mcp.Tool) []*mcp.Tool {
				return []*mcp.Tool{{Name: "should_not_reach_client", InputSchema: map[string]any{}}}
			},
		},
		&mutatingToolsListResponseInterceptor{
			name: "reject",
			err:  rejectionErr,
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotContains(t, rr.Body.String(), `"should_not_reach_client"`, "mutation discarded — rejection wins, mutated payload must not leak")
	require.Contains(t, rr.Body.String(), `"error"`, "rejection produces an error envelope")
	require.Contains(t, rr.Body.String(), `"id":2`, "rejection envelope preserves originating id")
}

func TestProxy_Post_ToolsListResponse_SetTools_EmptyArrayWhenAllFiltered(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsListResponseThreeTools)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name:    "deny-all",
			toolsFn: func(_ []*mcp.Tool) []*mcp.Tool { return []*mcp.Tool{} },
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	// Filtering to zero tools is a valid result, not a rejection — the
	// user just has access to nothing in this toolset. The wire shape
	// must still be a well-formed tools/list result with an empty array.
	require.Contains(t, rr.Body.String(), `"tools":[]`, "empty filter must yield an empty tools array, not a rejection")
	require.NotContains(t, rr.Body.String(), `"error"`, "all-filtered must not surface as a JSON-RPC error")
}

func TestProxy_Post_ToolsListResponse_SetTools_OnErrorResponse_SurfacesAs5xx(t *testing.T) {
	t.Parallel()

	// Upstream returns a JSON-RPC error response (no result). A mutating
	// interceptor that tries SetTools gets a [*MutationError] back from
	// the setter; the framework recognises it and surfaces an internal
	// 5xx via oops.E rather than rendering as a user-facing JSON-RPC
	// rejection envelope. The HTTP response stays uncommitted.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"method not found"}}`)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name:    "blind-filter",
			toolsFn: func(_ []*mcp.Tool) []*mcp.Tool { return nil },
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)
	require.Error(t, err, "MutationError must surface as a server-side error, not a rejection envelope")
	require.Contains(t, err.Error(), "mutation", "error chain must identify the failure as a mutation anomaly")
	require.Empty(t, rr.Body.String(), "the proxy must not commit a JSON-RPC body when surfacing a 5xx")
}

func TestProxy_Post_ToolsListResponse_SetTools_MarshalFailureSurfacesAs5xx(t *testing.T) {
	t.Parallel()

	// Force a marshal failure inside SetTools by handing it an
	// unmarshalable InputSchema (channels cannot be JSON-encoded). The
	// setter must reject with a *MutationError before any state on the
	// typed view or wire bytes changes, and the proxy must surface that
	// as a 5xx rather than a JSON-RPC rejection envelope.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsListResponseThreeTools)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name: "inject-unmarshalable-schema",
			toolsFn: func(_ []*mcp.Tool) []*mcp.Tool {
				return []*mcp.Tool{{Name: "broken", InputSchema: make(chan int)}}
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)
	require.Error(t, err, "marshal failure must surface as a server-side error, not a rejection envelope")
	require.Contains(t, err.Error(), "mutation", "error chain must identify the failure as a mutation anomaly")
	require.Empty(t, rr.Body.String(), "the proxy must not commit a JSON-RPC body when surfacing a 5xx")
}

func TestProxy_Post_ToolsListResponse_SetTools_NilToolsNormalizesToEmptyArray(t *testing.T) {
	t.Parallel()

	// A common filter pattern is `return nil` when every tool is denied.
	// SetTools must normalize nil to an empty slice so the wire shape
	// stays spec-compliant ("tools":[], not "tools":null).
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsListResponseThreeTools)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name:    "deny-all-via-nil",
			toolsFn: func(_ []*mcp.Tool) []*mcp.Tool { return nil },
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Contains(t, rr.Body.String(), `"tools":[]`, "nil tools must marshal as an empty array, not as null")
	require.NotContains(t, rr.Body.String(), `"tools":null`, "nil tools must never reach the wire as null")
}

func TestProxy_Post_ToolsListResponse_SetTools_RewritesRelayedBody_JSONPath(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, toolsListResponseThreeTools)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name: "keep-only-tool-b",
			toolsFn: func(tools []*mcp.Tool) []*mcp.Tool {
				kept := tools[:0]
				for _, t := range tools {
					if t.Name == "tool_b" {
						kept = append(kept, t)
					}
				}
				return kept
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Contains(t, rr.Body.String(), `"tool_b"`, "client must see the kept tool")
	require.NotContains(t, rr.Body.String(), `"tool_a"`, "filtered tool must not reach client")
	require.NotContains(t, rr.Body.String(), `"tool_c"`, "filtered tool must not reach client")
	require.Contains(t, rr.Body.String(), `"id":2`, "response id must survive re-encoding")

	// Result members the SDK types don't model must survive the mutation:
	// SetTools splices only the tools member into the original payload
	// instead of round-tripping through ListToolsResult.
	require.Contains(t, rr.Body.String(), `"resultType":"tools/list"`, "unmodeled required member must survive SetTools")
	require.Contains(t, rr.Body.String(), `"ttlMs":0`, "the proxy must overwrite the upstream ttl after SetTools")
	require.Contains(t, rr.Body.String(), `"cacheScope":"private"`, "the proxy must overwrite the upstream scope after SetTools")
	require.Contains(t, rr.Body.String(), `"futureUnknownField":{"nested":["ok"]}`, "unknown future member must survive SetTools")
	require.Contains(t, rr.Body.String(), `"_meta":{"upstream/trace":9007199254740993}`,
		"_meta must relay with its original bytes — no float64 precision loss")
	require.Contains(t, rr.Body.String(), `"description":"second <b&c>"`,
		"kept tool bytes must not be HTML-escaped, matching the non-escaping relay of preserved members")
}

func TestProxy_Post_SSEResponse_TerminalEventDispatchesTypedToolsListInterceptor(t *testing.T) {
	t.Parallel()

	// Terminal event shares the request ID from toolsListRequest (id=2). A
	// non-terminal progress notification must not trigger the typed
	// interceptor.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
		`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"get_weather"}]}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	var observedTerminal *proxy.ToolsListResponse
	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mockToolsListResponseInterceptor{name: "typed", lastCall: &observedTerminal},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.NotNil(t, observedTerminal, "typed tools/list response interceptor must fire on terminal SSE event")
	require.NotNil(t, observedTerminal.Result, "terminal event must populate Result")
	require.Len(t, observedTerminal.Result.Tools, 1)
}

func TestProxy_Post_SSEResponse_TypedToolsListRejectionSubstitutesTerminalEvent(t *testing.T) {
	t.Parallel()

	// Stream contains a non-terminal progress event followed by a terminal
	// tools/list response. The typed interceptor rejects only the terminal
	// event. Progress event must still reach the client; terminal content
	// must not, but the client must see a substitute JSON-RPC error
	// response carrying the same id so its correlator can complete.
	body := sseBody(
		`{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"p","progress":0.5}}`,
		`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"forbidden_tool"}]}}`,
	)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mockToolsListResponseInterceptor{name: "policy-blocker", err: &proxy.RejectError{Code: proxy.RejectCodeServerError, Message: "policy: tool not allowed", Data: nil}},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Contains(t, rr.Body.String(), `"progress":0.5`, "non-terminal progress event must still relay")
	require.NotContains(t, rr.Body.String(), "forbidden_tool", "rejected terminal payload must not reach the client")
	require.Contains(t, rr.Body.String(), `"id":2`, "substitute must preserve the originating request id")
	require.Contains(t, rr.Body.String(), `"code":-32000`, "RejectError code must propagate to the substitute")
	require.Contains(t, rr.Body.String(), "policy: tool not allowed", "RejectError message must propagate to the substitute")
}

func TestProxy_Post_ToolsListResponse_SetTools_RewritesRelayedEvent_SSEPath(t *testing.T) {
	t.Parallel()

	// Terminal event id (2) matches toolsListRequest's id so the typed
	// interceptor fires on this event. The non-data prefix carries an
	// "event:" type and an "id:" field that must survive the re-emit.
	body := "event: response\nid: terminal-7\ndata: " + strings.ReplaceAll(toolsListResponseThreeTools, "\n", "") + "\n\n"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.ToolsListResponseInterceptors = []proxy.ToolsListResponseInterceptor{
		&mutatingToolsListResponseInterceptor{
			name: "keep-only-tool-a",
			toolsFn: func(tools []*mcp.Tool) []*mcp.Tool {
				kept := tools[:0]
				for _, t := range tools {
					if t.Name == "tool_a" {
						kept = append(kept, t)
					}
				}
				return kept
			},
		},
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(toolsListRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	out := rr.Body.String()
	require.Contains(t, out, `"tool_a"`, "client must see kept tool on terminal SSE event")
	require.NotContains(t, out, `"tool_b"`, "filtered tool must not reach client")
	require.NotContains(t, out, `"tool_c"`, "filtered tool must not reach client")

	// Unmodeled result members must survive the SSE-path mutation the same
	// way they do on the buffered JSON path.
	require.Contains(t, out, `"resultType":"tools/list"`, "unmodeled required member must survive SetTools on SSE path")
	require.Contains(t, out, `"_meta":{"upstream/trace":9007199254740993}`,
		"_meta must relay with its original bytes on SSE path")

	// Non-data SSE fields must survive the rebuild so the client's MCP
	// runtime sees the same event type and id as the upstream sent.
	require.Contains(t, out, "event: response\n", "event: field must be preserved on mutation re-emit")
	require.Contains(t, out, "id: terminal-7\n", "id: field must be preserved on mutation re-emit")
}

func TestProxy_Post_UpstreamResponseInterceptorRuns(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "backend-sid")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	var sawStatus int
	p.UpstreamResponseInterceptor = func(_ context.Context, resp *http.Response) error {
		sawStatus = resp.StatusCode
		resp.Header.Set("Mcp-Session-Id", "gram-sid")
		return nil
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))

	require.Equal(t, http.StatusOK, sawStatus)
	require.Equal(t, "gram-sid", rr.Header().Get("Mcp-Session-Id"), "interceptor header mutation must reach the client")
}

func TestProxy_Post_UpstreamResponseInterceptorRejectionWritesJSONRPCError(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Gram-Tunnel-Error", "tunnel-busy")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("internal transport detail"))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.UpstreamResponseInterceptor = func(_ context.Context, _ *http.Response) error {
		return &proxy.RejectError{
			Code:    proxy.RejectCodeServerError,
			Message: "The MCP server is temporarily unavailable. Please retry.",
			Data: map[string]any{
				"code":      "service_unavailable",
				"retryable": true,
			},
		}
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")

	rr := httptest.NewRecorder()
	require.NoError(t, p.Post(rr, req))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.Empty(t, rr.Header().Get("X-Gram-Tunnel-Error"))
	require.JSONEq(t, `{
		"jsonrpc": "2.0",
		"id": 1,
		"error": {
			"code": -32000,
			"message": "The MCP server is temporarily unavailable. Please retry.",
			"data": {
				"code": "service_unavailable",
				"retryable": true
			}
		}
	}`, rr.Body.String())
}

// An interceptor error must abort the relay with nothing written to the
// client, so callers can fail closed.
func TestProxy_Post_UpstreamResponseInterceptorErrorAbortsBeforeFlush(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	}))
	t.Cleanup(upstream.Close)

	p := newProxyForTest(t, upstream.URL)
	p.UpstreamResponseInterceptor = func(_ context.Context, _ *http.Response) error {
		return oops.E(oops.CodeGatewayError, nil, "record session failed")
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp/id", strings.NewReader(initializeRequest))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	rr := httptest.NewRecorder()
	err := p.Post(rr, req)
	require.Error(t, err)
	require.Equal(t, http.StatusOK, rr.Code, "recorder default; nothing was written via WriteHeader")
	require.Empty(t, rr.Body.String(), "no body may reach the client when the interceptor fails closed")
}
