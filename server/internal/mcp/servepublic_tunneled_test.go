package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelsessions"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	"github.com/speakeasy-api/gram/tunnel/metrics"
	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// fakeTunnelGateway emulates the tunnel gateway's forward listener fronting a
// customer MCP backend: it enforces exact-target semantics, reports the agent
// session it served, and captures forwarded headers for assertions.
// requestID echoes the JSON-RPC id of a request body, as a real backend does; 1 when it carries none.
func requestID(body string) string {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil || len(req.ID) == 0 {
		return "1"
	}
	return string(req.ID)
}

// requestMethod reads the JSON-RPC method so a tool name or argument that
// mentions another method cannot select the wrong fake response.
func requestMethod(body string) string {
	var req struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		return ""
	}
	return req.Method
}

type fakeTunnelGateway struct {
	toolNames      []string
	t              *testing.T
	agentSessionID string
	// backendSessionID is the Mcp-Session-Id the fake customer backend mints
	// on initialize and requires on session-bearing requests. Empty simulates
	// a sessionless backend.
	backendSessionID string
	// legacy simulates a gateway that predates exact-target support: it never
	// reports the agent session it served.
	legacy bool
	// dead simulates the agent session being gone: every forward answers
	// no-live-session.
	dead bool
	// busy simulates a live gateway that cannot accept another backend request.
	busy bool
	// challenge, when set, is emitted as WWW-Authenticate on every backend
	// response to prove Speakeasy strips it for anonymous callers.
	challenge string
	// claimedInstance, when set, is a backend response header that claims an
	// agent instance. The gateway snapshot is the only trusted source.
	claimedInstance string

	mu       sync.Mutex
	forwards []http.Header
	// forwardBodies holds each forward's request body, index-aligned with
	// forwards, so assertions can target a specific exchange.
	forwardBodies []string
}

func (g *fakeTunnelGateway) lastForward() http.Header {
	g.mu.Lock()
	defer g.mu.Unlock()
	require.NotEmpty(g.t, g.forwards, "expected at least one forwarded request")
	return g.forwards[len(g.forwards)-1]
}

func (g *fakeTunnelGateway) forwardCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.forwards)
}

// forwardFor returns the headers of the most recent forward whose body
// contains substr, failing the test when none matched.
func (g *fakeTunnelGateway) forwardFor(substr string) http.Header {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, v := range slices.Backward(g.forwardBodies) {
		if strings.Contains(v, substr) {
			return g.forwards[i]
		}
	}
	require.Failf(g.t, "no forward matched", "no forwarded request body contains %q", substr)
	return nil
}

func (g *fakeTunnelGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	buf := &bytes.Buffer{}
	_, _ = buf.ReadFrom(r.Body)
	g.mu.Lock()
	g.forwards = append(g.forwards, r.Header.Clone())
	g.forwardBodies = append(g.forwardBodies, buf.String())
	g.mu.Unlock()
	if g.busy {
		w.Header().Set(wire.HeaderTunnelError, wire.TunnelErrorTunnelBusy)
		http.Error(w, "MCP server is temporarily unavailable", http.StatusBadGateway)
		return
	}

	exact := strings.TrimSpace(r.Header.Get(wire.HeaderTunnelAgentSession))
	if g.dead || (exact != "" && exact != g.agentSessionID) {
		w.Header().Set(wire.HeaderTunnelError, wire.TunnelErrorNoLiveSession)
		http.Error(w, "tunnel has no live agent session", http.StatusBadGateway)
		return
	}
	if !g.legacy {
		w.Header().Set(wire.HeaderTunnelAgentSession, g.agentSessionID)
		if g.claimedInstance != "" {
			w.Header().Set("X-Gram-Tunnel-Agent-Instance-Hash", g.claimedInstance)
		}
	}
	if g.challenge != "" {
		w.Header().Set("WWW-Authenticate", g.challenge)
		w.Header().Set("Set-Cookie", "backend=state; Path=/")
		w.Header().Set("Clear-Site-Data", `"cookies"`)
	}

	switch r.Method {
	case http.MethodDelete:
		if g.backendSessionID == "" || r.Header.Get("Mcp-Session-Id") != g.backendSessionID {
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	case http.MethodPost:
		method := requestMethod(buf.String())
		if method == "server/discover" {
			http.Error(w, "method not found", http.StatusNotFound)
			return
		}
		if method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if method == "initialize" {
			if g.backendSessionID != "" {
				w.Header().Set("Mcp-Session-Id", g.backendSessionID)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":`+requestID(buf.String())+`,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"fake-tunnel-backend","version":"1.0.0"}}}`)
			return
		}
		if g.backendSessionID != "" && r.Header.Get("Mcp-Session-Id") != g.backendSessionID {
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		}
		if g.toolNames != nil && method == "tools/list" {
			tools := make([]map[string]any, 0, len(g.toolNames))
			for _, name := range g.toolNames {
				tools = append(tools, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(requestID(buf.String())), "result": map[string]any{"tools": tools}})
			return
		}
		if method == "tools/call" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":`+requestID(buf.String())+`,"result":{"content":[{"type":"text","text":"pong through the tunnel"}],"isError":false}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"jsonrpc":"2.0","id":`+requestID(buf.String())+`,"result":{"tools":[]}}`)
		return
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

type publicTunnelFixture struct {
	issuerID      uuid.UUID
	server        mcpserversrepo.McpServer
	endpointSlug  string
	tunnelID      uuid.UUID
	gateway       *fakeTunnelGateway
	gatewayServer *httptest.Server
}

func newPublicTunnelFixture(t *testing.T, ctx context.Context, ti *testInstance, gateway *fakeTunnelGateway, allowPublic bool) publicTunnelFixture {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	tunneledID, err := uuid.NewV7()
	require.NoError(t, err)
	tunneledServer, err := tunneledmcprepo.New(ti.conn).CreateServer(ctx, tunneledmcprepo.CreateServerParams{
		ID:                 tunneledID,
		ProjectID:          *authCtx.ProjectID,
		Name:               "public-tunnel-" + uuid.NewString()[:8],
		KeyHash:            uuid.NewString(),
		KeyPrefix:          "gram_tunnel_test",
		ResourceIdentifier: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	if allowPublic {
		_, err = tunneledmcprepo.New(ti.conn).UpdateServer(ctx, tunneledmcprepo.UpdateServerParams{
			Name:        conv.ToPGText(tunneledServer.Name),
			AllowPublic: pgtype.Bool{Bool: true, Valid: true},
			ID:          tunneledServer.ID,
			ProjectID:   *authCtx.ProjectID,
		})
		require.NoError(t, err)
	}

	id, err := uuid.NewV7()
	require.NoError(t, err)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, *authCtx.ProjectID)
	mcpServer, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  id,
		ProjectID:           *authCtx.ProjectID,
		Name:                conv.ToPGText("public tunneled mcp server"),
		Slug:                conv.ToPGText("public-tunneled-" + uuid.NewString()[:8]),
		EnvironmentID:       uuid.NullUUID{},
		UserSessionIssuerID: uuid.NullUUID{UUID: issuerID, Valid: true},
		RemoteMcpServerID:   uuid.NullUUID{},
		TunneledMcpServerID: uuid.NullUUID{UUID: tunneledServer.ID, Valid: true},
		ToolsetID:           uuid.NullUUID{},
		Visibility:          "public",
	})
	require.NoError(t, err)

	endpointSlug := "endpoint-" + uuid.NewString()
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:      *authCtx.ProjectID,
		CustomDomainID: uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: mcpServer.ID, Valid: true},
		Slug:           endpointSlug,
	})
	require.NoError(t, err)

	gatewayServer := httptest.NewServer(gateway)
	t.Cleanup(gatewayServer.Close)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, tunneledServer.ID.String(), gatewayServer.URL, time.Hour))

	return publicTunnelFixture{
		issuerID:      issuerID,
		server:        mcpServer,
		endpointSlug:  endpointSlug,
		tunnelID:      tunneledServer.ID,
		gateway:       gateway,
		gatewayServer: gatewayServer,
	}
}

// newTunneledPublicRequest builds a public MCP request for slug the way the
// router would deliver it, so both the direct ServePublic call and the mounted
// error-handling wrapper can serve it.
func newTunneledPublicRequest(slug, method string, body []byte, sessionID string) *http.Request {
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		reader = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, "/mcp/"+slug, reader)
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", slug)
	return req.WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, rctx))
}

func serveTunneledPublicRequest(t *testing.T, ti *testInstance, slug, method string, body []byte, sessionID string) (*httptest.ResponseRecorder, error) {
	t.Helper()

	req := newTunneledPublicRequest(slug, method, body, sessionID)
	w := httptest.NewRecorder()
	if err := ti.service.ServePublic(w, req); err != nil {
		return w, fmt.Errorf("serve public: %w", err)
	}
	return w, nil
}

func initializeTunneledPublicSession(t *testing.T, ti *testInstance, fixture publicTunnelFixture) string {
	t.Helper()

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "initialize response: %s", w.Body.String())
	sid := w.Header().Get("Mcp-Session-Id")
	require.True(t, strings.HasPrefix(sid, "gsid_"), "expected Speakeasy-owned session id, got %q", sid)
	return sid
}

func TestServePublic_Tunneled_AnonymousInitializeMintsGramSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	sid := initializeTunneledPublicSession(t, ti, fixture)
	require.NotEqual(t, "backend-secret-session", sid)

	forwarded := gateway.lastForward()
	require.Empty(t, forwarded.Get("Authorization"), "Speakeasy credentials must never reach the tunnel")
	require.Empty(t, forwarded.Get(wire.HeaderTunnelAgentSession), "initialize must not pin an exact target")
}

func TestServePublic_Tunneled_AnonymousToolCallRecordsTelemetry(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		stateful bool
	}{
		{name: "stateless", stateful: false},
		{name: "stateful", stateful: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1"}
			if tc.stateful {
				gateway.backendSessionID = "backend-session"
			}
			fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)
			sessionID := ""
			if tc.stateful {
				sessionID = initializeTunneledPublicSession(t, ti, fixture)
			}
			w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost,
				[]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ping","arguments":{}}}`), sessionID)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, w.Code)
			require.Contains(t, w.Body.String(), "pong through the tunnel")
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			requireTelemetryRowCount(t, "gram_project_id = ? AND toString(attributes.gram.tunneled_mcp_server.id) = ? AND tool_name = ? AND user_id = ''", 1, authCtx.ProjectID.String(), fixture.tunnelID.String(), "ping")
		})
	}
}

func TestServePublic_Tunneled_BusyGatewayReturnsGenericJSONRPCError(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, challenge: "", busy: true}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, w.Header().Get(wire.HeaderTunnelError))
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
	}`, w.Body.String())
}

func TestServePublic_Tunneled_SessionRequestPinsExactTarget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	sid := initializeTunneledPublicSession(t, ti, fixture)

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())

	forwarded := gateway.lastForward()
	require.Equal(t, "backend-secret-session", forwarded.Get("Mcp-Session-Id"), "backend must see its own session id")
	require.Equal(t, "agent-1", forwarded.Get(wire.HeaderTunnelAgentSession), "session traffic must pin the exact agent session")
	require.NotEmpty(t, forwarded.Get(wire.HeaderTunnelConsumerSession))
}

// Node-based clients send a generic User-Agent, so activity metrics attribute
// the session to the client its initialize reported, on every later request.
func TestServePublic_Tunneled_MetricsAttributeSessionToReportedClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	collector := metrics.New()
	ti.remoteProxyManager.TunnelMetrics = collector
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-session"}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	serve := func(body []byte, sessionID string) *httptest.ResponseRecorder {
		req := newTunneledPublicRequest(fixture.endpointSlug, http.MethodPost, body, sessionID)
		req.Header.Set("User-Agent", "node")
		w := httptest.NewRecorder()
		require.NoError(t, ti.service.ServePublic(w, req))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w
	}
	sid := serve(makeInitializeBodyWithClientInfo(t, "cursor-vscode", "1.0"), "").Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, sid)
	serve([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ping","arguments":{}}}`), sid)

	// Flush publishes from concurrent workers, so the callback must lock.
	var mu sync.Mutex
	families := map[string]string{}
	collector.Flush(t.Context(), func(_ context.Context, s metrics.Snapshot) error {
		if s.Kind == "requests" {
			mu.Lock()
			families[s.Method] = s.ClientFamily
			mu.Unlock()
		}
		return nil
	})
	require.Equal(t, map[string]string{"initialize": "cursor", "tools/call": "cursor"}, families)
}

// Session ids that are not Speakeasy-minted, or valid-shaped but unknown, must
// never be forwarded into the tunnel.
func TestServePublic_Tunneled_UnknownOrMalformedSessionIs404(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	for _, sid := range []string{
		"backend-secret-session",
		"gsid_00000000000000000000000000000000",
	} {
		_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
		require.Error(t, err)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeNotFound, oopsErr.Code, "session %q must 404", sid)
	}
	require.Zero(t, gateway.forwardCount(), "unknown sessions must not reach the tunnel")
}

// An offline tunnel (no live route) means the user's tunnel client is not
// running. It clears on its own, so it surfaces as a retryable 503 rather than
// a 404 clients read as a lost session. The public message must stay generic:
// tunnel internals are not exposed to callers.
func TestServePublic_Tunneled_OfflineTunnelIsRetryable(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	require.NoError(t, ti.tunnelRoutes.Delete(ctx, fixture.tunnelID.String()))

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnavailable, oopsErr.Code)
	require.NotEmpty(t, w.Header().Get("Retry-After"))
	require.Equal(t, "1", w.Header().Get(constants.HeaderProxiedResponse), "the customer's tunnel being down doesn't alert on-call")
	require.NotContains(t, oopsErr.Error(), "tunnel", "public message must not expose tunnel internals")
	require.Contains(t, oopsErr.Error(), "Retry shortly")

	answered := httptest.NewRecorder()
	oops.MCPErrHandle(testenv.NewLogger(t), ti.service.ServePublic).ServeHTTP(answered, newTunneledPublicRequest(fixture.endpointSlug, http.MethodPost, makeInitializeBody(), ""))
	require.Equal(t, http.StatusServiceUnavailable, answered.Code, answered.Body.String())
	require.Zero(t, gateway.forwardCount(), "an offline tunnel has nothing to forward to")
}

// A dead pinned agent session must surface as 404 and drop the mapping so
// the client re-initializes rather than seeing 502s forever.
func TestServePublic_Tunneled_DeadAgentSessionTranslatesTo404(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	sid := initializeTunneledPublicSession(t, ti, fixture)

	gateway.mu.Lock()
	gateway.dead = true
	gateway.mu.Unlock()

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)

	before := gateway.forwardCount()
	_, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.Error(t, err)
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
	require.Equal(t, before, gateway.forwardCount(), "dropped session must not be re-forwarded")
}

func TestServePublic_Tunneled_DeadGatewayDialDropsSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	sid := initializeTunneledPublicSession(t, ti, fixture)
	addr := fixture.gatewayServer.Listener.Addr().String()
	fixture.gatewayServer.Close()

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)

	listener, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	replacementGateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	replacementServer := httptest.NewUnstartedServer(replacementGateway)
	replacementServer.Listener = listener
	replacementServer.Start()
	t.Cleanup(replacementServer.Close)

	_, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.Error(t, err)
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
	require.Zero(t, replacementGateway.forwardCount(), "dropped session must not reach a replacement gateway")
}

// testAgentInstanceHash is the published instance of the agent behind the
// fake gateways in session-move tests.
var testAgentInstanceHash = wire.AgentInstanceHash(strings.Repeat("a1", 32))

// publishAgentSnapshot publishes the connection snapshot a gateway at
// gatewayURL keeps for agentSessionID.
func publishAgentSnapshot(t *testing.T, ctx context.Context, ti *testInstance, tunnelID uuid.UUID, gatewayURL, agentSessionID, instanceHash string) {
	t.Helper()
	require.NoError(t, ti.tunnelRoutes.PublishConnections(ctx, tunnelID.String(), gatewayURL, []route.Connection{{
		GatewaySessionID:  agentSessionID,
		AgentInstanceHash: instanceHash,
		ConnectedAt:       time.Now(),
	}}, time.Hour))
}

// startReplacementGateway publishes a second gateway that serves the tunnel
// through agentSessionID on behalf of the agent with instanceHash.
func startReplacementGateway(t *testing.T, ctx context.Context, ti *testInstance, fixture publicTunnelFixture, agentSessionID, instanceHash string) (*fakeTunnelGateway, string) {
	t.Helper()

	gateway := &fakeTunnelGateway{t: t, agentSessionID: agentSessionID, backendSessionID: fixture.gateway.backendSessionID}
	server := httptest.NewServer(gateway)
	t.Cleanup(server.Close)
	require.NoError(t, ti.tunnelRoutes.Publish(ctx, fixture.tunnelID.String(), server.URL, time.Hour))
	publishAgentSnapshot(t, ctx, ti, fixture.tunnelID, server.URL, agentSessionID, instanceHash)
	return gateway, server.URL
}

// newMovingSessionFixture initializes a session through an agent whose
// gateway published its instance.
func newMovingSessionFixture(t *testing.T, ctx context.Context, ti *testInstance) (publicTunnelFixture, string) {
	t.Helper()
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session"}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)
	publishAgentSnapshot(t, ctx, ti, fixture.tunnelID, fixture.gatewayServer.URL, "agent-1", testAgentInstanceHash)
	return fixture, initializeTunneledPublicSession(t, ti, fixture)
}

func requireSessionMoving(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeUnavailable, oopsErr.Code, "a session waiting for its agent is retryable")
}

// A gateway restart moves the agent to another gateway; its backend session
// lives in the customer's MCP server, so the pinned session follows it.
func TestServePublic_Tunneled_SessionFollowsAgentToAnotherGateway(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	fixture, sid := newMovingSessionFixture(t, ctx, ti)

	replacement, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-2", testAgentInstanceHash)
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))
	before := fixture.gateway.forwardCount()

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())
	forwarded := replacement.lastForward()
	require.Equal(t, "agent-2", forwarded.Get(wire.HeaderTunnelAgentSession))
	require.Equal(t, "backend-secret-session", forwarded.Get("Mcp-Session-Id"))
	require.Equal(t, before, fixture.gateway.forwardCount())

	// The move is stored: later requests go straight to the new session.
	require.NoError(t, ti.tunnelRoutes.DeleteConnections(ctx, fixture.tunnelID.String()))
	w, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())
	require.Equal(t, 2, replacement.forwardCount())
}

// Agents of one tunnel reconnect at slightly different times, so a session
// whose agent has not reappeared yet is kept and answered with a retry.
func TestServePublic_Tunneled_SessionWaitsForItsAgentToReappear(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	fixture, sid := newMovingSessionFixture(t, ctx, ti)

	// Another agent of the tunnel moved first and the old route is gone.
	otherAgent, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-other", wire.AgentInstanceHash(strings.Repeat("b2", 32)))
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	requireSessionMoving(t, err)
	_, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	requireSessionMoving(t, err)
	require.Zero(t, otherAgent.forwardCount(), "another agent's backend does not know the session")

	replacement, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-2", testAgentInstanceHash)
	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())
	require.Equal(t, "agent-2", replacement.lastForward().Get(wire.HeaderTunnelAgentSession))
}

// Once the wait runs out the session ends, as it did before sessions could move.
func TestServePublic_Tunneled_SessionEndsWhenItsAgentDoesNotReappear(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	fixture, sid := newMovingSessionFixture(t, ctx, ti)
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))
	_, _ = startReplacementGateway(t, ctx, ti, fixture, "agent-other", wire.AgentInstanceHash(strings.Repeat("b2", 32)))

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	requireSessionMoving(t, err)

	// Backdate the start of the wait past the grace period.
	client, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	store := tunnelsessions.NewStore(client, time.Hour, 100)
	tunnelID, serverID := fixture.tunnelID.String(), fixture.server.ID.String()
	waiting, err := store.Resolve(ctx, tunnelID, serverID, sid, false)
	require.NoError(t, err)
	require.NotZero(t, waiting.UnroutedSinceMs)
	expired := *waiting
	expired.UnroutedSinceMs = time.Now().Add(-time.Hour).UnixMilli()
	require.NoError(t, store.Repin(ctx, tunnelID, serverID, sid, *waiting, expired))

	_, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	requireNotFoundOops(t, err)
	_, err = store.Resolve(ctx, tunnelID, serverID, sid, false)
	require.ErrorIs(t, err, tunnelsessions.ErrNotFound)
}

// The gateway can serve an initialize before it publishes the agent's
// snapshot; the instance is filled in once it appears.
func TestServePublic_Tunneled_SessionLearnsAgentInstancePublishedLate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session"}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)
	sid := initializeTunneledPublicSession(t, ti, fixture)

	publishAgentSnapshot(t, ctx, ti, fixture.tunnelID, fixture.gatewayServer.URL, "agent-1", testAgentInstanceHash)
	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())

	// The old gateway's snapshot is gone by the time the session moves.
	require.NoError(t, ti.tunnelRoutes.DeleteConnectionOwner(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))
	replacement, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-2", testAgentInstanceHash)
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))

	w, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())
	require.Equal(t, "agent-2", replacement.lastForward().Get(wire.HeaderTunnelAgentSession))
}

// A session whose instance is still pending reads it from the old gateway's
// snapshot when it moves.
func TestServePublic_Tunneled_SessionLearnsAgentInstanceWhileMoving(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session"}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)
	sid := initializeTunneledPublicSession(t, ti, fixture)

	publishAgentSnapshot(t, ctx, ti, fixture.tunnelID, fixture.gatewayServer.URL, "agent-1", testAgentInstanceHash)
	replacement, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-2", testAgentInstanceHash)
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "tools/list response: %s", w.Body.String())
	require.Equal(t, "agent-2", replacement.lastForward().Get(wire.HeaderTunnelAgentSession))
}

// Agents that report no instance keep the old behavior.
func TestServePublic_Tunneled_SessionWithoutAgentInstanceDoesNotMove(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session"}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)
	sid := initializeTunneledPublicSession(t, ti, fixture)

	replacement, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-2", "")
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	requireNotFoundOops(t, err)
	require.Zero(t, replacement.forwardCount())
}

// The backend controls part of the response, so an instance it claims is
// never recorded; only the gateway's snapshot counts.
func TestServePublic_Tunneled_SessionIgnoresInstanceClaimedByBackend(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", claimedInstance: testAgentInstanceHash}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)
	sid := initializeTunneledPublicSession(t, ti, fixture)

	replacement, _ := startReplacementGateway(t, ctx, ti, fixture, "agent-2", testAgentInstanceHash)
	require.NoError(t, ti.tunnelRoutes.Unpublish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL))

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	requireNotFoundOops(t, err)
	require.Zero(t, replacement.forwardCount())
}

func TestServePublic_Tunneled_DeleteTerminatesSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	sid := initializeTunneledPublicSession(t, ti, fixture)

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodDelete, nil, sid)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "backend-secret-session", gateway.lastForward().Get("Mcp-Session-Id"))

	_, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), sid)
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

// A backend that returns no Mcp-Session-Id is sessionless per the MCP spec;
// Speakeasy must not synthesize a session header the backend did not produce.
func TestServePublic_Tunneled_SessionlessBackendGetsNoSyntheticSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, w.Header().Get("Mcp-Session-Id"))

	w, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeToolsListBody(), "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
}

// A gateway that does not report the agent session it served cannot support
// exact-target pinning; a session-bearing initialize must fail closed rather
// than mint an untrackable session.
func TestServePublic_Tunneled_LegacyGatewayFailsClosed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: true, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	// A gateway that cannot pin the session is a Speakeasy-side availability
	// failure (503), not an upstream fault.
	require.Equal(t, oops.CodeUnavailable, oopsErr.Code)
}

// A WWW-Authenticate challenge from the customer's backend must never reach
// an anonymous caller — this endpoint has no authorization server to direct
// them to.
func TestServePublic_Tunneled_StripsBackendChallenge(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: `Bearer resource_metadata="http://internal.example/.well-known"`}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
	require.Empty(t, w.Header().Get("WWW-Authenticate"))
	require.Empty(t, w.Header().Get("Set-Cookie"), "backend cookies must not reach the Speakeasy origin")
	require.Empty(t, w.Header().Get("Clear-Site-Data"), "backend must not wipe state on the Speakeasy origin")
	require.Empty(t, w.Header().Get(wire.HeaderTunnelAgentSession), "internal tunnel headers must not leak")
}

func TestServePublic_Tunneled_LiveSessionCapRejectsInitialize(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithTunnelPublicConfig(t, &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     1,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		MaxRequestLifetime: 0,
	})
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	initializeTunneledPublicSession(t, ti, fixture)
	forwardsAfterFirst := gateway.forwardCount()

	// Admission runs pre-proxy, so a capacity rejection is a real HTTP 429
	// with Retry-After — not a JSON-RPC 200 envelope — and never reaches the
	// backend.
	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeRateLimitExceeded, oopsErr.Code)
	require.Equal(t, forwardsAfterFirst, gateway.forwardCount(), "capacity rejection must not reach the backend")
}

// The OAuth discovery and grant surface must not exist for anonymous public
// tunneled endpoints even though the issuer column is populated.
func TestServePublic_Tunneled_OAuthSurfaceIs404(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	logger := ti.logger
	resolved, err := ti.service.ResolveMCPEndpointAndServer(ctx, logger, fixture.endpointSlug)
	mcpEndpoint, mcpServer := resolved.Endpoint, resolved.Server
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp/"+fixture.endpointSlug, nil)
	w := httptest.NewRecorder()
	err = ti.service.ServeWellKnownProtectedResourceForServer(w, req, logger, mcpEndpoint, mcpServer, "mcp")
	requireNotFoundOops(t, err)

	req = httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server/mcp/"+fixture.endpointSlug, nil)
	w = httptest.NewRecorder()
	err = ti.service.ServeWellKnownAuthorizationServerForServer(w, req, logger, mcpEndpoint, mcpServer, "mcp")
	requireNotFoundOops(t, err)

	_, err = ti.service.LoadResolvedMcpEndpointBySlug(ctx, logger, fixture.endpointSlug, "mcp")
	requireNotFoundOops(t, err)
}

func requireNotFoundOops(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

// Consent alone must not open anything: a private tunneled server still
// requires authentication even when the source has allow_public set.
func TestServePublic_Tunneled_PrivateVisibilityUnaffected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	tunneledID, err := uuid.NewV7()
	require.NoError(t, err)
	tunneledServer, err := tunneledmcprepo.New(ti.conn).CreateServer(ctx, tunneledmcprepo.CreateServerParams{
		ID:                 tunneledID,
		ProjectID:          *authCtx.ProjectID,
		Name:               "private-tunnel-" + uuid.NewString()[:8],
		KeyHash:            uuid.NewString(),
		KeyPrefix:          "gram_tunnel_test",
		ResourceIdentifier: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = tunneledmcprepo.New(ti.conn).UpdateServer(ctx, tunneledmcprepo.UpdateServerParams{
		Name:        conv.ToPGText(tunneledServer.Name),
		AllowPublic: pgtype.Bool{Bool: true, Valid: true},
		ID:          tunneledServer.ID,
		ProjectID:   *authCtx.ProjectID,
	})
	require.NoError(t, err)

	id, err := uuid.NewV7()
	require.NoError(t, err)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, *authCtx.ProjectID)
	mcpServer, err := mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  id,
		ProjectID:           *authCtx.ProjectID,
		Name:                conv.ToPGText("private tunneled mcp server"),
		Slug:                conv.ToPGText("private-tunneled-" + uuid.NewString()[:8]),
		EnvironmentID:       uuid.NullUUID{},
		UserSessionIssuerID: uuid.NullUUID{UUID: issuerID, Valid: true},
		RemoteMcpServerID:   uuid.NullUUID{},
		TunneledMcpServerID: uuid.NullUUID{UUID: tunneledServer.ID, Valid: true},
		ToolsetID:           uuid.NullUUID{},
		Visibility:          "private",
	})
	require.NoError(t, err)

	endpointSlug := "endpoint-" + uuid.NewString()
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:      *authCtx.ProjectID,
		CustomDomainID: uuid.NullUUID{},
		McpServerID:    uuid.NullUUID{UUID: mcpServer.ID, Valid: true},
		Slug:           endpointSlug,
	})
	require.NoError(t, err)

	w, err := serveTunneledPublicRequest(t, ti, endpointSlug, http.MethodPost, makeInitializeBody(), "")
	if err == nil {
		require.Equal(t, http.StatusUnauthorized, w.Code)
	} else {
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeUnauthorized, oopsErr.Code)
	}
}

// The all-request limiter runs before initialize admission, so an exhausted
// per-tunnel bucket is a real HTTP 429 with Retry-After that never reaches the
// backend, and it is counted on mcp.tunnel_public.rejected by endpoint and
// reason.
func TestServePublic_Tunneled_RequestRateLimitRejects(t *testing.T) {
	t.Parallel()

	reader := sdkmetric.NewManualReader()
	ctx, ti := newTestMCPServiceWithTunnelPublicConfigAndCacheWrapper(t, testenv.NewLogger(t), sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 1, Interval: time.Hour, Burst: 1},
		MaxRequestLifetime: 0,
	}, nil)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	// The single token admits the first request.
	initializeTunneledPublicSession(t, ti, fixture)
	forwardsAfterFirst := gateway.forwardCount()

	// Through the mounted error handler the rejection is a real HTTP 429 with
	// Retry-After, not a JSON-RPC 200 envelope.
	w := httptest.NewRecorder()
	oops.ErrHandle(ti.logger, ti.service.ServePublic).ServeHTTP(w, newTunneledPublicRequest(fixture.endpointSlug, http.MethodPost, makeInitializeBody(), ""))
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.NotEmpty(t, w.Header().Get("Retry-After"))
	require.Equal(t, forwardsAfterFirst, gateway.forwardCount(), "rate limit rejection must not reach the backend")

	// The direct call surfaces the typed error the handler mapped.
	_, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeRateLimitExceeded, oopsErr.Code)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &rm))
	var rejected int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "mcp.tunnel_public.rejected" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "mcp.tunnel_public.rejected must be an int64 sum")
			for _, dp := range sum.DataPoints {
				reason, ok := dp.Attributes.Value(attr.TunnelPublicRejectionReasonKey)
				require.True(t, ok)
				require.Equal(t, "request_rate", reason.AsString())
				slug, ok := dp.Attributes.Value(attr.ToolsetMCPSlugKey)
				require.True(t, ok)
				require.Equal(t, fixture.endpointSlug, slug.AsString())
				rejected += dp.Value
			}
		}
	}
	require.Equal(t, int64(2), rejected, "both rejected requests are counted")
}

// A tunnel's stored public limits replace the deployment-wide pair. With the
// deployment default exhausted after a single request, a row that stores
// 1000/s keeps serving; clearing the row (0) returns the tunnel to the
// default limiter, which starts a fresh bucket on the plain tunnel key.
func TestServePublic_Tunneled_StoredRateLimitsOverrideDefaults(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithTunnelPublicConfig(t, &mockIdentityResolver{hasAccessOK: true}, mcp.TunnelPublicConfig{
		SessionTTL:         0,
		LiveSessionCap:     0,
		InitializeRate:     ratelimit.Rate{Tokens: 0, Interval: 0, Burst: 0},
		RequestRate:        ratelimit.Rate{Tokens: 1, Interval: time.Hour, Burst: 1},
		MaxRequestLifetime: 0,
	})
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, true)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	unset := pgtype.Int4{Int32: 0, Valid: false}
	storeLimits := func(requestRate pgtype.Int4) {
		_, err := tunneledmcprepo.New(ti.conn).UpdateServer(ctx, tunneledmcprepo.UpdateServerParams{
			ID:                         fixture.tunnelID,
			ProjectID:                  *authCtx.ProjectID,
			Name:                       pgtype.Text{String: "", Valid: false},
			AllowPublic:                pgtype.Bool{Bool: false, Valid: false},
			ResourceIdentifier:         pgtype.Text{String: "", Valid: false},
			PublicRequestRatePerSecond: requestRate,
			PublicRequestBurst:         unset,
		})
		require.NoError(t, err)
	}
	storeLimits(pgtype.Int4{Int32: 1000, Valid: true})

	for range 3 {
		w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, w.Code)
	}

	storeLimits(pgtype.Int4{Int32: 0, Valid: true})

	w, err := serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.NoError(t, err, "the default bucket is fresh: its single token admits one request")
	require.Equal(t, http.StatusOK, w.Code)

	_, err = serveTunneledPublicRequest(t, ti, fixture.endpointSlug, http.MethodPost, makeInitializeBody(), "")
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeRateLimitExceeded, oopsErr.Code)
}

// The authenticated path answers a down tunnel the same way, and a session
// started before the outage keeps working once the tunnel is back.
func TestServePublic_Tunneled_AuthenticatedOfflineTunnelKeepsTheSession(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	gateway := &fakeTunnelGateway{t: t, agentSessionID: "agent-1", backendSessionID: "backend-secret-session", legacy: false, dead: false, busy: false, challenge: ""}
	fixture := newPublicTunnelFixture(t, ctx, ti, gateway, false)
	_, err := mcpserversrepo.New(ti.conn).UpdateMCPServer(ctx, mcpserversrepo.UpdateMCPServerParams{
		ID: fixture.server.ID, ProjectID: fixture.server.ProjectID,
		Name: fixture.server.Name, Slug: fixture.server.Slug,
		TunneledMcpServerID: fixture.server.TunneledMcpServerID, Visibility: mcpservers.VisibilityPrivate,
	})
	require.NoError(t, err)
	subject := createTestUser(t, ctx, ti, "offline-tunnel-user-"+uuid.NewString())
	bearer := mintMetaIssuerBearer(t, ti, fixture.endpointSlug, fixture.issuerID, subject)

	post := func(body []byte, sessionID string) *httptest.ResponseRecorder {
		req := newTunneledPublicRequest(fixture.endpointSlug, http.MethodPost, body, sessionID)
		req.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		oops.MCPErrHandle(testenv.NewLogger(t), ti.service.ServePublic).ServeHTTP(w, req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, chi.RouteContext(req.Context()))))
		return w
	}
	initialized := post(makeInitializeBody(), "")
	require.Equal(t, http.StatusOK, initialized.Code, initialized.Body.String())
	sessionID := initialized.Header().Get("Mcp-Session-Id")
	require.NotEmpty(t, sessionID)

	require.NoError(t, ti.tunnelRoutes.Delete(ctx, fixture.tunnelID.String()))
	down := post(makeToolsListBody(), sessionID)
	require.Equal(t, http.StatusServiceUnavailable, down.Code, down.Body.String())
	require.NotEmpty(t, down.Header().Get("Retry-After"))
	require.Equal(t, "1", down.Header().Get(constants.HeaderProxiedResponse))

	require.NoError(t, ti.tunnelRoutes.Publish(ctx, fixture.tunnelID.String(), fixture.gatewayServer.URL, time.Hour))
	up := post(makeToolsListBody(), sessionID)
	require.Equal(t, http.StatusOK, up.Code, up.Body.String())
}

func TestTagTunnelOutage(t *testing.T) {
	t.Parallel()

	down := httptest.NewRecorder()
	mcp.TagTunnelOutage(down, fmt.Errorf("build proxy: %w", mcp.ErrTunnelNoRoute))
	require.NotEmpty(t, down.Header().Get("Retry-After"))
	require.Equal(t, "1", down.Header().Get(constants.HeaderProxiedResponse))

	other := httptest.NewRecorder()
	mcp.TagTunnelOutage(other, errors.New("tunnel route is invalid"))
	require.Empty(t, other.Header().Get("Retry-After"))
	require.Empty(t, other.Header().Get(constants.HeaderProxiedResponse), "a fault on our side stays counted")

	slowStore := httptest.NewRecorder()
	mcp.TagTunnelOutage(slowStore, errors.Join(mcp.ErrTunnelNoRoute, fmt.Errorf("list tunnel routes: %w", tunnelrouting.ErrRouteLookupTimedOut)))
	require.NotEmpty(t, slowStore.Header().Get("Retry-After"), "paced like no live route")
	require.Empty(t, slowStore.Header().Get(constants.HeaderProxiedResponse), "our route store not answering stays counted")
}
