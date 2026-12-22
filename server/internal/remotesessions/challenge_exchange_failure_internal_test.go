package remotesessions

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

func TestExchangeFailure_FixedReasons(t *testing.T) {
	t.Parallel()

	gatewayFailure := newTokenEndpointError(http.StatusBadGateway, "502 Bad Gateway", nil)
	gatewayFailure.tunnelError = wire.TunnelErrorSubstreamFailed

	cases := []struct {
		name     string
		err      error
		tunneled bool
		want     string
		wantCode oops.Code
	}{
		{
			name:     "tunnel gateway failure",
			err:      gatewayFailure,
			tunneled: true,
			want:     "token exchange with the Authorization Server failed: the MCP tunnel could not reach the Authorization Server",
			wantCode: oops.CodeGatewayError,
		},
		{
			name:     "tunnel header from a direct provider",
			err:      gatewayFailure,
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: HTTP 502",
			wantCode: oops.CodeGatewayError,
		},
		{
			name:     "bare 502 on a tunneled issuer",
			err:      newTokenEndpointError(http.StatusBadGateway, "502 Bad Gateway", nil),
			tunneled: true,
			want:     "token exchange with the Authorization Server failed: HTTP 502 from the Authorization Server or the MCP tunnel agent",
			wantCode: oops.CodeGatewayError,
		},
		{
			name:     "provider 400 on a tunneled issuer",
			err:      newTokenEndpointError(http.StatusBadRequest, "400 Bad Request", []byte(`{"error":"app_not_enabled"}`)),
			tunneled: true,
			want:     "token exchange with the Authorization Server failed: HTTP 400",
			wantCode: oops.CodeUnauthorized,
		},
		{
			name:     "provider rate limited",
			err:      newTokenEndpointError(http.StatusTooManyRequests, "429 Too Many Requests", nil),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: HTTP 429",
			wantCode: oops.CodeUnavailable,
		},
		{
			name:     "parsed refusal under a 429 stays a refusal",
			err:      newTokenEndpointError(http.StatusTooManyRequests, "429 Too Many Requests", []byte(`{"error":"invalid_grant"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: invalid_grant",
			wantCode: oops.CodeUnauthorized,
		},
		{
			name:     "slow_down under a 429 is rate limited",
			err:      newTokenEndpointError(http.StatusTooManyRequests, "429 Too Many Requests", []byte(`{"error":"slow_down"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: slow_down",
			wantCode: oops.CodeUnavailable,
		},
		{
			name:     "vendor rate limit code under a 429 is rate limited",
			err:      newTokenEndpointError(http.StatusTooManyRequests, "429 Too Many Requests", []byte(`{"error":"rate_limit_exceeded"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: HTTP 429",
			wantCode: oops.CodeUnavailable,
		},
		{
			name:     "vendor code under a 500 is the provider's outage",
			err:      newTokenEndpointError(http.StatusInternalServerError, "500 Internal Server Error", []byte(`{"error":"internal_failure"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: HTTP 500",
			wantCode: oops.CodeGatewayError,
		},
		{
			name:     "vendor code under a 503 is the provider's outage",
			err:      newTokenEndpointError(http.StatusServiceUnavailable, "503 Service Unavailable", []byte(`{"error":"maintenance"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: HTTP 503",
			wantCode: oops.CodeUnavailable,
		},
		{
			name:     "refusal under a 500 stays a refusal",
			err:      newTokenEndpointError(http.StatusInternalServerError, "500 Internal Server Error", []byte(`{"error":"invalid_grant"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: invalid_grant",
			wantCode: oops.CodeUnauthorized,
		},
		{
			name:     "vendor code under a 400 stays a refusal",
			err:      newTokenEndpointError(http.StatusBadRequest, "400 Bad Request", []byte(`{"error":"vendor_refused"}`)),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: HTTP 400",
			wantCode: oops.CodeUnauthorized,
		},
		{
			name:     "no tunnel route",
			err:      &tokenExchangeUnavailableError{err: fmt.Errorf("post token: %w", tunnelrouting.ErrNoTunnelRoute)},
			tunneled: true,
			want:     "token exchange with the Authorization Server failed: the MCP tunnel is not connected",
			wantCode: oops.CodeGatewayError,
		},
		{
			name:     "provider unreachable",
			err:      &tokenExchangeUnavailableError{err: errors.New("post token: dial tcp: connection refused")},
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: the Authorization Server could not be reached",
			wantCode: oops.CodeGatewayError,
		},
		{
			name:     "client assertion signing failed",
			err:      fmt.Errorf("new token request: %w", &tokenEndpointSigningError{err: errors.New("kms detail")}),
			tunneled: false,
			want:     "token exchange with the Authorization Server failed: the client assertion could not be signed",
			wantCode: oops.CodeUnexpected,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			shareable := exchangeFailure(t.Context(), testenv.NewLogger(t), tc.err, tc.tunneled)
			require.Equal(t, tc.want, shareable.Error())
			require.Equal(t, tc.wantCode, shareable.Code)
		})
	}
}

// Our own route store failing is ours: not the provider's outage page, and not tagged external.
func TestExchangeFailure_RouteStoreIsNotAProviderOutage(t *testing.T) {
	t.Parallel()

	err := &tokenExchangeUnavailableError{err: fmt.Errorf("post token: list tunnel routes: %w: %w", tunnelrouting.ErrRouteStoreUnavailable, errors.New("redis: client is closed"))}
	failure := exchangeFailure(t.Context(), testenv.NewLogger(t), err, true)
	require.False(t, exchangeFailureIsProviderOutage(failure, err))
	require.Contains(t, failure.Error(), "could not read the MCP tunnel's routes")
}

// Our route store failing on a self client isn't the provider's token endpoint failing.
func TestTokenEndpointPost_RouteStoreFailureIsNotATransportFailure(t *testing.T) {
	t.Parallel()

	endpoint := &TokenEndpoint{endpoint: "https://as.example.test/token", doer: routeStoreDownDoer{}}
	_, err := endpoint.Post(t.Context(), url.Values{"grant_type": {"client_credentials"}})
	require.ErrorIs(t, err, tunnelrouting.ErrRouteStoreUnavailable)
	require.False(t, TokenEndpointCausedOutage(err))
}

type routeStoreDownDoer struct{}

func (routeStoreDownDoer) Do(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("list tunnel routes: %w: %w", tunnelrouting.ErrRouteStoreUnavailable, errors.New("redis down"))
}

// A gateway refusing the forward token keeps the answer an untagged 403 gets.
func TestExchangeFailure_ForwardRejectedKeepsItsResponse(t *testing.T) {
	t.Parallel()

	tagged := newTokenEndpointError(http.StatusForbidden, "403 Forbidden", nil)
	tagged.tunnelError = wire.TunnelErrorForwardRejected
	want := exchangeFailure(t.Context(), testenv.NewLogger(t), newTokenEndpointError(http.StatusForbidden, "403 Forbidden", nil), true)
	got := exchangeFailure(t.Context(), testenv.NewLogger(t), tagged, true)
	require.Equal(t, want.Error(), got.Error())
	require.Equal(t, want.Code, got.Code)
}
