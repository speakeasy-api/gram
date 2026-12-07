package guardian

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace/noop"
)

// testCatalogDomain is the catalog domain the fixtures configure.
const testCatalogDomain = "catalog.dev.speakeasy.com"

// Internal tests cannot import testenv: its identity fixtures import guardian.
// Catalog destinations in these fixtures are synthetic private addresses.
func TestCatalogConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		cidr  string
		valid bool
	}{
		{"", true}, {"10.23.45.67/32", true}, {"10.23.45.67", false},
		{"10.10.0.0/24", false}, {"0.0.0.0/0", false}, {"127.0.0.1/32", false},
		{"8.8.8.8/32", false}, {"fd00::1/128", false}, {"invalid", false},
	} {
		t.Run(tc.cidr, func(t *testing.T) {
			t.Parallel()
			_, err := WithHostedMCPCatalog(tc.cidr, testCatalogDomain)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestCatalogURLValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		url   string
		ips   []string
		valid bool
	}{
		{"approved", "https://alpha.catalog.dev.speakeasy.com/okta/mcp", []string{"10.23.45.67"}, true},
		{"second label", "https://beta.catalog.dev.speakeasy.com/okta/mcp", []string{"10.23.45.67"}, true},
		{"normalized", "https://ALPHA.CATALOG.DEV.SPEAKEASY.COM.:443/okta/mcp", []string{"10.23.45.67"}, true},
		{"bare domain", "https://catalog.dev.speakeasy.com/mcp", []string{"10.23.45.67"}, true},
		{"userinfo", "https://user@alpha.catalog.dev.speakeasy.com/mcp", []string{"10.23.45.67"}, false},
		{"explicit port", "https://alpha.catalog.dev.speakeasy.com:443/mcp", []string{"10.23.45.67"}, true},
		{"alternate hostname", "https://alternate.example.test/mcp", []string{"10.23.45.67"}, false},
		{"domain suffix without dot", "https://evilcatalog.dev.speakeasy.com/mcp", []string{"10.23.45.67"}, false},
		{"domain as label", "https://catalog.dev.speakeasy.com.example.test/mcp", []string{"10.23.45.67"}, false},
		{"literal", "https://10.23.45.67/mcp", nil, false},
		{"mapped literal", "https://[::ffff:10.23.45.67]/mcp", nil, false},
		{"http", "http://alpha.catalog.dev.speakeasy.com/mcp", []string{"10.23.45.67"}, false},
		{"other port", "https://alpha.catalog.dev.speakeasy.com:8443/mcp", []string{"10.23.45.67"}, false},
		{"other private IP", "https://alpha.catalog.dev.speakeasy.com/mcp", []string{"10.23.45.68"}, false},
		{"public IP", "https://alpha.catalog.dev.speakeasy.com/mcp", []string{"8.8.8.8"}, true},
		{"mixed DNS with private IP", "https://alpha.catalog.dev.speakeasy.com/mcp", []string{"10.23.45.67", "10.23.45.68"}, false},
		{"empty DNS", "https://alpha.catalog.dev.speakeasy.com/mcp", nil, false},
		{"ordinary public", "https://public.example.com/mcp", []string{"8.8.8.8"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
				var ips []net.IP
				for _, ip := range tc.ips {
					ips = append(ips, net.ParseIP(ip))
				}
				return ips, nil
			}})
			option, err := WithHostedMCPCatalog("10.23.45.67/32", testCatalogDomain)
			require.NoError(t, err)
			policy := NewDefaultPolicy(noop.NewTracerProvider(), option, WithResolver(resolver)) //nolint:forbidigo // testenv imports guardian through its identity fixtures, causing an import cycle.
			_, err = policy.ValidateHTTPURL(t.Context(), tc.url, WithInternalCatalog())
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestCatalogRequiresConfigurationAndClientOptIn(t *testing.T) {
	t.Parallel()
	for _, configured := range []bool{false, true} {
		for _, optedIn := range []bool{false, true} {
			if configured && optedIn {
				continue
			}
			t.Run(fmt.Sprintf("configured=%t/optedIn=%t", configured, optedIn), func(t *testing.T) {
				t.Parallel()
				resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
					return []net.IP{net.ParseIP("10.23.45.67")}, nil
				}})
				policy := NewDefaultPolicy(noop.NewTracerProvider(), WithResolver(resolver)) //nolint:forbidigo // testenv imports guardian through its identity fixtures, causing an import cycle.
				if configured {
					option, err := WithHostedMCPCatalog("10.23.45.67/32", testCatalogDomain)
					require.NoError(t, err)
					option(policy)
				}
				var options []ClientOption
				if optedIn {
					options = append(options, WithInternalCatalog())
				}
				endpoint := "https://alpha.catalog.dev.speakeasy.com/okta/mcp"
				_, err := policy.ValidateHTTPURL(t.Context(), endpoint, options...)
				require.ErrorIs(t, err, ErrBlockedIP)
				client := policy.Client(options...)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, endpoint, nil)
				require.NoError(t, err)
				resp, err := client.Do(req)
				if resp != nil {
					require.NoError(t, resp.Body.Close())
				}
				require.ErrorIs(t, err, ErrBlockedIP)
			})
		}
	}
}

func TestCatalogRebindingRejectedByClient(t *testing.T) {
	t.Parallel()
	option, err := WithHostedMCPCatalog("10.23.45.67/32", testCatalogDomain)
	require.NoError(t, err)
	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.23.45.67")}, nil
	}})
	policy := NewDefaultPolicy(noop.NewTracerProvider(), option, WithResolver(resolver)) //nolint:forbidigo // testenv imports guardian through its identity fixtures, causing an import cycle.
	endpoint := "https://alpha.catalog.dev.speakeasy.com/okta/mcp"
	_, err = policy.ValidateHTTPURL(t.Context(), endpoint, WithInternalCatalog())
	require.NoError(t, err)
	// The runtime lookup now returns loopback. It must fail before connecting,
	// despite preflight succeeding.
	policy.resolver = dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}})
	client := policy.PooledClient(WithInternalCatalog())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	if resp != nil {
		require.NoError(t, resp.Body.Close())
	}
	require.ErrorIs(t, err, ErrBlockedIP)
}

// catalogTLSFixture permits one loopback address in place of the private ILB.
// The real Guardian client resolves and connects normally, including TLS.
func catalogTLSFixture(t *testing.T, trusted bool, handler http.Handler) (*http.Client, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"*.catalog.dev.speakeasy.com", "alternate.example.test"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	require.NoError(t, err)
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
	parsedCert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	if trusted {
		roots.AddCert(parsedCert)
	}
	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(_ context.Context, _, host string) ([]net.IP, error) {
		if host == "private.example.test" || host == "private.example.test." {
			return []net.IP{net.ParseIP("127.0.0.2")}, nil
		}
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}})
	policy := NewDefaultPolicy(noop.NewTracerProvider(), WithResolver(resolver), WithTLSRootCAs(roots)) //nolint:forbidigo // testenv imports guardian through its identity fixtures, causing an import cycle.
	_, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	// The test server cannot listen on 443, so the rule admits its port.
	policy.internalCatalog = &catalogRule{block: mustParseCIDR("127.0.0.1/32"), domain: testCatalogDomain, port: port}
	client := policy.PooledClient(WithInternalCatalog())
	t.Cleanup(client.CloseIdleConnections)
	return client, port
}

func TestCatalogTransportAndRedirects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, targetHost string
		valid            bool
	}{
		{"same origin", "alpha.catalog.dev.speakeasy.com", true},
		{"second customer", "beta.catalog.dev.speakeasy.com", true},
		{"alternate hostname", "alternate.example.test", false},
		{"wrong certificate hostname", "wrong.example.test", false},
		{"other private host", "private.example.test", false},
		{"literal with valid certificate", "127.0.0.1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, port := catalogTLSFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor != 2 {
					t.Errorf("expected HTTP/2, got %s", r.Proto)
				}
				if r.URL.Path == "/redirect" {
					_, port, err := net.SplitHostPort(r.Host)
					if err != nil {
						t.Errorf("split request host: %v", err)
						return
					}
					http.Redirect(w, r, "https://"+net.JoinHostPort(tc.targetHost, port)+"/okta/mcp", http.StatusFound)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://alpha.catalog.dev.speakeasy.com:"+port+"/redirect", nil)
			require.NoError(t, err)
			resp, err := client.Do(req)
			if tc.valid {
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, http.StatusNoContent, resp.StatusCode)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestCatalogTLSCertificateStillVerified(t *testing.T) {
	t.Parallel()
	client, port := catalogTLSFixture(t, false, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("untrusted TLS reached handler") }))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://alpha.catalog.dev.speakeasy.com:"+port+"/okta/mcp", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	if resp != nil {
		require.NoError(t, resp.Body.Close())
	}
	var urlError *url.Error
	require.ErrorAs(t, err, &urlError)
	var unknownAuthority x509.UnknownAuthorityError
	require.ErrorAs(t, err, &unknownAuthority)
}

func TestCatalogDomainConfiguration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		domain string
		valid  bool
	}{
		{"configured", "catalog.speakeasy.com", true},
		{"upper case and trailing dot", "Catalog.Speakeasy.COM.", true},
		{"empty", "", false},
		{"single label", "catalog", false},
		{"ip address", "10.23.45.67", false},
		{"with port", "catalog.speakeasy.com:443", false},
		{"with scheme", "https://catalog.speakeasy.com", false},
		{"wildcard", "*.catalog.speakeasy.com", false},
		{"empty label", "catalog..speakeasy.com", false},
		{"longest valid name", strings.Repeat("a.", 120) + "speakeasy.com", true},
		{"name over 253 bytes", strings.Repeat("a.", 121) + "speakeasy.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := WithHostedMCPCatalog("10.23.45.67/32", tc.domain)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}

	_, err := WithHostedMCPCatalog("", "")
	require.NoError(t, err, "an unset catalog destination needs no domain")
}

// catalogPolicy returns a policy with the catalog rule configured whose
// resolver maps every name to the catalog address.
func catalogPolicy(t *testing.T) *Policy {
	t.Helper()
	option, err := WithHostedMCPCatalog("10.23.45.67/32", testCatalogDomain)
	require.NoError(t, err)
	resolver := dns.NewMockResolver(dns.MockResolverConfig{LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.23.45.67")}, nil
	}})
	return NewDefaultPolicy(noop.NewTracerProvider(), option, WithResolver(resolver)) //nolint:forbidigo // testenv imports guardian through its identity fixtures, causing an import cycle.
}

func TestCatalogAddressRefusedOutsideCatalogRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"tenant DNS name resolving to the catalog address", "https://mcp.tenant.example.test/mcp"},
		{"plain HTTP to a catalog name", "http://alpha.catalog.dev.speakeasy.com/mcp"},
		{"other port on a catalog name", "https://alpha.catalog.dev.speakeasy.com:8443/mcp"},
		{"catalog address literal", "https://10.23.45.67/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := catalogPolicy(t)
			_, err := policy.ValidateHTTPURL(t.Context(), tc.url, WithInternalCatalog())
			require.ErrorIs(t, err, ErrBlockedIP)

			client := policy.Client(WithInternalCatalog(), WithDialTimeout(time.Second))
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tc.url, nil)
			require.NoError(t, err)
			resp, err := client.Do(req)
			if resp != nil {
				require.NoError(t, resp.Body.Close())
			}
			require.ErrorIs(t, err, ErrBlockedIP)
		})
	}
}

func TestCatalogRedirectFromCatalogNameToTenantNameRefused(t *testing.T) {
	t.Parallel()
	client, port := catalogTLSFixture(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "alpha.catalog.dev.speakeasy.com:"+r.URL.Query().Get("port") {
			http.Redirect(w, r, "https://alternate.example.test:"+r.URL.Query().Get("port")+"/okta/mcp", http.StatusFound)
			return
		}
		t.Errorf("request reached %s outside the catalog rule", r.Host)
	}))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://alpha.catalog.dev.speakeasy.com:"+port+"/redirect?port="+port, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	if resp != nil {
		require.NoError(t, resp.Body.Close())
	}
	require.ErrorIs(t, err, ErrBlockedIP)
}

// recordingTransport records which transport a request was routed to.
type recordingTransport struct {
	name string
	seen *[]string
}

func (t recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	*t.seen = append(*t.seen, t.name+" "+req.URL.String())
	return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req}, nil
}

func TestCatalogRouterKeepsCatalogConnectionsApart(t *testing.T) {
	t.Parallel()
	rule := &catalogRule{block: mustParseCIDR("10.23.45.67/32"), domain: testCatalogDomain, port: catalogHTTPSPort}
	var seen []string
	router := catalogRouter{rule: rule, catalog: recordingTransport{name: "catalog", seen: &seen}, other: recordingTransport{name: "other", seen: &seen}}
	for _, raw := range []string{
		"https://alpha.catalog.dev.speakeasy.com/mcp",
		"https://alpha.catalog.dev.speakeasy.com:8443/mcp",
		"https://user@alpha.catalog.dev.speakeasy.com/mcp",
		"http://alpha.catalog.dev.speakeasy.com/mcp",
		"https://alternate.example.test/mcp",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, raw, nil)
		require.NoError(t, err)
		resp, err := router.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	require.Equal(t, []string{
		"catalog https://alpha.catalog.dev.speakeasy.com/mcp",
		"other https://alpha.catalog.dev.speakeasy.com:8443/mcp",
		"other https://user@alpha.catalog.dev.speakeasy.com/mcp",
		"other http://alpha.catalog.dev.speakeasy.com/mcp",
		"other https://alternate.example.test/mcp",
	}, seen)
}
