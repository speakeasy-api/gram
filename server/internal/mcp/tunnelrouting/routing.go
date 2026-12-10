// Package tunnelrouting selects tunnel gateway owners and handles retry policy.
package tunnelrouting

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/mcp/httpheaders"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

const (
	// ErrorHeader is set by the gateway when a tunneled forward fails before the
	// backend MCP response can be relayed. Aliased to the shared wire constant so
	// gateway and gram-server routing agree on the header name.
	ErrorHeader = wire.HeaderTunnelError

	clientAffinityAuthPrefix = "auth"
)

// GatewayDialTimeout bounds only the TCP connect to a gateway. Route store
// entries are advertise addresses of pods that can disappear without
// unpublishing, so a stale route must be detected in about the time a live
// gateway needs to accept a connection, not in the transport's default
// minute-scale window. Every caller that dials a gateway — the MCP proxy and
// the back-channel HTTP client — shares this value so the two paths give up
// on a dead pod at the same point.
const GatewayDialTimeout = 3 * time.Second

// ClientAffinityKeyFromRequest derives the stable affinity key used for both
// gateway-owner selection and local agent-session selection.
func ClientAffinityKeyFromRequest(r *http.Request) string {
	return ClientAffinityKey(httpheaders.AuthorizationOrChatSessionToken(r))
}

// ClientAffinityKey hashes an auth/session token into an affinity key.
func ClientAffinityKey(identityToken string) string {
	if identityToken == "" {
		return ""
	}
	return HashedClientAffinityKey(clientAffinityAuthPrefix, identityToken)
}

// HashedClientAffinityKey hashes a value under a namespace prefix.
func HashedClientAffinityKey(prefix, value string) string {
	sum := sha256.Sum256([]byte(value))
	return prefix + ":" + hex.EncodeToString(sum[:])
}

// Headers builds the forwarding headers for a selected tunnel route.
func Headers(tunnelID, forwardToken, clientAffinityKey string) []proxy.ConfiguredHeader {
	headers := []proxy.ConfiguredHeader{
		{
			IsRequired:             true,
			IsSecret:               false,
			Name:                   wire.HeaderTunnelID,
			StaticValue:            tunnelID,
			ValueFromRequestHeader: "",
		},
	}
	if forwardToken != "" {
		headers = append(headers, proxy.ConfiguredHeader{
			IsRequired:             true,
			IsSecret:               false,
			Name:                   wire.HeaderTunnelForwardToken,
			StaticValue:            forwardToken,
			ValueFromRequestHeader: "",
		})
	}
	if clientAffinityKey != "" {
		headers = append(headers, proxy.ConfiguredHeader{
			IsRequired:             false,
			IsSecret:               false,
			Name:                   wire.HeaderTunnelConsumerSession,
			StaticValue:            clientAffinityKey,
			ValueFromRequestHeader: "",
		})
	}
	return headers
}

// SelectRoute chooses a gateway owner. Stable client keys use rendezvous
// hashing; anonymous requests are intentionally random rather than sticky.
func SelectRoute(clientAffinityKey string, candidates []string, exclude map[string]struct{}) (string, bool) {
	if clientAffinityKey != "" {
		return wire.RendezvousPick(clientAffinityKey, candidates, exclude)
	}

	available := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		if _, skip := exclude[candidate]; skip {
			continue
		}
		available = append(available, candidate)
	}
	if len(available) == 0 {
		return "", false
	}
	index, err := cryptorand.Int(cryptorand.Reader, big.NewInt(int64(len(available))))
	if err != nil {
		return "", false
	}
	return available[index.Int64()], true
}

// GatewayFailureRejection converts a gateway 502 that the retry policy could
// not recover into a transport-neutral JSON-RPC error for POST requests: a
// busy gateway (every session at its substream cap) or a substream that broke
// mid-flight because the agent's tunnel session closed. Both are conditions on
// the customer's side of the tunnel; surfacing them as a bare 502 makes a
// customer outage indistinguishable from a platform fault in 5xx telemetry.
// Only the busy case is marked retryable: a broken substream may have already
// delivered the request to the backend, so replaying it could double-execute.
// GET and DELETE retain their HTTP response semantics; the gateway supplies
// their generic body.
func GatewayFailureRejection(resp *http.Response) *proxy.RejectError {
	if resp == nil ||
		resp.Request == nil ||
		resp.Request.Method != http.MethodPost ||
		resp.StatusCode != http.StatusBadGateway {
		return nil
	}

	switch resp.Header.Get(ErrorHeader) {
	case wire.TunnelErrorTunnelBusy:
		return &proxy.RejectError{
			Code:    proxy.RejectCodeServerError,
			Message: "The MCP server is temporarily unavailable. Please retry.",
			Data: map[string]any{
				"code":      "service_unavailable",
				"retryable": true,
			},
		}
	case wire.TunnelErrorSubstreamFailed:
		return &proxy.RejectError{
			Code:    proxy.RejectCodeServerError,
			Message: "The connection to the MCP server was interrupted before it responded. The request may have already run.",
			Data: map[string]any{
				"code":      "upstream_disconnected",
				"retryable": false,
			},
		}
	default:
		return nil
	}
}

// FailureHappened says what a tunnel error status means. Empty means the tunnel forwarded the answer,
// so a 502 without a status came from the server behind it, unless our own route store or hop to the
// gateway failed.
func FailureHappened(tunnelError string, causes ...error) (mcpconnectionattempts.Code, bool) {
	var none mcpconnectionattempts.Code
	if tunnelError == "" {
		for _, err := range causes {
			if status, ok := errors.AsType[*gatewayStatusError](err); ok {
				tunnelError = status.status
				break
			}
		}
	}
	switch tunnelError {
	case "":
		for _, err := range causes {
			if errors.Is(err, ErrGatewayTransport) || errors.Is(err, ErrRouteLookupTimedOut) {
				return mcpconnectionattempts.CodeInternalError, true
			}
		}
		return none, false
	case wire.TunnelErrorTunnelBusy:
		return mcpconnectionattempts.CodeTunnelAtCapacity, true
	case wire.TunnelErrorRouteStoreUnavailable, wire.TunnelErrorRouteLookupFailed, wire.TunnelErrorInvalidRoute, wire.TunnelErrorActiveCheckFailed, wire.TunnelErrorForwardRejected:
		return mcpconnectionattempts.CodeInternalError, true
	default:
		return mcpconnectionattempts.CodeTunnelUnavailable, true
	}
}

// Retryer returns the tunnel-specific proxy retry policy.
func Retryer(routes route.Store, tunnelID, selectedAddr, clientAffinityKey, forwardToken string) proxy.UpstreamResponseRetryer {
	return func(ctx context.Context, resp *http.Response) (*proxy.UpstreamResponseRetry, error) {
		if resp == nil || resp.StatusCode != http.StatusBadGateway {
			return nil, nil
		}

		tunnelErr := resp.Header.Get(ErrorHeader)
		var unpublishErr error
		switch tunnelErr {
		case wire.TunnelErrorNoLiveSession:
			if selectedAddr != "" {
				if err := routes.Unpublish(ctx, tunnelID, selectedAddr); err != nil {
					unpublishErr = fmt.Errorf("unpublish stale tunnel route: %w", err)
				}
			}
		case wire.TunnelErrorTunnelBusy:
			// The gateway is healthy but at its substream cap: keep its route
			// published and try another candidate. The request never entered
			// a substream, so replay is safe for any method.
		case wire.TunnelErrorSubstreamFailed:
			// substream-failed can fire after the request body reached the
			// backend (the substream died awaiting response headers), so the
			// call may have executed. Replaying a POST would double-execute
			// non-idempotent tools/call requests — only retry methods that
			// are safe to re-issue. no-live-session (above) is always safe:
			// the gateway never opened a substream, so the request cannot
			// have reached the backend.
			if resp.Request == nil || (resp.Request.Method != http.MethodGet && resp.Request.Method != http.MethodDelete) {
				return nil, nil
			}
		default:
			return nil, nil
		}

		candidates, err := routes.Candidates(ctx, tunnelID)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("list tunnel retry routes: %w", err), unpublishErr)
		}
		exclude := map[string]struct{}{selectedAddr: {}}
		if tunnelErr == wire.TunnelErrorSubstreamFailed {
			exclude = nil
		}
		addr, ok := SelectRoute(clientAffinityKey, candidates, exclude)
		if !ok {
			return nil, unpublishErr
		}
		gatewayURL, err := GatewayURL(addr)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("build tunnel retry route URL: %w", err), unpublishErr)
		}
		return &proxy.UpstreamResponseRetry{
			RemoteURL:             gatewayURL,
			Headers:               Headers(tunnelID, forwardToken, clientAffinityKey),
			AuthorizationOverride: "",
		}, nil
	}
}

// GatewayURL normalizes a route store address into the proxy's upstream URL.
func GatewayURL(addr string) (string, error) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return "", fmt.Errorf("empty tunnel route address")
	}
	u, err := url.Parse(addr)
	if err == nil && u.Scheme != "" {
		switch u.Scheme {
		case "http", "https":
			if u.Hostname() == "" {
				return "", fmt.Errorf("tunnel route URL %q is missing a host", addr)
			}
			return u.String(), nil
		default:
			if strings.Contains(addr, "://") {
				return "", fmt.Errorf("unsupported tunnel route URL scheme %q", u.Scheme)
			}
		}
	}
	if strings.Contains(addr, "://") {
		return "", fmt.Errorf("invalid tunnel route URL %q", addr)
	}
	return (&url.URL{Scheme: "http", Host: addr}).String(), nil
}
