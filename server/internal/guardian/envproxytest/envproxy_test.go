// Package envproxytest checks that guarded clients dial their target
// directly when proxy environment variables are set. net/http reads the
// proxy environment once per process, so this check lives in its own test
// binary where no earlier request can have read it first.
package envproxytest_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// targetHost is a name that net/http would send through an environment
// proxy; loopback names and addresses are never proxied.
const targetHost = "proxy-target.example.test"

func TestGuardedClientsIgnoreEnvironmentProxy(t *testing.T) {
	var proxyHits atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(proxy.Close)

	var targetHits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	_, targetPort, err := net.SplitHostPort(target.Listener.Addr().String())
	require.NoError(t, err)

	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")

	targetURL := "http://" + net.JoinHostPort(targetHost, targetPort) + "/"
	probe, err := http.NewRequestWithContext(t.Context(), http.MethodGet, targetURL, nil)
	require.NoError(t, err)
	proxied, err := http.ProxyFromEnvironment(probe)
	require.NoError(t, err)
	require.NotNil(t, proxied, "net/http must see the proxy environment for this test to prove anything")
	require.Equal(t, proxy.URL, (&url.URL{Scheme: proxied.Scheme, Host: proxied.Host}).String())

	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}})
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithResolver(resolver))
	require.NoError(t, err)

	for name, client := range map[string]*http.Client{
		"Client":       policy.Client(),
		"PooledClient": policy.PooledClient(),
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, targetURL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err, name)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, http.StatusNoContent, resp.StatusCode, name)
		client.CloseIdleConnections()
	}

	require.Zero(t, proxyHits.Load(), "the environment proxy must receive no request")
	require.Equal(t, int64(2), targetHits.Load())
}
