// upstreamhttp.go selects the HTTP transport for calls to an outbound
// authorization server. Issuers without a tunnel binding dial directly;
// issuers with one route every request through that tunnel.

package remotesessions

import (
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
)

// httpDoer is the request/response surface shared by guardian HTTP clients
// and the tunnel-bound doer below.
type httpDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// tunnelDoer pins the tunnel HTTP client to one tunnel so call sites can hold
// a single Do surface regardless of which transport was selected.
type tunnelDoer struct {
	client   *tunnelrouting.HTTPClient
	tunnelID string
}

func (d tunnelDoer) Do(req *http.Request) (*http.Response, error) {
	resp, err := d.client.Do(req, d.tunnelID)
	if err != nil {
		return nil, fmt.Errorf("forward via MCP tunnel: %w", err)
	}
	return resp, nil
}

func (d tunnelDoer) keySetRoute() string {
	return "tunnel:" + d.tunnelID
}

// keySetRouter is a transport that names the tunnel it reads key sets over.
type keySetRouter interface {
	keySetRoute() string
}

// upstreamHTTPDoer picks the transport from the issuer's persisted binding and
// adds the issuer's static headers to direct requests. headers is required so
// that no call to a saved issuer can leave them out by accident; pass the zero
// value only when there is no saved issuer.
func upstreamHTTPDoer(direct httpDoer, tunnels *tunnelrouting.HTTPClient, tunneledMcpServerID uuid.NullUUID, headers issuerHeaders) (httpDoer, error) {
	tunnel, err := issuerTunnelTransport(tunnels, tunneledMcpServerID)
	if err != nil {
		return nil, err
	}
	if tunnel == nil {
		return headers.wrap(direct)
	}
	return tunnel, nil
}

// issuerTunnelTransport returns the tunnel transport for a bound issuer, and a
// nil doer for an unbound one. Callers that already hold a client tuned for
// their own call — a key set fetch, say — use this instead of
// upstreamHTTPDoer, so the tunnel replaces that client only when there is one
// and the direct path keeps its own rules.
func issuerTunnelTransport(tunnels *tunnelrouting.HTTPClient, tunneledMcpServerID uuid.NullUUID) (httpDoer, error) {
	if !tunneledMcpServerID.Valid {
		return nil, nil
	}
	if tunnels == nil {
		return nil, fmt.Errorf("tunnel transport is not configured")
	}
	return tunnelDoer{client: tunnels, tunnelID: tunneledMcpServerID.UUID.String()}, nil
}
