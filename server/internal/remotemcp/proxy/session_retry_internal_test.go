package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestListSessionToolsTransfersRetryToDispatch(t *testing.T) {
	t.Parallel()
	var requests sessionRequests
	stale := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.record(r)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(stale.Close)
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg, _ := requests.record(r)
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[]}}`, msg.ID)
	}))
	t.Cleanup(live.Close)
	p := newTestListingProxy(t, stale.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.HeaderPolicy = HeaderPolicyTunneled
	p.AuthorizationOverride = "old"
	p.UpstreamResponseRetryer = func(_ context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
		require.Equal(t, http.StatusBadGateway, resp.StatusCode)
		return &UpstreamResponseRetry{RemoteURL: live.URL, Headers: []ConfiguredHeader{{Name: "X-Route", StaticValue: "new"}}, AuthorizationOverride: ""}, nil
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	req.Header.Set(McpSessionIDHeader, "session")
	_, err := p.ListSessionTools(t.Context(), req)
	require.NoError(t, err)
	require.Equal(t, live.URL, p.RemoteURL)
	require.Equal(t, "old", p.AuthorizationOverride)
	requireNoRouteRetry(t, p)
	attempts := requests.received(t, 2)
	require.Equal(t, "Bearer old", attempts[0].Header.Get("Authorization"))
	require.Equal(t, "session", attempts[1].Header.Get(McpSessionIDHeader))
	require.Equal(t, "Bearer old", attempts[1].Header.Get("Authorization"))
	require.Equal(t, "new", attempts[1].Header.Get("X-Route"))
	require.Len(t, p.Headers, 2)
	require.Equal(t, "new", p.Headers[0].StaticValue)
	require.Equal(t, wire.HeaderTunnelAgentSession, p.Headers[1].Name)
	require.Equal(t, "agent", p.Headers[1].StaticValue)
}

func TestListSessionToolsNeverRetriesAfterPin(t *testing.T) {
	t.Parallel()
	var requests sessionRequests
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg, _ := requests.record(r)
		if r.Header.Get(wire.HeaderTunnelAgentSession) == "agent" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[],"nextCursor":"next"}}`, msg.ID)
	}))
	t.Cleanup(gateway.Close)
	p := newTestListingProxy(t, gateway.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.HeaderPolicy = HeaderPolicyTunneled
	p.UpstreamResponseRetryer = func(context.Context, *http.Response) (*UpstreamResponseRetry, error) {
		t.Fatal("must not reroute a pinned page")
		return nil, nil
	}
	_, err := p.ListSessionTools(t.Context(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil))
	require.ErrorContains(t, err, "502")
	require.Empty(t, p.Headers)
	pages := requests.received(t, 2)
	require.Equal(t, "agent", pages[1].Header.Get(wire.HeaderTunnelAgentSession))
}

func TestListSessionToolsRenewsCredentialBeforeDispatch(t *testing.T) {
	t.Parallel()
	var requests sessionRequests
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg, _ := requests.record(r)
		if r.Header.Get("Authorization") == "Bearer old" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		w.Header().Set(wire.HeaderTunnelAgentSession, "agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[{"name":"ping"}]}}`, msg.ID)
	}))
	t.Cleanup(gateway.Close)
	p := newTestListingProxy(t, gateway.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.HeaderPolicy = HeaderPolicyTunneled
	p.AuthorizationOverride = "old"
	p.UpstreamResponseRetryer = func(_ context.Context, resp *http.Response) (*UpstreamResponseRetry, error) {
		require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
		return &UpstreamResponseRetry{RemoteURL: "", Headers: nil, AuthorizationOverride: "fresh"}, nil
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
	_, err := p.ListSessionTools(t.Context(), req)
	require.NoError(t, err)
	_, resp, err := p.forwardRequestWithRetry(t.Context(), req, "tools/call", func() io.Reader {
		return strings.NewReader(`{"jsonrpc":"2.0","id":"call","method":"tools/call","params":{"name":"ping"}}`)
	}, nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)
	attempts := requests.received(t, 3)
	require.Equal(t, "tools/list", attempts[0].Method)
	require.Equal(t, "Bearer old", attempts[0].Header.Get("Authorization"))
	require.Equal(t, "tools/list", attempts[1].Method)
	require.Equal(t, "Bearer fresh", attempts[1].Header.Get("Authorization"))
	require.Equal(t, "tools/call", attempts[2].Method)
	require.Equal(t, "Bearer fresh", attempts[2].Header.Get("Authorization"))
	require.Equal(t, "agent", attempts[2].Header.Get(wire.HeaderTunnelAgentSession))
}
