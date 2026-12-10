package e2e

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/agent"
	"github.com/speakeasy-api/gram/tunnel/gateway"
	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestTunnelEndToEnd(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()

	receivedIdentity := make(chan http.Header, 1)
	releaseSlowRequest := make(chan struct{})
	var slowRequest sync.Once
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/mcp/initialize" {
			receivedIdentity <- r.Header.Clone()
		}
		if r.URL.Path == "/mcp/slow" {
			slowRequest.Do(func() {
				select {
				case <-releaseSlowRequest:
				case <-r.Context().Done():
				}
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"echo":"` + r.Method + " " + r.URL.Path + ":" + string(body) + `"}`))
	}))
	defer mcp.Close()

	const tunnelID = "tunnel-1"
	const forwardToken = "forward-token"
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)
	routes := newSnapshotStore()
	keys := gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext})
	gw, err := gateway.New(gateway.Config{AuthzPublicKeys: "", ForwardToken: forwardToken}, keys, routes, logger)
	require.NoError(t, err)
	cleanupGateway(t, gw)

	publicServer := httptest.NewServer(gw.PublicHandler())
	defer publicServer.Close()
	forwardServer := httptest.NewServer(gw.ForwardHandler())
	defer forwardServer.Close()
	gw.SetAdvertiseAddr(forwardServer.Listener.Addr().String())

	wsURL := "ws" + strings.TrimPrefix(publicServer.URL, "http") + "/connect"
	ag, err := agent.New(agent.Config{
		GatewayURL:     wsURL,
		APIKey:         plaintext,
		LocalMCPURL:    mcp.URL,
		ServiceVersion: "0.1.0",
	}, logger)
	require.NoError(t, err)
	go func() { _ = ag.Run(ctx) }()

	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 1 && gw.ActiveSessions() == 1
	})

	req, err := http.NewRequest(http.MethodPost, forwardServer.URL+"/mcp/initialize", strings.NewReader(`{"jsonrpc":"2.0"}`))
	require.NoError(t, err)
	req.Header.Set(wire.HeaderTunnelID, tunnelID)
	req.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Speakeasy-Identity", "signed-assertion-opaque-to-tunnel")
	req.Header.Set("Authorization", "Bearer upstream-oauth")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, string(out), "POST /mcp/initialize")
	require.Contains(t, string(out), `{"jsonrpc":"2.0"}`)
	headers := <-receivedIdentity
	require.Equal(t, "signed-assertion-opaque-to-tunnel", headers.Get("X-Speakeasy-Identity"))
	require.Equal(t, "Bearer upstream-oauth", headers.Get("Authorization"))
	require.Empty(t, headers.Get(wire.HeaderTunnelForwardToken))
	require.Empty(t, headers.Get(wire.HeaderTunnelID))

	errCh := make(chan error, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPost, forwardServer.URL+"/mcp/slow", strings.NewReader(`{"jsonrpc":"2.0"}`))
		if err != nil {
			errCh <- err
			return
		}
		req.Header.Set(wire.HeaderTunnelID, tunnelID)
		req.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)
		req.Header.Set(wire.HeaderTunnelConsumerSession, "consumer-1")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			errCh <- err
			return
		}
		defer resp.Body.Close()
		_, _ = io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			errCh <- fmt.Errorf("unexpected status: %s", resp.Status)
			return
		}
		errCh <- nil
	}()

	requireEventually(t, 5*time.Second, func() bool {
		connections := routes.connections(tunnelID)
		return len(connections) == 1 &&
			connections[0].ActiveSubstreams == 1 &&
			connections[0].ActiveConsumerSessions == 1
	})
	close(releaseSlowRequest)
	require.NoError(t, <-errCh)
	requireEventually(t, 5*time.Second, func() bool {
		connections := routes.connections(tunnelID)
		return len(connections) == 1 &&
			connections[0].ActiveSubstreams == 0 &&
			connections[0].ActiveConsumerSessions == 1
	})

	req2, err := http.NewRequest(http.MethodGet, forwardServer.URL+"/mcp/x", nil)
	require.NoError(t, err)
	req2.Header.Set(wire.HeaderTunnelID, "does-not-exist")
	req2.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)
	resp2, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	require.Equal(t, http.StatusBadGateway, resp2.StatusCode)
	require.Equal(t, "no-live-session", resp2.Header.Get("X-Gram-Tunnel-Error"))
}

func TestTunnelRouteSurvivesCurrentGatewayDisconnect(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()

	const tunnelID = "tunnel-shared-route"
	const forwardToken = "forward-token"
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)

	routes := route.NewRouteTable()
	keys := gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext})

	type peer struct {
		label       string
		gateway     *gateway.Gateway
		forwardAddr string
		cancelAgent context.CancelFunc
	}

	startPeer := func(label string) peer {
		mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(label + ":" + r.URL.Path))
		}))
		t.Cleanup(mcp.Close)

		gw, err := gateway.New(gateway.Config{AuthzPublicKeys: "", ForwardToken: forwardToken}, keys, routes, logger)
		require.NoError(t, err)
		cleanupGateway(t, gw)

		publicServer := httptest.NewServer(gw.PublicHandler())
		t.Cleanup(publicServer.Close)
		forwardServer := httptest.NewServer(gw.ForwardHandler())
		t.Cleanup(forwardServer.Close)
		gw.SetAdvertiseAddr(forwardServer.Listener.Addr().String())

		ag, err := agent.New(agent.Config{
			GatewayURL:     "ws" + strings.TrimPrefix(publicServer.URL, "http") + "/connect",
			APIKey:         plaintext,
			LocalMCPURL:    mcp.URL,
			ServiceVersion: "0.1.0",
			MaxBackoff:     200 * time.Millisecond,
		}, logger)
		require.NoError(t, err)

		agentCtx, cancelAgent := context.WithCancel(ctx)
		t.Cleanup(cancelAgent)
		go func() { _ = ag.Run(agentCtx) }()

		return peer{
			label:       label,
			gateway:     gw,
			forwardAddr: forwardServer.Listener.Addr().String(),
			cancelAgent: cancelAgent,
		}
	}

	peerA := startPeer("gateway-a")
	peerB := startPeer("gateway-b")

	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 2 && peerA.gateway.ActiveSessions() == 1 && peerB.gateway.ActiveSessions() == 1
	})

	peerA.cancelAgent()
	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 1 &&
			candidates[0] == peerB.forwardAddr &&
			peerA.gateway.ActiveSessions() == 0 &&
			peerB.gateway.ActiveSessions() == 1
	})

	status, body := forwardThroughRoute(t, ctx, routes, tunnelID, forwardToken, "/mcp/after-owner-disconnect")
	require.Equal(t, http.StatusOK, status)
	require.Contains(t, body, peerB.label+":/mcp/after-owner-disconnect")
}

// TestTunnelGatewayShutdownKeepsTunnelRoutable drains the gateway an agent is
// connected to, as a rollout does, while traffic keeps flowing. The agent must
// move to the sibling gateway before the draining one withdraws its route.
func TestTunnelGatewayShutdownKeepsTunnelRoutable(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()

	const tunnelID = "tunnel-rollout"
	const forwardToken = "forward-token"
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)
	routes := route.NewRouteTable()
	keys := gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext})

	releaseSlow := make(chan struct{})
	var releaseOnce sync.Once
	slowStarted := make(chan struct{})
	var slowOnce sync.Once
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp/slow" {
			slowOnce.Do(func() { close(slowStarted) })
			<-releaseSlow
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(mcp.Close)
	// Cleanups run last-in first-out: release the slow handler before mcp.Close waits on it.
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseSlow) }) })

	type node struct {
		gateway *gateway.Gateway
		public  *httptest.Server
		forward *httptest.Server
	}
	startNode := func() node {
		gw, err := gateway.New(gateway.Config{AuthzPublicKeys: "", ForwardToken: forwardToken}, keys, routes, logger)
		require.NoError(t, err)
		cleanupGateway(t, gw)
		public := httptest.NewServer(gw.PublicHandler())
		t.Cleanup(public.Close)
		forward := httptest.NewServer(gw.ForwardHandler())
		t.Cleanup(forward.Close)
		gw.SetAdvertiseAddr(forward.Listener.Addr().String())
		return node{gateway: gw, public: public, forward: forward}
	}
	draining, sibling := startNode(), startNode()

	// Like a Service, the balancer stops sending connects to a gateway once its
	// health check fails.
	healthy := func(n node) bool {
		response, err := http.Get(n.public.URL + "/healthz")
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}
	proxyTo := func(n node) *httputil.ReverseProxy {
		target, err := url.Parse(n.public.URL)
		require.NoError(t, err)
		return httputil.NewSingleHostReverseProxy(target)
	}
	toDraining, toSibling := proxyTo(draining), proxyTo(sibling)
	balancer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy(draining) {
			toDraining.ServeHTTP(w, r)
			return
		}
		toSibling.ServeHTTP(w, r)
	}))
	t.Cleanup(balancer.Close)

	ag, err := agent.New(agent.Config{
		GatewayURL:     "ws" + strings.TrimPrefix(balancer.URL, "http") + "/connect",
		APIKey:         plaintext,
		LocalMCPURL:    mcp.URL,
		ServiceVersion: "0.1.0",
		MaxBackoff:     200 * time.Millisecond,
	}, logger)
	require.NoError(t, err)
	agentCtx, cancelAgent := context.WithCancel(ctx)
	t.Cleanup(cancelAgent)
	go func() { _ = ag.Run(agentCtx) }()

	drainingAddr := draining.forward.Listener.Addr().String()
	siblingAddr := sibling.forward.Listener.Addr().String()
	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 1 && candidates[0] == drainingAddr
	})

	// One forward is in flight on the draining gateway when shutdown starts.
	slowDone := make(chan int, 1)
	go func() {
		status, _ := forwardOnce(ctx, "http://"+drainingAddr, tunnelID, forwardToken, "/mcp/slow")
		slowDone <- status
	}()
	requireEventually(t, 5*time.Second, func() bool {
		select {
		case <-slowStarted:
			return true
		default:
			return false
		}
	})

	// Steady traffic resolves the route per request, as the MCP service does.
	var mu sync.Mutex
	var failures []string
	succeeded := 0
	stopTraffic := make(chan struct{})
	trafficDone := make(chan struct{})
	var stopOnce sync.Once
	stopAndJoinTraffic := func() {
		stopOnce.Do(func() { close(stopTraffic) })
		<-trafficDone
	}
	// A failed assertion must not leave the generator running past the test.
	t.Cleanup(stopAndJoinTraffic)
	go func() {
		defer close(trafficDone)
		pace := time.NewTicker(2 * time.Millisecond)
		defer pace.Stop()
		for i := 0; ; i++ {
			select {
			case <-stopTraffic:
				return
			case <-ctx.Done():
				return
			case <-pace.C:
			}
			candidates, err := routes.Candidates(ctx, tunnelID)
			failure := ""
			switch {
			case err != nil:
				failure = err.Error()
			case len(candidates) == 0:
				failure = "no live route"
			default:
				status, err := forwardOnce(ctx, "http://"+candidates[i%len(candidates)], tunnelID, forwardToken, "/mcp/ping")
				if err != nil {
					failure = err.Error()
				} else if status != http.StatusOK {
					failure = fmt.Sprintf("status %d", status)
				}
			}
			mu.Lock()
			if failure != "" {
				failures = append(failures, failure)
			} else {
				succeeded++
			}
			mu.Unlock()
		}
	}()

	shutdownCtx, cancelShutdown := context.WithTimeout(ctx, 10*time.Second)
	defer cancelShutdown()
	shutdownDone := make(chan struct{})
	go func() {
		draining.gateway.Shutdown(shutdownCtx, draining.forward.Config, draining.public.Config)
		close(shutdownDone)
	}()
	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 1 && candidates[0] == siblingAddr
	})
	releaseOnce.Do(func() { close(releaseSlow) })
	require.Equal(t, http.StatusOK, <-slowDone, "the in-flight forward finishes on the draining gateway")
	requireEventually(t, 10*time.Second, func() bool {
		select {
		case <-shutdownDone:
			return true
		default:
			return false
		}
	})
	// Keep traffic going until it has run through the sibling for a while.
	mu.Lock()
	succeededAtShutdown := succeeded
	mu.Unlock()
	requireEventually(t, 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return succeeded >= succeededAtShutdown+20
	})
	stopAndJoinTraffic()

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, failures, "traffic failed during the drain")
	require.Positive(t, succeeded)
	require.Equal(t, 0, draining.gateway.ActiveSessions())
	require.Equal(t, 1, sibling.gateway.ActiveSessions())
}

func forwardOnce(ctx context.Context, baseURL, tunnelID, forwardToken, path string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set(wire.HeaderTunnelID, tunnelID)
	req.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func TestTunnelConsumerSessionSticksToAgent(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()

	const tunnelID = "tunnel-consumer-sticky"
	const forwardToken = "forward-token"
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)

	routes := route.NewRouteTable()
	keys := gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext})
	gw, err := gateway.New(gateway.Config{AuthzPublicKeys: "", ForwardToken: forwardToken}, keys, routes, logger)
	require.NoError(t, err)
	cleanupGateway(t, gw)

	publicServer := httptest.NewServer(gw.PublicHandler())
	t.Cleanup(publicServer.Close)
	forwardServer := httptest.NewServer(gw.ForwardHandler())
	t.Cleanup(forwardServer.Close)
	gw.SetAdvertiseAddr(forwardServer.Listener.Addr().String())

	startAgent := func(label string) {
		mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(label + ":" + r.URL.Path))
		}))
		t.Cleanup(mcp.Close)

		ag, err := agent.New(agent.Config{
			GatewayURL:     "ws" + strings.TrimPrefix(publicServer.URL, "http") + "/connect",
			APIKey:         plaintext,
			LocalMCPURL:    mcp.URL,
			ServiceVersion: "0.1.0",
			MaxBackoff:     200 * time.Millisecond,
		}, logger)
		require.NoError(t, err)
		go func() { _ = ag.Run(ctx) }()
	}
	startAgent("agent-a")
	startAgent("agent-b")

	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 1 && gw.ActiveSessions() == 2
	})

	first := forwardToGateway(t, ctx, forwardServer.URL, tunnelID, forwardToken, "auth:stable-client", "/mcp/initialize")
	second := forwardToGateway(t, ctx, forwardServer.URL, tunnelID, forwardToken, "auth:stable-client", "/mcp/tools/list")

	require.Equal(t, responseAgentLabel(first), responseAgentLabel(second))
}

func TestTunnelRevoke(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()

	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mcp.Close()

	const tunnelID = "tunnel-revoke"
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)
	routes := route.NewRouteTable()
	gw, err := gateway.New(gateway.Config{AuthzPublicKeys: "", ForwardToken: "forward-token"}, gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext}), routes, logger)
	require.NoError(t, err)
	cleanupGateway(t, gw)
	publicServer := httptest.NewServer(gw.PublicHandler())
	defer publicServer.Close()
	forwardServer := httptest.NewServer(gw.ForwardHandler())
	defer forwardServer.Close()
	gw.SetAdvertiseAddr(forwardServer.Listener.Addr().String())

	ag, err := agent.New(agent.Config{
		GatewayURL:     "ws" + strings.TrimPrefix(publicServer.URL, "http") + "/connect",
		APIKey:         plaintext,
		LocalMCPURL:    mcp.URL,
		ServiceVersion: "0.1.0",
		MaxBackoff:     200 * time.Millisecond,
	}, logger)
	require.NoError(t, err)
	go func() { _ = ag.Run(ctx) }()

	requireEventually(t, 5*time.Second, func() bool { return gw.ActiveSessions() == 1 })

	killed := gw.RevokeTunnel(ctx, tunnelID)
	require.Equal(t, 1, killed)

	candidates, err := routes.Candidates(ctx, tunnelID)
	require.NoError(t, err)
	require.Empty(t, candidates)
}

func TestTunnelRevokeDeletesAllGatewayOwners(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()
	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(mcp.Close)

	const (
		tunnelID     = "tunnel-revoke-multi-owner"
		forwardToken = "forward-token"
	)
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)
	routes := newSnapshotStore()
	keys := gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext})

	startGateway := func() (*gateway.Gateway, context.CancelFunc) {
		gw, err := gateway.New(gateway.Config{AuthzPublicKeys: "", ForwardToken: forwardToken}, keys, routes, logger)
		require.NoError(t, err)
		publicServer := httptest.NewServer(gw.PublicHandler())
		t.Cleanup(publicServer.Close)
		forwardServer := httptest.NewServer(gw.ForwardHandler())
		t.Cleanup(forwardServer.Close)
		gw.SetAdvertiseAddr(forwardServer.Listener.Addr().String())
		cleanupGateway(t, gw)

		ag, err := agent.New(agent.Config{
			GatewayURL:     "ws" + strings.TrimPrefix(publicServer.URL, "http") + "/connect",
			APIKey:         plaintext,
			LocalMCPURL:    mcp.URL,
			ServiceVersion: "0.1.0",
			MaxBackoff:     200 * time.Millisecond,
		}, logger)
		require.NoError(t, err)
		agentCtx, stopAgent := context.WithCancel(ctx)
		t.Cleanup(stopAgent)
		go func() { _ = ag.Run(agentCtx) }()
		return gw, stopAgent
	}

	first, _ := startGateway()
	second, stopSecond := startGateway()
	requireEventually(t, 5*time.Second, func() bool {
		candidates, _ := routes.Candidates(ctx, tunnelID)
		return len(candidates) == 2 && first.ActiveSessions() == 1 && second.ActiveSessions() == 1 &&
			len(routes.connections(tunnelID)) == 2
	})

	require.Equal(t, 1, first.RevokeTunnel(ctx, tunnelID))
	stopSecond()
	requireEventually(t, 5*time.Second, func() bool { return second.ActiveSessions() == 0 })
	second.Drain(ctx)
	candidates, err := routes.Candidates(ctx, tunnelID)
	require.NoError(t, err)
	require.Empty(t, candidates)
	require.Empty(t, routes.connections(tunnelID))
}

func forwardThroughRoute(t *testing.T, ctx context.Context, routes route.Store, tunnelID, forwardToken, path string) (int, string) {
	t.Helper()

	candidates, err := routes.Candidates(ctx, tunnelID)
	require.NoError(t, err)
	require.NotEmpty(t, candidates, "expected a live route for tunnel %q", tunnelID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+candidates[0]+path, nil)
	require.NoError(t, err)
	req.Header.Set(wire.HeaderTunnelID, tunnelID)
	req.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp.StatusCode, string(body)
}

func forwardToGateway(t *testing.T, ctx context.Context, forwardURL, tunnelID, forwardToken, consumerSession, path string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, forwardURL+path, nil)
	require.NoError(t, err)
	req.Header.Set(wire.HeaderTunnelID, tunnelID)
	req.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)
	req.Header.Set(wire.HeaderTunnelConsumerSession, consumerSession)

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return string(body)
}

func responseAgentLabel(body string) string {
	label, _, _ := strings.Cut(body, ":")
	return label
}

func requireEventually(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, d, 20*time.Millisecond)
}

func cleanupGateway(t *testing.T, gw *gateway.Gateway) {
	t.Helper()
	t.Cleanup(func() {
		drainCtx, cancelDrain := context.WithTimeout(context.Background(), 5*time.Second)
		gw.Drain(drainCtx)
		cancelDrain()
		closeSessionsCtx, cancelCloseSessions := context.WithTimeout(context.Background(), 5*time.Second)
		gw.CloseSessions(closeSessionsCtx)
		cancelCloseSessions()
	})
}

type snapshotStore struct {
	*route.RouteTable

	mu        sync.Mutex
	snapshots map[string]map[string][]route.Connection
}

func newSnapshotStore() *snapshotStore {
	return &snapshotStore{
		RouteTable: route.NewRouteTable(),
		mu:         sync.Mutex{},
		snapshots:  make(map[string]map[string][]route.Connection),
	}
}

func (s *snapshotStore) PublishConnections(_ context.Context, tunnelID, owner string, connections []route.Connection, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	copied := make([]route.Connection, len(connections))
	copy(copied, connections)
	if s.snapshots[tunnelID] == nil {
		s.snapshots[tunnelID] = make(map[string][]route.Connection)
	}
	s.snapshots[tunnelID][owner] = copied
	return nil
}

func (s *snapshotStore) Connections(_ context.Context, tunnelID string) ([]route.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	connections := s.copyConnectionsLocked(tunnelID)
	return connections, nil
}

func (s *snapshotStore) DeleteConnectionOwner(_ context.Context, tunnelID, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.snapshots[tunnelID], owner)
	if len(s.snapshots[tunnelID]) == 0 {
		delete(s.snapshots, tunnelID)
	}
	return nil
}

func (s *snapshotStore) DeleteConnections(_ context.Context, tunnelID string) error {
	s.mu.Lock()
	delete(s.snapshots, tunnelID)
	s.mu.Unlock()
	return nil
}

func (s *snapshotStore) connections(tunnelID string) []route.Connection {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.copyConnectionsLocked(tunnelID)
}

func (s *snapshotStore) copyConnectionsLocked(tunnelID string) []route.Connection {
	count := 0
	for _, ownerConnections := range s.snapshots[tunnelID] {
		count += len(ownerConnections)
	}
	copied := make([]route.Connection, 0, count)
	for _, ownerConnections := range s.snapshots[tunnelID] {
		copied = append(copied, ownerConnections...)
	}
	return copied
}

var _ route.Store = (*snapshotStore)(nil)
var _ route.ConnectionSnapshotStore = (*snapshotStore)(nil)

func TestTunnelGatewayShedsConnectsAtSessionCap(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := t.Context()

	mcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer mcp.Close()

	const tunnelID = "tunnel-cap"
	plaintext, _, err := wire.NewKey()
	require.NoError(t, err)
	routes := newSnapshotStore()
	gw, err := gateway.New(
		gateway.Config{AuthzPublicKeys: "", ForwardToken: "forward-token", MaxSessions: 1},
		gateway.NewStaticKeyStore(map[string]string{tunnelID: plaintext}),
		routes,
		logger,
	)
	require.NoError(t, err)
	cleanupGateway(t, gw)

	publicServer := httptest.NewServer(gw.PublicHandler())
	defer publicServer.Close()
	forwardServer := httptest.NewServer(gw.ForwardHandler())
	defer forwardServer.Close()
	gw.SetAdvertiseAddr(forwardServer.Listener.Addr().String())

	wsURL := "ws" + strings.TrimPrefix(publicServer.URL, "http") + "/connect"
	ag, err := agent.New(agent.Config{
		GatewayURL:     wsURL,
		APIKey:         plaintext,
		LocalMCPURL:    mcp.URL,
		ServiceVersion: "0.1.0",
	}, logger)
	require.NoError(t, err)
	go func() { _ = ag.Run(ctx) }()

	requireEventually(t, 5*time.Second, func() bool { return gw.ActiveSessions() == 1 })

	// At the cap, connects shed with 503 before key lookup runs.
	resp, err := http.Get(publicServer.URL + "/connect")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)

	// The live session keeps forwarding while new connects shed.
	req, err := http.NewRequest(http.MethodPost, forwardServer.URL+"/mcp", strings.NewReader(`{}`))
	require.NoError(t, err)
	req.Header.Set(wire.HeaderTunnelID, tunnelID)
	req.Header.Set(wire.HeaderTunnelForwardToken, "forward-token")
	forwardResp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer forwardResp.Body.Close()
	require.Equal(t, http.StatusOK, forwardResp.StatusCode)
}
