package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/tunnel/wire"
)

// Record requests in the HTTP handlers so require runs on the test goroutine.
type sessionRequests struct {
	mu       sync.Mutex
	requests []sessionRequest
}

type sessionRequest struct {
	HTTPMethod string              `json:"-"`
	Header     http.Header         `json:"-"`
	ID         string              `json:"id"`
	Method     string              `json:"method"`
	Params     mcp.ListToolsParams `json:"params"`
	decodeErr  error
}

func (s *sessionRequests) record(r *http.Request) (sessionRequest, int) {
	var msg sessionRequest
	msg.HTTPMethod = r.Method
	msg.Header = r.Header.Clone()
	msg.decodeErr = json.NewDecoder(r.Body).Decode(&msg)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, msg)
	return msg, len(s.requests)
}

func (s *sessionRequests) received(t *testing.T, count int) []sessionRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Len(t, s.requests, count)
	for _, msg := range s.requests {
		require.NoError(t, msg.decodeErr)
	}
	return s.requests
}

func requireNoRouteRetry(t *testing.T, p *Proxy) {
	t.Helper()
	if p.UpstreamResponseRetryer != nil {
		resp := new(http.Response)
		resp.StatusCode = http.StatusBadGateway
		retry, err := p.UpstreamResponseRetryer(t.Context(), resp)
		require.NoError(t, err)
		require.Nil(t, retry)
	}
}

func TestListSessionTools_UsesExecutionSession(t *testing.T) {
	t.Parallel()
	var requests sessionRequests
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg, number := requests.record(r)
		w.Header().Set(wire.HeaderTunnelAgentSession, "agent-one")
		switch number {
		case 1:
			w.Header().Set(McpSessionIDHeader, "caller")
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[{"name":"one"}],"nextCursor":"more"}}`, msg.ID)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
			_, _ = fmt.Fprintf(w, `data: {"jsonrpc":"2.0","id":%q,"result":{"tools":[{"name":"two"}]}}`+"\n\n", msg.ID)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	p := newTestListingProxy(t, upstream.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	p.HeaderPolicy = HeaderPolicyTunneled
	p.UpstreamResponseRetryer = func(context.Context, *http.Response) (*UpstreamResponseRetry, error) {
		t.Fatal("verification must not retry on another route")
		return nil, nil
	}
	p.AuthorizationOverride = "upstream"
	p.JudgeListingAnswers = true
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil)
	req.Header.Set(McpSessionIDHeader, "caller")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "one")
	req.Header.Set("Mcp-Param-Arg", "value")
	tools, err := p.ListSessionTools(t.Context(), req)
	require.NoError(t, err)
	requireNoRouteRetry(t, p)
	require.ErrorContains(t, p.pinListingAgent(http.Header{}), "identify one tunnel agent")
	header := http.Header{}
	header.Set(wire.HeaderTunnelAgentSession, "another-agent")
	require.ErrorContains(t, p.pinListingAgent(header), "changed tunnel agent")
	require.Len(t, tools, 2)
	require.Equal(t, "one", tools[0].Name)
	require.Equal(t, "two", tools[1].Name)
	require.Equal(t, "tools/call", req.Header.Get("Mcp-Method"))
	pages := requests.received(t, 2)
	for _, msg := range pages {
		require.Equal(t, http.MethodPost, msg.HTTPMethod)
		require.NotEmpty(t, msg.ID)
		require.Equal(t, "tools/list", msg.Method)
		require.Equal(t, "caller", msg.Header.Get(McpSessionIDHeader))
		require.Equal(t, "2025-11-25", msg.Header.Get("MCP-Protocol-Version"))
		require.Equal(t, "tools/list", msg.Header.Get("Mcp-Method"))
		require.Empty(t, msg.Header.Get("Mcp-Name"))
		require.Empty(t, msg.Header.Get("Mcp-Param-Arg"))
		require.Equal(t, "Bearer upstream", msg.Header.Get("Authorization"))
	}
	require.Empty(t, pages[0].Params.Cursor)
	require.Equal(t, "agent-one", pages[1].Header.Get(wire.HeaderTunnelAgentSession))
	require.NotEqual(t, pages[0].ID, pages[1].ID)
	require.Equal(t, "more", pages[1].Params.Cursor)
}

func TestListSessionTools_Stateless(t *testing.T) {
	t.Parallel()
	require.NoError(t, listWithSessionResponse(t, "", "", false))
}

func TestListSessionTools_IgnoresUnsolicitedSession(t *testing.T) {
	t.Parallel()
	require.NoError(t, listWithSessionResponse(t, "", "new", false))
}

func TestListSessionTools_RejectsChangedSession(t *testing.T) {
	t.Parallel()
	require.ErrorContains(t, listWithSessionResponse(t, "caller", "new", false), "changed MCP session")
}

func TestListSessionTools_RejectsWrongID(t *testing.T) {
	t.Parallel()
	require.ErrorContains(t, listWithSessionResponse(t, "caller", "caller", true), "ID mismatch")
}

func listWithSessionResponse(t *testing.T, session, responseSession string, wrongID bool) error {
	t.Helper()
	var requests sessionRequests
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msg, _ := requests.record(r)
		id := msg.ID
		if responseSession != "" {
			w.Header().Set(McpSessionIDHeader, responseSession)
		}
		if wrongID {
			id = "other"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%q,"result":{"tools":[]}}`, id)
	}))
	t.Cleanup(upstream.Close)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", nil)
	if session != "" {
		req.Header.Set(McpSessionIDHeader, session)
	}
	tools, err := newTestListingProxy(t, upstream.URL).ListSessionTools(t.Context(), req)
	require.Empty(t, tools)
	msg := requests.received(t, 1)[0]
	require.Equal(t, "tools/list", msg.Method)
	require.Equal(t, session, msg.Header.Get(McpSessionIDHeader))
	require.Nil(t, msg.Header.Values("MCP-Protocol-Version"))
	return err
}

func TestListSessionToolsRelaysExpiredSession(t *testing.T) {
	t.Parallel()
	var requests sessionRequests
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.record(r)
		http.Error(w, "expired session", http.StatusNotFound)
	}))
	t.Cleanup(upstream.Close)
	p := newTestListingProxy(t, upstream.URL)
	p.Identity.TunneledMCPServerID = "tunnel"
	ctx := t.Context()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", nil)
	req.Header.Set(McpSessionIDHeader, "expired")
	_, err := p.ListSessionTools(ctx, req)
	require.ErrorAs(t, err, new(*UpstreamListingRefusalError))
	msg := requests.received(t, 1)[0]
	require.Equal(t, "tools/list", msg.Header.Get("Mcp-Method"))
	require.Equal(t, "expired", msg.Header.Get(McpSessionIDHeader))
	rec := httptest.NewRecorder()
	var written int64
	require.NoError(t, p.dispatchInterceptorError(ctx, rec, trace.SpanFromContext(ctx), jsonrpc.ID{}, err, &written))
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Empty(t, rec.Body.String())
}
