package agent

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestAgentPreservesPinnedRootTargetPath(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	agent, err := New(Config{
		GatewayURL:     "wss://example.test/connect",
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    upstream.URL + "/mcp?api_key=x",
		ServiceVersion: "1.0.0",
		Metadata:       map[string]string{},
		MinBackoff:     0,
		MaxBackoff:     0,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/?tenant=y", nil)
	agent.handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/mcp", gotPath)
	require.Equal(t, "api_key=x&tenant=y", gotQuery)
}

func TestAgentPreservesNonRootInboundPathAndQuery(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	agent, err := New(Config{
		GatewayURL:     "wss://example.test/connect",
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    upstream.URL + "/mcp",
		ServiceVersion: "1.0.0",
		Metadata:       map[string]string{},
		MinBackoff:     0,
		MaxBackoff:     0,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token?tenant=x", nil)
	agent.handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/oauth/token", gotPath)
	require.Equal(t, "tenant=x", gotQuery)
	require.NotEqual(t, "/mcp/oauth/token", gotPath)
}

func TestAgentKeepsPinnedTargetQueryOnNonRootInboundPath(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	agent, err := New(Config{
		GatewayURL:     "wss://example.test/connect",
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    upstream.URL + "/mcp?api_key=x",
		ServiceVersion: "1.0.0",
		Metadata:       map[string]string{},
		MinBackoff:     0,
		MaxBackoff:     0,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token?tenant=y", nil)
	agent.handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/oauth/token", gotPath)
	require.Equal(t, "api_key=x&tenant=y", gotQuery,
		"a tunneled OAuth call must keep the credentials pinned in TUNNEL_LOCAL_MCP_URL")
}

func TestAgentKeepsPinnedTargetQueryWhenInboundHasNone(t *testing.T) {
	t.Parallel()

	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	agent, err := New(Config{
		GatewayURL:     "wss://example.test/connect",
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    upstream.URL + "/mcp?api_key=x",
		ServiceVersion: "1.0.0",
		Metadata:       map[string]string{},
		MinBackoff:     0,
		MaxBackoff:     0,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", nil)
	agent.handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "api_key=x", gotQuery)
}

func TestAgentPreservesNonRootInboundRawPath(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotRawPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotRawPath = r.URL.RawPath
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	agent, err := New(Config{
		GatewayURL:     "wss://example.test/connect",
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    upstream.URL + "/mcp",
		ServiceVersion: "1.0.0",
		Metadata:       map[string]string{},
		MinBackoff:     0,
		MaxBackoff:     0,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/oauth/%74oken", nil)
	agent.handler.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "/oauth/token", gotPath)
	require.Equal(t, "/oauth/%74oken", gotRawPath)
}

func TestNormalizeGatewayURLRejectsInsecureNonLocalHosts(t *testing.T) {
	t.Parallel()

	_, err := normalizeGatewayURL("ws://example.test/connect")
	require.Error(t, err)
}

func TestNormalizeGatewayURLAllowsLocalInsecureHosts(t *testing.T) {
	t.Parallel()

	got, err := normalizeGatewayURL("ws://127.0.0.1:8090/connect")
	require.NoError(t, err)
	require.Equal(t, "ws://127.0.0.1:8090/connect", got)
}

func TestNormalizeGatewayURLConvertsHTTPS(t *testing.T) {
	t.Parallel()

	got, err := normalizeGatewayURL("https://tunnel.example.test/connect")
	require.NoError(t, err)
	require.Equal(t, "wss://tunnel.example.test/connect", got)
}

func TestNormalizeGatewayURLRejectsMissingHost(t *testing.T) {
	t.Parallel()

	_, err := normalizeGatewayURL("wss:///connect")
	require.Error(t, err)
}

func TestNormalizeGatewayURLRejectsEmptyHostname(t *testing.T) {
	t.Parallel()

	_, err := normalizeGatewayURL("wss://:443/connect")
	require.Error(t, err)
}

// connectHeaders runs one connect attempt against a gateway that rejects the
// WebSocket upgrade and returns the headers the agent announced.
func connectHeaders(t *testing.T, cfg Config) http.Header {
	t.Helper()

	received := make(chan http.Header, 1)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(gateway.Close)

	cfg.GatewayURL = "ws" + strings.TrimPrefix(gateway.URL, "http") + "/connect"
	agent, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	var rejected *dialError
	var handingOff sync.WaitGroup
	require.ErrorAs(t, agent.connectSession(t.Context(), &handingOff), &rejected)
	return <-received
}

func TestAgentAnnouncesDiagnosticsWithHostOnlyTarget(t *testing.T) {
	t.Parallel()

	header := connectHeaders(t, Config{
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    "https://user:pass@mcp.internal:8443/mcp/secret-token?api_key=private#fragment",
		ServiceVersion: "1.0.0",
	})

	capabilities := header.Get(wire.HeaderCapabilities)
	require.Equal(t, wire.DiagnosticsCapability+","+wire.HandoffCapability, capabilities)
	require.True(t, wire.SupportsHandoff(capabilities, header.Get(wire.HeaderHandoffToken)))
	require.True(t, wire.SupportsDiagnostics(capabilities, header.Get(wire.HeaderControlToken)))
	require.False(t, wire.DiagnosticsDisabled(capabilities))
	require.Equal(t, "https://mcp.internal:8443", header.Get(wire.HeaderTargetDisplay))
}

func TestAgentWithDiagnosticsTurnedOffAnnouncesIt(t *testing.T) {
	t.Parallel()

	header := connectHeaders(t, Config{
		APIKey:             "gram_tunnel_test",
		LocalMCPURL:        "https://mcp.internal:8443/mcp/secret-token",
		ServiceVersion:     "1.0.0",
		DisableDiagnostics: true,
	})

	capabilities := header.Get(wire.HeaderCapabilities)
	require.Equal(t, wire.DiagnosticsDisabledCapability+","+wire.HandoffCapability, capabilities)
	require.True(t, wire.SupportsHandoff(capabilities, header.Get(wire.HeaderHandoffToken)))
	require.True(t, wire.DiagnosticsDisabled(capabilities))
	require.False(t, wire.SupportsDiagnostics(capabilities, header.Get(wire.HeaderControlToken)))
	require.Empty(t, header.Values(wire.HeaderControlToken), "a turned-off agent serves no control path")
	require.Empty(t, header.Values(wire.HeaderTargetDisplay), "a turned-off agent does not reveal its target")
}

func TestAgentHandsOffOnlyWithItsSessionToken(t *testing.T) {
	t.Parallel()

	type gatewaySession struct {
		session *yamux.Session
		token   string
	}
	sessions := make(chan gatewaySession, 1)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		cfg := yamux.DefaultConfig()
		cfg.LogOutput = io.Discard
		session, err := yamux.Client(websocket.NetConn(context.Background(), ws, websocket.MessageBinary), cfg)
		if err != nil {
			return
		}
		sessions <- gatewaySession{session: session, token: r.Header.Get(wire.HeaderHandoffToken)}
		<-session.CloseChan()
	}))
	t.Cleanup(gateway.Close)

	agent, err := New(Config{
		APIKey:             "gram_tunnel_test",
		LocalMCPURL:        "http://127.0.0.1:1/mcp",
		GatewayURL:         "ws" + strings.TrimPrefix(gateway.URL, "http") + "/connect",
		ServiceVersion:     "1.0.0",
		DisableDiagnostics: true,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	var handingOff sync.WaitGroup
	result := make(chan error, 1)
	go func() { result <- agent.connectSession(t.Context(), &handingOff) }()
	var gw gatewaySession
	select {
	case gw = <-sessions:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "agent did not connect")
	}
	t.Cleanup(func() { _ = gw.session.Close() })
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return gw.session.Open() },
	}}
	handoff := func(token string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://tunnel"+wire.ControlHandoffPath, http.NoBody)
		require.NoError(t, err)
		req.Header.Set(wire.HeaderHandoffToken, token)
		resp, err := client.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	require.Equal(t, http.StatusNotFound, handoff(strings.Repeat("0", 64)))
	require.Equal(t, http.StatusNotFound, handoff(""))
	require.Never(t, func() bool { return len(result) > 0 }, 100*time.Millisecond, 10*time.Millisecond,
		"a request without the session token must not move the agent")

	require.Equal(t, http.StatusAccepted, handoff(gw.token))
	select {
	case err := <-result:
		require.ErrorIs(t, err, errHandedOff)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "agent did not hand off")
	}
	_ = gw.session.Close()
	handingOff.Wait()
}

func TestAgentKeepsItsInstanceAcrossConnects(t *testing.T) {
	t.Parallel()

	received := make(chan string, 2)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Get(wire.HeaderAgentInstance)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(gateway.Close)
	agent, err := New(Config{
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    "http://127.0.0.1:1/mcp",
		GatewayURL:     "ws" + strings.TrimPrefix(gateway.URL, "http") + "/connect",
		ServiceVersion: "1.0.0",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	var handingOff sync.WaitGroup
	require.Error(t, agent.connectSession(t.Context(), &handingOff))
	require.Error(t, agent.connectSession(t.Context(), &handingOff))
	first, second := <-received, <-received
	require.NotEmpty(t, wire.AgentInstanceHash(first))
	require.Equal(t, first, second)

	other, err := New(agent.cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)
	require.NotEqual(t, agent.instanceID, other.instanceID)
}

func TestAgentDoesNotFollowCrossOriginRedirects(t *testing.T) {
	t.Parallel()

	leaked := make(chan http.Header, 1)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked <- r.Header.Clone()
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(elsewhere.Close)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(elsewhere.URL, "127.0.0.1", "localhost", 1)+"/connect", http.StatusFound)
	}))
	t.Cleanup(gateway.Close)
	agent, err := New(Config{
		APIKey:         "gram_tunnel_test",
		LocalMCPURL:    "http://127.0.0.1:1/mcp",
		GatewayURL:     "ws" + strings.TrimPrefix(gateway.URL, "http") + "/connect",
		ServiceVersion: "1.0.0",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	require.NoError(t, err)

	var handingOff sync.WaitGroup
	err = agent.connectSession(t.Context(), &handingOff)
	require.ErrorIs(t, err, errCrossOriginRedirect)
	require.Empty(t, leaked)
}
