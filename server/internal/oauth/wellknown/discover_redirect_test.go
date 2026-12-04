package wellknown_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// newTLSProbeTestPolicy returns a policy that can dial loopback and trusts
// the httptest TLS certificate, so HTTPS origins can be served locally.
func newTLSProbeTestPolicy(t *testing.T, server *httptest.Server, options ...func(*guardian.Policy)) *guardian.Policy {
	t.Helper()

	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, append([]func(*guardian.Policy){guardian.WithTLSRootCAs(roots)}, options...)...)
	require.NoError(t, err)
	return policy
}

// countingCanary returns a plain HTTP loopback server that counts every
// request it receives and answers with a valid metadata document.
func countingCanary(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()

	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              "https://mcp.example.com/mcp",
			"authorization_servers": []string{"https://auth.example.com"},
		})
	}))
	t.Cleanup(server.Close)
	return server, &hits
}

// redirectingOrigin returns a TLS server that redirects every request to target.
func redirectingOrigin(t *testing.T, target string) *httptest.Server {
	t.Helper()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusFound)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestDiscoverProtectedResourceMetadata_RedirectToPlainHTTPIsNotFollowed(t *testing.T) {
	t.Parallel()

	canary, hits := countingCanary(t)
	origin := redirectingOrigin(t, canary.URL+"/.well-known/oauth-protected-resource")

	_, _, err := wellknown.DiscoverProtectedResourceMetadata(t.Context(), newTLSProbeTestPolicy(t, origin), origin.URL+"/mcp")

	var probeErr *wellknown.ProtectedResourceDiscoveryError
	require.ErrorAs(t, err, &probeErr)
	require.Zero(t, hits.Load(), "the plain HTTP canary must receive no request")
}

func TestDiscoverProtectedResourceMetadata_RedirectWithUserinfoIsNotFollowed(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	origin := redirectingOrigin(t, strings.Replace(target.URL, "https://", "https://user:secret@", 1)+"/.well-known/oauth-protected-resource")

	_, _, err := wellknown.DiscoverProtectedResourceMetadata(t.Context(), newTLSProbeTestPolicy(t, origin), origin.URL)

	var probeErr *wellknown.ProtectedResourceDiscoveryError
	require.ErrorAs(t, err, &probeErr)
	require.Zero(t, hits.Load(), "a redirect carrying userinfo must not be followed")
}

func TestDiscoverProtectedResourceMetadata_RedirectHopsAreCapped(t *testing.T) {
	t.Parallel()

	var hits atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/.well-known/oauth-protected-resource?hop="+r.URL.Query().Get("hop")+"x", http.StatusFound)
	}))
	t.Cleanup(server.Close)

	_, _, err := wellknown.DiscoverProtectedResourceMetadata(t.Context(), newTLSProbeTestPolicy(t, server), server.URL)

	var probeErr *wellknown.ProtectedResourceDiscoveryError
	require.ErrorAs(t, err, &probeErr)
	require.LessOrEqual(t, hits.Load(), int64(wellknown.DiscoveryMaxRedirects+1))
}

func TestDiscoverProtectedResourceMetadata_RedirectToBlockedHostIsNotDialed(t *testing.T) {
	t.Parallel()

	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("192.0.2.10")}, nil
	}})
	origin := redirectingOrigin(t, "https://blocked.example.test/.well-known/oauth-protected-resource")

	_, _, err := wellknown.DiscoverProtectedResourceMetadata(t.Context(), newTLSProbeTestPolicy(t, origin, guardian.WithBlockedCIDRBlocks("192.0.2.0/24"), guardian.WithResolver(resolver)), origin.URL)

	var probeErr *wellknown.ProtectedResourceDiscoveryError
	require.ErrorAs(t, err, &probeErr)
	require.Equal(t, "host_blocked", probeErr.Code())
	require.ErrorIs(t, err, guardian.ErrBlockedIP)
}

func TestDiscoverProtectedResourceMetadata_FollowsHTTPSRedirect(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/moved" {
			http.Redirect(w, r, "/moved", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              "https://mcp.example.com/mcp",
			"authorization_servers": []string{"https://auth.example.com"},
		})
	}))
	t.Cleanup(server.Close)

	doc, _, err := wellknown.DiscoverProtectedResourceMetadata(t.Context(), newTLSProbeTestPolicy(t, server), server.URL)
	require.NoError(t, err)
	require.Equal(t, []string{"https://auth.example.com"}, doc.AuthorizationServers)
}

func TestDiscoverProtectedResourceMetadata_PlainHTTPResourceIsRefused(t *testing.T) {
	t.Parallel()

	var lookups atomic.Int64
	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		lookups.Add(1)
		return nil, errors.New("no lookup expected")
	}})
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithResolver(resolver))
	require.NoError(t, err)

	_, _, err = wellknown.DiscoverProtectedResourceMetadata(t.Context(), policy, "http://mcp.example.test/mcp")

	var probeErr *wellknown.ProtectedResourceDiscoveryError
	require.ErrorAs(t, err, &probeErr)
	require.Equal(t, "invalid_url", probeErr.Code())
	require.Zero(t, lookups.Load(), "a plain HTTP resource must be refused before any lookup")
}
