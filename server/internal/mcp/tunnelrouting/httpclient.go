package tunnelrouting

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// ErrNoTunnelRoute means no live gateway route exists to carry a tunneled
// request. Tunnel outages are usually customer-side (the agent is down), so
// callers should surface this as an upstream-availability problem rather than
// a platform fault.
var ErrNoTunnelRoute = errors.New("tunnel has no live route")

// routeCleanupError marks a failed cleanup as our store failing, unless the caller's own context ended it.
func routeCleanupError(action string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", action, err)
	}
	return fmt.Errorf("%s: %w: %w", action, ErrRouteStoreUnavailable, err)
}

// ErrRouteStoreUnavailable marks a failure reading our own route store, not the tunnel or its provider.
var ErrRouteStoreUnavailable = errors.New("tunnel route store unavailable")

// ErrTransportConfiguration marks a local forwarding setup failure, not a tenant tunnel outage.
var ErrTransportConfiguration = errors.New("tunnel transport configuration invalid")

// ErrGatewayTransport marks a request that failed on Speakeasy's own hop to a tunnel
// gateway, for any reason other than a gateway that is definitively gone. Nothing the
// gateway, the customer's tunnel or the provider answered says they failed, so it is
// ours, even though the request may have been sent.
var ErrGatewayTransport = errors.New("tunnel gateway transport failed")

// maxForwardAttempts bounds the gateway failover loop for one request. Each
// retried attempt excludes the gateway that refused, so the loop also ends
// when candidates run out.
const maxForwardAttempts = 3

// HTTPClient sends ordinary HTTP requests through an MCP tunnel: it selects a
// live gateway route for the tunnel, rewrites the request onto the gateway
// address, and attaches the forwarding headers. The request URL's scheme and
// host are identity only. The agent preserves the request path and query but
// delivers them to the origin pinned by TUNNEL_LOCAL_MCP_URL. Deployments with
// separate MCP and authorization-server origins therefore need a local reverse
// proxy at that URL to route both services by path.
//
// This is the transport for Speakeasy's back-channel calls to authorization
// servers that sit inside a customer network (token exchange, refresh,
// revocation, dynamic client registration). The MCP serving path has its own
// tunnel transport in the reverse proxy; this one exists for plain
// request/response callers that hold an *http.Request.
type HTTPClient struct {
	routes       route.Store
	forwardToken string
	client       *guardian.HTTPClient
}

// NewHTTPClient builds a tunnel-forwarding HTTP client. gatewayCIDRs are
// allowlisted past the guardian egress policy for the gateway dial only —
// gateway addresses come from the trusted route store but typically live in
// RFC1918 cluster ranges the default policy blocks. Empty means no
// relaxation: forwards to private gateway addresses then fail closed.
func NewHTTPClient(routes route.Store, forwardToken string, policy *guardian.Policy, gatewayCIDRs []string) *HTTPClient {
	options := []guardian.ClientOption{guardian.WithDialTimeout(GatewayDialTimeout)}
	if len(gatewayCIDRs) > 0 {
		options = append(options, guardian.WithAllowedCIDRBlocks(gatewayCIDRs...))
	}
	client := policy.PooledClient(options...)
	// Redirects cannot be followed across a tunnel boundary, and a redirect
	// from a token endpoint must never re-send client credentials to a new
	// location. The 3xx is returned to the caller, which treats any non-2xx
	// as a failed call.
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &HTTPClient{
		routes:       routes,
		forwardToken: forwardToken,
		client:       client,
	}
}

// Do sends req through the tunnel identified by tunnelID.
//
// Failover mirrors the MCP proxy's retry policy: a gateway reporting
// no-live-session has its stale route unpublished and another candidate is
// tried; a gateway at its substream cap (tunnel-busy) keeps its route and
// another candidate is tried. A substream-failed response is returned as-is,
// never replayed — the request may already have reached the backend, and the
// calls this client carries are non-idempotent POSTs.
//
// A gateway that cannot be connected to at all is treated the same way as one
// reporting no-live-session: its route is unpublished and another candidate is
// tried. Connect attempts are bounded by GatewayDialTimeout, so a route left
// behind by a pod that died without unpublishing costs seconds rather than the
// transport's default connect window.
func (c *HTTPClient) Do(req *http.Request, tunnelID string) (*http.Response, error) {
	if c == nil || c.routes == nil {
		return nil, fmt.Errorf("tunnel forwarding is not configured: %w", ErrTransportConfiguration)
	}
	if c.forwardToken == "" {
		return nil, fmt.Errorf("tunnel forward token is not configured: %w", ErrTransportConfiguration)
	}
	ctx := req.Context()

	// Buffered so a failover attempt can replay it. The bodies this client
	// carries are small token-endpoint forms and registration documents,
	// bounded by their callers.
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("buffer tunnel request body: %w", err)
		}
		body = b
	}

	candidates, err := LookupRoutes(ctx, c.routes, tunnelID)
	var lookupErr error
	var gatewayStatus string
	switch {
	case errors.Is(err, ErrRouteLookupTimedOut):
		// Still no route to the caller, but the route store, not the customer's tunnel, failed to answer.
		lookupErr = err
	case err != nil && ctx.Err() != nil:
		return nil, fmt.Errorf("list tunnel routes: %w", err)
	case err != nil:
		return nil, fmt.Errorf("list tunnel routes: %w: %w", ErrRouteStoreUnavailable, err)
	}

	exclude := map[string]struct{}{}
	var unpublishErr error
	var dialErr error
	for range maxForwardAttempts {
		addr, ok := SelectRoute("", candidates, exclude)
		if !ok {
			return nil, WithGatewayStatus(errors.Join(ErrNoTunnelRoute, lookupErr, dialErr, unpublishErr), gatewayStatus)
		}
		gatewayURL, err := GatewayURL(addr)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("build tunnel route URL: %w: %w", ErrTransportConfiguration, err), unpublishErr)
		}
		forward, err := buildForward(req, body, gatewayURL, tunnelID, c.forwardToken)
		if err != nil {
			return nil, errors.Join(ErrTransportConfiguration, err, unpublishErr)
		}

		resp, err := c.client.Do(forward)
		if err != nil {
			// A connect failure means this gateway never saw the request, so
			// another candidate can carry it even though the payload is a
			// non-idempotent POST. The address points at a pod that is gone,
			// so drop it from the store on the way past. Any later failure —
			// the request is on the wire by then — is returned as-is.
			if !isDeadGateway(err) {
				err = fmt.Errorf("%w: %w", ErrGatewayTransport, err)
				// The request may have reached the provider, so an earlier cleanup failure must not mark it as never sent.
				if unpublishErr != nil {
					return nil, fmt.Errorf("forward request via tunnel: %w (earlier route cleanup failed: %s)", err, unpublishErr.Error())
				}
				return nil, fmt.Errorf("forward request via tunnel: %w", err)
			}
			if uerr := c.routes.Unpublish(ctx, tunnelID, addr); uerr != nil {
				unpublishErr = errors.Join(unpublishErr, routeCleanupError("unpublish unreachable tunnel route", uerr))
			}
			exclude[addr] = struct{}{}
			dialErr = errors.Join(dialErr, fmt.Errorf("forward request via tunnel: %w", err))
			continue
		}

		if resp.StatusCode != http.StatusBadGateway {
			return resp, nil
		}
		switch resp.Header.Get(ErrorHeader) {
		case wire.TunnelErrorNoLiveSession:
			drainAndClose(resp)
			if err := c.routes.Unpublish(ctx, tunnelID, addr); err != nil {
				unpublishErr = errors.Join(unpublishErr, routeCleanupError("unpublish stale tunnel route", err))
			}
			exclude[addr] = struct{}{}
		case wire.TunnelErrorTunnelBusy, wire.TunnelErrorActiveCheckFailed:
			// A failed availability check is ours, so it outranks a busy gateway in any route order.
			if gatewayStatus != wire.TunnelErrorActiveCheckFailed {
				gatewayStatus = resp.Header.Get(ErrorHeader)
			}
			drainAndClose(resp)
			exclude[addr] = struct{}{}
		default:
			return resp, nil
		}
	}

	return nil, WithGatewayStatus(errors.Join(
		fmt.Errorf("no tunnel gateway accepted the request after %d attempts: %w", maxForwardAttempts, ErrNoTunnelRoute),
		dialErr,
		unpublishErr,
	), gatewayStatus)
}

// isDeadGateway reports whether err means this gateway is definitively gone:
// the connection was never established, and for a reason that says so about
// the peer rather than about the network on the way to it.
//
// Narrow on purpose. A DNS failure or an egress-policy rejection also surfaces
// as a dial error, and neither says the pod is dead — unpublishing on them
// would drain healthy routes during a resolver blip or whenever the gateway
// CIDR allowlist is misconfigured. guardian.IsDeadPeerDialError covers the
// definitive cases (connect timeout, ECONNREFUSED, EHOSTUNREACH, ENETUNREACH),
// all of which also prove the request was never sent and so may be replayed.
func isDeadGateway(err error) bool {
	return guardian.IsDeadPeerDialError(err)
}

// buildForward clones req onto the gateway address, keeping only the path and
// query of the original URL, and attaches the tunnel forwarding headers.
func buildForward(req *http.Request, body []byte, gatewayURL, tunnelID, forwardToken string) (*http.Request, error) {
	target, err := url.Parse(gatewayURL)
	if err != nil {
		return nil, fmt.Errorf("parse tunnel gateway URL: %w", err)
	}

	u := *req.URL
	u.Scheme = target.Scheme
	u.Host = target.Host
	u.User = nil
	if target.Path != "" && target.Path != "/" {
		u.Path = strings.TrimRight(target.Path, "/") + u.Path
	}

	forward := req.Clone(req.Context())
	forward.URL = &u
	// The original request's host names the (unreachable) upstream endpoint;
	// clearing it makes the client send the gateway's host instead.
	forward.Host = ""
	forward.Body = io.NopCloser(bytes.NewReader(body))
	forward.ContentLength = int64(len(body))
	forward.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(body)), nil
	}
	forward.Header.Set(wire.HeaderTunnelID, tunnelID)
	forward.Header.Set(wire.HeaderTunnelForwardToken, forwardToken)
	forward.Header.Set(wire.HeaderTunnelRequireActive, "1")
	return forward, nil
}

// drainAndClose consumes a response that is about to be retried so its
// connection can return to the pool.
func drainAndClose(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	_ = resp.Body.Close()
}

// gatewayStatusError keeps a gateway refusal after failover exhausted every route.
// Its error text and error matching remain those of the original transport failure.
type gatewayStatusError struct {
	cause  error
	status string
}

func (e *gatewayStatusError) Error() string { return e.cause.Error() }
func (e *gatewayStatusError) Unwrap() error { return e.cause }

// WithGatewayStatus attaches a gateway error status to err, for a failure the gateway's
// response explains but which never became a response, such as an unreadable body.
// An empty status returns err unchanged.
func WithGatewayStatus(err error, status string) error {
	if status == "" {
		return err
	}
	return &gatewayStatusError{cause: err, status: status}
}
