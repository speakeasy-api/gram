package wellknown

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

const strictRFC8414TestCaller IssuerDiscoveryCaller = "strict_rfc8414_test"

func strictRFC8414Discoverer(policy *guardian.Policy) IssuerDiscoverer {
	return IssuerDiscoverer{
		Caller: strictRFC8414TestCaller,
		Mode:   StrictRFC8414DiscoveryMode,
		Client: nil,
		Policy: policy,
		Logger: nil,
	}
}

func TestStrictRFC8414DiscoveryRejectsInvalidIssuerURLs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		issuer  string
		wantErr string
	}{
		{"http", "http://auth.example.com", "HTTPS"},
		{"loopback http", "http://127.0.0.1:8080", "HTTPS"},
		{"userinfo", "https://user@auth.example.com", "HTTPS"},
		{"query", "https://auth.example.com?x=1", "query"},
		{"empty query", "https://auth.example.com?", "query"},
		{"fragment", "https://auth.example.com#x", "fragment"},
		{"empty fragment", "https://auth.example.com#", "fragment"},
	}

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), tt.issuer)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestStrictRFC8414DiscoveryBoundsTheProbe(t *testing.T) {
	t.Parallel()

	var deadline time.Time
	var hasDeadline bool
	client := doerFunc(func(req *http.Request) (*http.Response, error) {
		deadline, hasDeadline = req.Context().Deadline()
		return nil, errors.New("stop after deadline inspection")
	})

	discoverer := strictRFC8414Discoverer(nil)
	discoverer.Client = client
	_, err := discoverer.Discover(t.Context(), "https://auth.example.com")
	require.ErrorContains(t, err, "stop after deadline inspection")
	require.True(t, hasDeadline)
	require.LessOrEqual(t, time.Until(deadline), issuerDiscoveryTimeout)
}

func TestStrictRFC8414DiscoveryRespectsCallerCancellation(t *testing.T) {
	t.Parallel()

	resolver := dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(ctx context.Context, _, _ string) ([]net.IP, error) {
			return nil, ctx.Err()
		},
	})
	policy := guardian.NewDefaultPolicy(testenv.NewTracerProvider(t), guardian.WithResolver(resolver))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := strictRFC8414Discoverer(policy).Discover(ctx, "https://auth.example.com")
	require.ErrorIs(t, err, context.Canceled)
}

func TestStrictRFC8414DiscoveryProbesOnlyTheRFC8414PathAndReturnsMetadata(t *testing.T) {
	t.Parallel()

	var requestedPaths []string
	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.EscapedPath())
		if !strings.HasPrefix(r.URL.Path, OAuthAuthorizationServerPath) {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
			"registration_endpoint":  issuer + "/register",
			"authorization_response_iss_parameter_supported": true,
		})
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "/tenant")
	result, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.NoError(t, err)
	require.Equal(t, []string{"/.well-known/oauth-authorization-server/tenant"}, requestedPaths)
	require.Equal(t, issuer, result.Document.Issuer)
	require.Equal(t, issuer+"/authorize", result.Document.AuthorizationEndpoint)
	require.Equal(t, issuer+"/token", result.Document.TokenEndpoint)
	require.Equal(t, issuer+"/register", result.Document.RegistrationEndpoint)
	require.True(t, result.Document.AuthorizationResponseIssParameterSupported)
	require.False(t, result.OriginFallback)
}

func TestStrictRFC8414DiscoveryKeepsTheIssuerPathEscaped(t *testing.T) {
	t.Parallel()

	var requestedPath string
	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.EscapedPath()
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
		})
	}))
	t.Cleanup(server.Close)

	_, policy := strictRFC8414TestPolicy(t, server, "")
	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(serverURL.Host)
	require.NoError(t, err)
	issuer = (&url.URL{Scheme: "https", Host: net.JoinHostPort("auth.example.com", port), Path: "/tenant/example", RawPath: "/tenant%2Fexample"}).String()

	result, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.NoError(t, err)
	require.Equal(t, "/.well-known/oauth-authorization-server/tenant%2Fexample", requestedPath)
	require.Equal(t, issuer, result.Document.Issuer)
}

func TestStrictRFC8414DiscoveryRemovesTheTrailingSlashFromTheMetadataPath(t *testing.T) {
	t.Parallel()

	var requestedPath string
	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPath = r.URL.EscapedPath()
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "authorize",
			"token_endpoint":         issuer + "token",
		})
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "/tenant/")
	result, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.NoError(t, err)
	require.Equal(t, "/.well-known/oauth-authorization-server/tenant", requestedPath)
	require.Equal(t, issuer, result.Document.Issuer)
}

func TestStrictRFC8414DiscoveryAcceptsAny2xxStatus(t *testing.T) {
	t.Parallel()

	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
		})
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "")
	result, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.NoError(t, err)
	require.Equal(t, issuer+"/token", result.Document.TokenEndpoint)
}

func TestStrictRFC8414DiscoveryRequiresExactIssuerEquality(t *testing.T) {
	t.Parallel()

	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer + "/",
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
		})
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "")
	_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	var untrusted *UntrustedIssuerDocumentError
	require.ErrorAs(t, err, &untrusted)
	require.Contains(t, untrusted.Reason, fmt.Sprintf("%q", issuer+"/"))
}

func TestStrictRFC8414DiscoveryRefusesHTTPRedirects(t *testing.T) {
	t.Parallel()

	var redirected atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			redirected.Store(true)
			return
		}
		http.Redirect(w, r, "http://127.0.0.1/redirected", http.StatusFound)
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "")
	_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.ErrorIs(t, err, errIssuerDiscoveryRedirectRefused)
	require.False(t, redirected.Load())
}

func TestStrictRFC8414DiscoveryRejectsBlockedRedirectAddress(t *testing.T) {
	t.Parallel()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://blocked.example.com/metadata", http.StatusFound)
	}))
	t.Cleanup(server.Close)

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(serverURL.Host)
	require.NoError(t, err)
	resolver := dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(_ context.Context, _, host string) ([]net.IP, error) {
			if host == "blocked.example.com" {
				return []net.IP{net.ParseIP("10.0.0.1")}, nil
			}
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		},
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(
		testenv.NewTracerProvider(t),
		[]string{"10.0.0.0/8"},
		guardian.WithResolver(resolver),
		guardian.WithTLSRootCAs(roots),
	)
	require.NoError(t, err)

	_, err = strictRFC8414Discoverer(policy).Discover(t.Context(), "https://auth.example.com:"+port)
	require.ErrorIs(t, err, guardian.ErrBlockedIP)
}

func TestStrictRFC8414DiscoveryRejectsBadResponses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr string
	}{
		{"non-2xx", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, "HTTP 502"},
		{"malformed JSON", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{`)) }, "JSON object"},
		{"oversized body", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("x", issuerDiscoveryMaxBodyBytes+1)))
		}, "body limit"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewTLSServer(tt.handler)
			t.Cleanup(server.Close)
			issuer, policy := strictRFC8414TestPolicy(t, server, "")

			_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestStrictRFC8414DiscoveryRejectsInvalidEndpoints(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		metadata string
		wantErr  string
	}{
		{"http authorization endpoint", `{"issuer":%q,"authorization_endpoint":"http://auth.example.com/authorize","token_endpoint":"https://auth.example.com/token"}`, "authorization_endpoint"},
		{"loopback http authorization endpoint", `{"issuer":%q,"authorization_endpoint":"http://127.0.0.1/authorize","token_endpoint":"https://auth.example.com/token"}`, "invalid authorization_endpoint"},
		{"http token endpoint", `{"issuer":%q,"authorization_endpoint":"https://auth.example.com/authorize","token_endpoint":"http://auth.example.com/token"}`, "token_endpoint"},
		{"http registration endpoint", `{"issuer":%q,"authorization_endpoint":"https://auth.example.com/authorize","token_endpoint":"https://auth.example.com/token","registration_endpoint":"http://auth.example.com/register"}`, "registration_endpoint"},
		{"authorization endpoint fragment", `{"issuer":%q,"authorization_endpoint":"https://auth.example.com/authorize#x","token_endpoint":"https://auth.example.com/token"}`, "invalid authorization_endpoint: must not contain a fragment"},
		{"token endpoint empty fragment", `{"issuer":%q,"authorization_endpoint":"https://auth.example.com/authorize","token_endpoint":"https://auth.example.com/token#"}`, "invalid token_endpoint: must not contain a fragment"},
		{"registration endpoint fragment", `{"issuer":%q,"authorization_endpoint":"https://auth.example.com/authorize","token_endpoint":"https://auth.example.com/token","registration_endpoint":"https://auth.example.com/register#x"}`, "invalid registration_endpoint: must not contain a fragment"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var response string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, response)
			}))
			t.Cleanup(server.Close)
			issuer, policy := strictRFC8414TestPolicy(t, server, "")
			response = fmt.Sprintf(tt.metadata, issuer)

			_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
			require.ErrorIs(t, err, ErrInvalidIssuerDocument)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestStrictRFC8414DiscoveryRejectsBlockedAddresses(t *testing.T) {
	t.Parallel()

	resolver := dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("10.0.0.1")}, nil
		},
	})
	policy := guardian.NewDefaultPolicy(testenv.NewTracerProvider(t), guardian.WithResolver(resolver))

	_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), "https://blocked.example.com")
	require.ErrorIs(t, err, guardian.ErrBlockedIP)
}

func TestMergedIssuerDiscoveryModeAcceptsOnly200(t *testing.T) {
	t.Parallel()

	var issuer string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
		})
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "")
	_, err := IssuerDiscoverer{
		Caller: strictRFC8414TestCaller,
		Mode:   MergedIssuerDiscoveryMode,
		Client: nil,
		Policy: policy,
		Logger: nil,
	}.Discover(t.Context(), issuer)
	require.ErrorContains(t, err, "HTTP 202")
}

// strictRFC8414TestPolicy returns an HTTPS issuer on auth.example.com whose
// requests reach server, and a policy that resolves that host to loopback and
// trusts server's certificate.
func strictRFC8414TestPolicy(t *testing.T, server *httptest.Server, path string) (string, *guardian.Policy) {
	t.Helper()

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(serverURL.Host)
	require.NoError(t, err)

	resolver := dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		},
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(
		testenv.NewTracerProvider(t),
		nil,
		guardian.WithResolver(resolver),
		guardian.WithTLSRootCAs(roots),
	)
	require.NoError(t, err)

	return (&url.URL{Scheme: "https", Host: net.JoinHostPort("auth.example.com", port), Path: path}).String(), policy
}

// doerFunc adapts a function to HTTPDoer.
type doerFunc func(*http.Request) (*http.Response, error)

func (f doerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestStrictRFC8414DiscoveryRejectsAHostWithAnyBlockedAddress(t *testing.T) {
	t.Parallel()

	var issuer string
	var requests atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
		})
	}))
	t.Cleanup(server.Close)

	issuer, policy := mixedDNSTestPolicy(t, server, func(string) bool { return true })
	_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.ErrorIs(t, err, guardian.ErrBlockedIP)
	require.Zero(t, requests.Load())
}

func TestStrictRFC8414DiscoveryRejectsARedirectTargetWithAnyBlockedAddress(t *testing.T) {
	t.Parallel()

	var redirected atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "" && strings.HasPrefix(r.Host, "mixed.example.com") {
			redirected.Store(true)
			return
		}
		_, port, _ := net.SplitHostPort(r.Host)
		http.Redirect(w, r, "https://mixed.example.com:"+port+"/metadata", http.StatusFound)
	}))
	t.Cleanup(server.Close)

	issuer, policy := mixedDNSTestPolicy(t, server, func(host string) bool { return host == "mixed.example.com" })
	_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.ErrorIs(t, err, guardian.ErrBlockedIP)
	require.False(t, redirected.Load())
}

func TestStrictRFC8414DiscoveryStopsAfterTenRedirects(t *testing.T) {
	t.Parallel()

	var requests atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Redirect(w, r, r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(server.Close)

	issuer, policy := strictRFC8414TestPolicy(t, server, "")
	_, err := strictRFC8414Discoverer(policy).Discover(t.Context(), issuer)
	require.ErrorIs(t, err, errIssuerDiscoveryTooManyRedirects)
	require.Equal(t, int64(issuerDiscoveryMaxRedirects), requests.Load())
}

// mixedDNSTestPolicy returns an HTTPS issuer on auth.example.com whose
// requests reach server, and a policy that blocks 10.0.0.0/8. Every host
// resolves to loopback; a host for which mixed reports true also resolves to
// a blocked address.
func mixedDNSTestPolicy(t *testing.T, server *httptest.Server, mixed func(host string) bool) (string, *guardian.Policy) {
	t.Helper()

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(serverURL.Host)
	require.NoError(t, err)

	resolver := dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(_ context.Context, _, host string) ([]net.IP, error) {
			if mixed(host) {
				return []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.0.0.1")}, nil
			}
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		},
	})
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(
		testenv.NewTracerProvider(t),
		[]string{"10.0.0.0/8"},
		guardian.WithResolver(resolver),
		guardian.WithTLSRootCAs(roots),
	)
	require.NoError(t, err)

	return "https://" + net.JoinHostPort("auth.example.com", port), policy
}
