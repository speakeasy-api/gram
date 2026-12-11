// Package agent reverse-proxies a pinned local MCP server over one outbound yamux/WebSocket tunnel.
package agent

import (
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/speakeasy-api/gram/tunnel/wire"
)

// Agent lifecycle timing. Values here interact: keep yamux keepalive under the
// gateway's session/idle timeouts, and keep the stable-session threshold above
// the max backoff so flapping connections never reset to the minimum delay.
const (
	// defaultMinBackoff is the initial reconnect delay after a failed or short-lived session.
	defaultMinBackoff = 500 * time.Millisecond
	// defaultMaxBackoff caps exponential reconnect backoff.
	defaultMaxBackoff = 30 * time.Second
	// stableSessionThreshold resets backoff to the minimum once a session survives this long.
	stableSessionThreshold = 30 * time.Second
	// gatewayDialTimeout bounds the websocket dial and handshake to the gateway.
	gatewayDialTimeout = 15 * time.Second
	// yamuxKeepAliveInterval paces tunnel liveness pings; must stay under gateway idle timeouts.
	yamuxKeepAliveInterval = 15 * time.Second
	// substreamReadHeaderTimeout bounds header reads on gateway-opened substreams.
	substreamReadHeaderTimeout = 30 * time.Second
	// shutdownTimeout bounds graceful HTTP shutdown when the run context is cancelled.
	shutdownTimeout = 10 * time.Second
)

// maxHelloFrameBytes bounds the control hello read; hello carries small JSON metadata, never MCP payloads.
const maxHelloFrameBytes = 4 << 10

type Config struct {
	GatewayURL string
	APIKey     string
	// LocalMCPURL is pinned at startup; the gateway cannot redirect agent traffic.
	LocalMCPURL        string
	ServiceVersion     string
	Metadata           map[string]string
	MinBackoff         time.Duration
	MaxBackoff         time.Duration
	DisableDiagnostics bool
}

type Agent struct {
	cfg         Config
	target      *url.URL
	handler     http.Handler
	logger      *slog.Logger
	diagnostics *diagnostics
	// instanceID stays the same across this process's sessions, so a pinned
	// MCP session can follow the agent to a new gateway.
	instanceID string
}

func New(cfg Config, logger *slog.Logger) (*Agent, error) {
	if strings.TrimSpace(cfg.ServiceVersion) == "" {
		return nil, errors.New("tunnel service version is required")
	}
	gatewayURL, err := normalizeGatewayURL(cfg.GatewayURL)
	if err != nil {
		return nil, err
	}
	cfg.GatewayURL = gatewayURL
	target, err := url.Parse(cfg.LocalMCPURL)
	if err != nil {
		return nil, err
	}
	if cfg.MinBackoff <= 0 {
		cfg.MinBackoff = defaultMinBackoff
	}
	if cfg.MaxBackoff <= 0 {
		cfg.MaxBackoff = defaultMaxBackoff
	}

	instanceID, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("generate tunnel agent instance id: %w", err)
	}
	a := &Agent{cfg: cfg, target: target, logger: logger, diagnostics: newDiagnostics(), instanceID: instanceID}
	a.handler = a.buildHandler(target)
	return a, nil
}

// errHandedOff ends connectSession early: a draining gateway asked for a
// replacement session while the current one finishes its in-flight requests.
var errHandedOff = errors.New("tunnel gateway requested a handoff")

func (a *Agent) Run(ctx context.Context) error {
	backoff := a.cfg.MinBackoff
	var handingOff sync.WaitGroup
	defer handingOff.Wait()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		start := time.Now()
		err := a.connectSession(ctx, &handingOff)
		if errors.Is(err, errHandedOff) {
			a.logger.InfoContext(ctx, "tunnel agent handing off to a new gateway session")
			backoff = a.cfg.MinBackoff
			continue
		}
		if err != nil && ctx.Err() == nil {
			a.logger.WarnContext(ctx, "tunnel agent session ended", slog.Any("error", err))
		}
		// Reset backoff after a stable session; quick failures continue backing off.
		if time.Since(start) > stableSessionThreshold {
			backoff = a.cfg.MinBackoff
		}
		wait := fullJitter(backoff)
		a.logger.InfoContext(ctx, "tunnel agent reconnecting", slog.Duration("in", wait))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		backoff = min(backoff*2, a.cfg.MaxBackoff)
	}
}

// errCrossOriginRedirect stops a connect that the gateway redirects elsewhere:
// Go copies custom headers, including the agent's tokens, across redirects.
var errCrossOriginRedirect = errors.New("tunnel gateway redirected to another origin")

var gatewayHTTPClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
			return errCrossOriginRedirect
		}
		if len(via) >= 10 {
			return errors.New("tunnel gateway redirected too many times")
		}
		return nil
	},
}

func randomToken() (string, error) {
	token := make([]byte, 32)
	if _, err := crand.Read(token); err != nil {
		return "", err
	}
	return hex.EncodeToString(token), nil
}

// connectSession dials and serves one session. When the gateway requests a
// handoff it returns errHandedOff at once and leaves the session serving in
// the background, tracked by handingOff, until the gateway closes it.
func (a *Agent) connectSession(ctx context.Context, handingOff *sync.WaitGroup) error {
	header := http.Header{}
	handoffToken, err := randomToken()
	if err != nil {
		return fmt.Errorf("generate tunnel handoff token: %w", err)
	}
	header.Set(wire.HeaderHandoffToken, handoffToken)
	header.Set(wire.HeaderAgentInstance, a.instanceID)
	controlToken := ""
	if a.cfg.DisableDiagnostics {
		// Announce the opt-out so the gateway reports diagnostics as disabled
		// instead of treating this agent as one that predates diagnostics.
		header.Set(wire.HeaderCapabilities, wire.DiagnosticsDisabledCapability+","+wire.HandoffCapability)
	} else {
		controlToken, err = randomToken()
		if err != nil {
			return fmt.Errorf("generate tunnel control token: %w", err)
		}
		header.Set(wire.HeaderCapabilities, wire.DiagnosticsCapability+","+wire.HandoffCapability)
		header.Set(wire.HeaderControlToken, controlToken)
		header.Set(wire.HeaderTargetDisplay, wire.TargetDisplay(a.cfg.LocalMCPURL))
	}
	header.Set("Authorization", "Bearer "+a.cfg.APIKey)
	header.Set(wire.HeaderAgentVersion, wire.AgentVersion)
	header.Set(wire.HeaderTunnelServiceVersion, strings.TrimSpace(a.cfg.ServiceVersion))
	if len(a.cfg.Metadata) > 0 {
		metadata, err := json.Marshal(a.cfg.Metadata)
		if err != nil {
			return err
		}
		if len(metadata) > wire.MaxServiceMetadataBytes {
			return fmt.Errorf("tunnel metadata exceeds %d bytes serialized JSON", wire.MaxServiceMetadataBytes)
		}
		header.Set(wire.HeaderTunnelServiceMetadata, string(metadata))
	}

	dialCtx, cancelDial := context.WithTimeout(ctx, gatewayDialTimeout)
	ws, resp, err := websocket.Dial(dialCtx, a.cfg.GatewayURL, &websocket.DialOptions{
		HTTPClient: gatewayHTTPClient,
		HTTPHeader: header,
	})
	cancelDial()
	if err != nil {
		if resp != nil {
			return &dialError{status: resp.StatusCode, err: err}
		}
		return err
	}
	a.logger.InfoContext(ctx, "tunnel agent connected", slog.String("gateway", a.cfg.GatewayURL))

	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	ycfg := yamux.DefaultConfig()
	ycfg.EnableKeepAlive = true
	ycfg.KeepAliveInterval = yamuxKeepAliveInterval
	// Disable yamux stderr logging; reconnect storms otherwise serialize on noisy writes.
	ycfg.LogOutput = io.Discard
	// Agent is the yamux server because the gateway opens per-request substreams.
	session, err := yamux.Server(conn, ycfg)
	if err != nil {
		_ = conn.Close()
		return err
	}

	// Diagnostics stop at handoff so only the replacement session's runner probes.
	diagnosticsCtx, cancelDiagnostics := context.WithCancel(ctx)
	handoff := make(chan struct{})
	var requestHandoff sync.Once
	handler := a.handler
	if controlToken != "" {
		a.diagnostics.mu.Lock()
		a.diagnostics.lastPoll = time.Time{}
		a.diagnostics.mu.Unlock()
		go a.diagnostics.run(diagnosticsCtx, a.target)
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == wire.ControlStatusPath {
				if r.Method != http.MethodGet || !wire.ConstantTimeEqual(r.Header.Get(wire.HeaderControlToken), controlToken) {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				_ = json.NewEncoder(w).Encode(a.diagnostics.snapshot())
				return
			}
			a.handler.ServeHTTP(w, r)
		})
	}
	sessionHandler := handler
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.ControlHandoffPath {
			sessionHandler.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost || !wire.ConstantTimeEqual(r.Header.Get(wire.HeaderHandoffToken), handoffToken) {
			http.NotFound(w, r)
			return
		}
		requestHandoff.Do(func() { close(handoff) })
		w.WriteHeader(http.StatusAccepted)
	})
	// Each yamux substream carries one HTTP exchange.
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: substreamReadHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	served := make(chan error, 1)
	go func() {
		served <- srv.Serve(session)
	}()
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			_ = srv.Shutdown(shutdownCtx)
			_ = session.Close()
		case <-session.CloseChan():
		}
	}()
	finish := func(err error) error {
		cancelDiagnostics()
		_ = session.Close()
		_ = conn.Close()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}

	select {
	case err := <-served:
		return finish(err)
	case <-handoff:
	}
	cancelDiagnostics()
	handingOff.Go(func() {
		if err := finish(<-served); err != nil && ctx.Err() == nil {
			a.logger.InfoContext(ctx, "tunnel agent handed-off session ended", slog.Any("error", err))
		}
	})
	return errHandedOff
}

func normalizeGatewayURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if u.Hostname() == "" {
		return "", errors.New("TUNNEL_GATEWAY_URL must include a host")
	}
	switch u.Scheme {
	case "wss":
		return u.String(), nil
	case "https":
		u.Scheme = "wss"
		return u.String(), nil
	case "ws":
		if isLocalGatewayHost(u.Hostname()) {
			return u.String(), nil
		}
		return "", errors.New("TUNNEL_GATEWAY_URL must use wss:// unless it targets localhost or host.docker.internal")
	default:
		return "", errors.New("TUNNEL_GATEWAY_URL must use wss:// or https://")
	}
}

func isLocalGatewayHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "localhost", "host.docker.internal":
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (a *Agent) buildHandler(target *url.URL) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(target)
	if !a.cfg.DisableDiagnostics {
		proxy.Transport = observedTransport{base: http.DefaultTransport, diagnostics: a.diagnostics}
	}
	proxy.FlushInterval = -1 // stream SSE immediately
	baseDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		req.Header.Del(wire.HeaderControlToken)
		req.Header.Del(wire.HeaderCapabilities)
		req.Header.Del(wire.HeaderTargetDisplay)
		originalPath := req.URL.Path
		originalRawPath := req.URL.RawPath
		originalRawQuery := req.URL.RawQuery
		originalForceQuery := req.URL.ForceQuery
		baseDirector(req)
		req.Host = target.Host
		if target.Path != "" && (originalPath == "" || originalPath == "/") {
			req.URL.Path = target.Path
			req.URL.RawPath = target.RawPath
		} else {
			req.URL.Path = originalPath
			req.URL.RawPath = originalRawPath
			// The inbound path wins over the pinned one, but the pinned
			// query does not lose with it: TUNNEL_LOCAL_MCP_URL may carry
			// credentials the local origin authenticates every request by,
			// and a tunneled OAuth call arrives on the issuer's own path.
			// Merged the way httputil's director merges it, target first.
			req.URL.RawQuery = mergeRawQuery(target.RawQuery, originalRawQuery)
			req.URL.ForceQuery = originalForceQuery
		}
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		a.logger.Warn("tunnel agent upstream error", slog.Any("error", err))
		w.WriteHeader(http.StatusBadGateway)
	}

	// Control paths terminate on the agent; all other requests hit the pinned MCP upstream.
	mux := http.NewServeMux()
	// ControlHandoffPath terminates in connectSession, which owns the session.
	mux.HandleFunc(wire.ControlHelloPath, func(w http.ResponseWriter, r *http.Request) {
		var hello wire.HelloFrame
		_ = json.NewDecoder(io.LimitReader(r.Body, maxHelloFrameBytes)).Decode(&hello)
		a.logger.Info("tunnel hello received",
			slog.String("tunnel_id", hello.TunnelID), slog.String("session_id", hello.SessionID))
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, wire.ControlPathPrefix) {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	return mux
}

// mergeRawQuery combines the query pinned on the proxy target with the one the
// inbound request carried, matching httputil.NewSingleHostReverseProxy's own
// director: the target's parameters come first, and either side may be empty.
func mergeRawQuery(targetRawQuery, inboundRawQuery string) string {
	switch {
	case targetRawQuery == "":
		return inboundRawQuery
	case inboundRawQuery == "":
		return targetRawQuery
	default:
		return targetRawQuery + "&" + inboundRawQuery
	}
}

func fullJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d)) + 1)
}

type dialError struct {
	status int
	err    error
}

func (e *dialError) Error() string {
	return "tunnel dial rejected: status " + http.StatusText(e.status) + ": " + e.err.Error()
}
