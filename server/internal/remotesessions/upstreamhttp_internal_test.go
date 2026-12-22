package remotesessions

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/stretchr/testify/require"
)

func TestUpstreamHTTPDoerPublicIssuerDialsDirect(t *testing.T) {
	t.Parallel()

	direct := guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)).PooledClient()
	doer, err := upstreamHTTPDoer(direct, nil, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, issuerHeaders{})
	require.NoError(t, err)
	require.Equal(t, httpDoer(direct), doer)
}

func TestUpstreamHTTPDoerTunnelBindingWins(t *testing.T) {
	t.Parallel()

	direct := guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)).PooledClient()
	tunnels := tunnelrouting.NewHTTPClient(route.NewRouteTable(), "forward-token", guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)), nil)
	tunnelID := uuid.New()

	doer, err := upstreamHTTPDoer(direct, tunnels, uuid.NullUUID{UUID: tunnelID, Valid: true}, issuerHeaders{})
	require.NoError(t, err)
	bound, ok := doer.(tunnelDoer)
	require.True(t, ok)
	require.Equal(t, tunnelID.String(), bound.tunnelID)
}

func TestUpstreamHTTPDoerTunnelBindingWithoutTransportErrors(t *testing.T) {
	t.Parallel()

	direct := guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)).PooledClient()
	doer, err := upstreamHTTPDoer(direct, nil, uuid.NullUUID{UUID: uuid.New(), Valid: true}, issuerHeaders{})
	require.Error(t, err)
	require.Nil(t, doer)
}

func TestUpstreamHTTPDoerRetainedBindingWithoutLiveRouteFailsClosed(t *testing.T) {
	t.Parallel()

	direct := &recordingHTTPDoer{}
	tunnels := tunnelrouting.NewHTTPClient(route.NewRouteTable(), "forward-token", guardian.NewDefaultPolicy(testenv.NewTracerProvider(t)), nil)
	doer, err := upstreamHTTPDoer(direct, tunnels, uuid.NullUUID{UUID: uuid.New(), Valid: true}, issuerHeaders{})
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://idp.internal/oauth/token", nil)
	require.NoError(t, err)
	resp, err := doer.Do(req) //nolint:bodyclose // no live route returns no response
	require.ErrorIs(t, err, tunnelrouting.ErrNoTunnelRoute)
	require.Nil(t, resp)
	require.False(t, direct.called)
}

type recordingHTTPDoer struct {
	called bool
}

func (d *recordingHTTPDoer) Do(*http.Request) (*http.Response, error) {
	d.called = true
	return nil, nil
}

var _ httpDoer = (*http.Client)(nil)
var _ httpDoer = (*recordingHTTPDoer)(nil)

func TestUpstreamHTTPDoerAddsHeadersToDirectRequestsOnly(t *testing.T) {
	t.Parallel()

	policy := guardian.NewDefaultPolicy(testenv.NewTracerProvider(t))
	headers, err := newIssuerHeaders("https://idp.example.com", map[string]string{"X-Test": "synthetic"})
	require.NoError(t, err)

	direct, err := upstreamHTTPDoer(policy.PooledClient(), nil, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, headers)
	require.NoError(t, err)
	require.IsType(t, &issuerHeaderClient{}, direct)

	tunnels := tunnelrouting.NewHTTPClient(route.NewRouteTable(), "forward-token", policy, nil)
	tunneled, err := upstreamHTTPDoer(policy.PooledClient(), tunnels, uuid.NullUUID{UUID: uuid.New(), Valid: true}, headers)
	require.NoError(t, err)
	require.IsType(t, tunnelDoer{}, tunneled)
}
