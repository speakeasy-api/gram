package platformmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/dns"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestCanonicalDirectRemoteURL(t *testing.T) {
	t.Parallel()

	canonical, err := canonicalDirectRemoteURL(" HTTPS://Example.TEST:443 ")

	require.NoError(t, err)
	require.Equal(t, "https://example.test/", canonical)
}

func TestCanonicalDirectRemoteURLPreservesSafeQuery(t *testing.T) {
	t.Parallel()

	canonical, err := canonicalDirectRemoteURL("HTTPS://Example.TEST:443/mcp?tenant=example&region=us")

	require.NoError(t, err)
	require.Equal(t, "https://example.test/mcp?tenant=example&region=us", canonical)
}

func TestCanonicalDirectRemoteURLRejectsUnsafeShapes(t *testing.T) {
	t.Parallel()

	for _, rawURL := range []string{
		"http://example.test/mcp",
		"https://user:password@example.test/mcp",
		"https://example.test/mcp?token=value",
		"https://example.test/mcp?X-Amz-Signature=value",
		"https://example.test/mcp#fragment",
		"https://example.test:8443/mcp",
		"https://example.test/{tenant}/mcp",
		"https://example.test/mcp\nX-Header: value",
	} {
		_, err := canonicalDirectRemoteURL(rawURL)
		require.ErrorIs(t, err, ErrDirectRemoteRejected, rawURL)
	}
}

func TestDirectRemoteOAuthDiscoveryScansForDCR(t *testing.T) {
	t.Parallel()

	requests := make([]string, 0, 4)
	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		requests = append(requests, request.URL.String())
		switch request.URL.String() {
		case "https://remote.example.test/.well-known/oauth-protected-resource/mcp":
			return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":["https://first.example.test","https://second.example.test"]}`)
		case "https://first.example.test/.well-known/oauth-authorization-server":
			return directRemoteTestResponse(request, http.StatusOK, directRemoteIssuerDocument("https://first.example.test", ""))
		case "https://second.example.test/.well-known/oauth-authorization-server":
			return directRemoteTestResponse(request, http.StatusOK, directRemoteIssuerDocument("https://second.example.test", `"registration_endpoint":"https://second.example.test/register"`))
		default:
			return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
		}
	})
	result, attachable, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")

	require.NoError(t, err)
	require.Equal(t, "available_dcr", result)
	require.True(t, attachable)
	require.Equal(t, []string{
		"https://remote.example.test/.well-known/oauth-protected-resource/mcp",
		"https://first.example.test/.well-known/oauth-authorization-server",
		"https://first.example.test/.well-known/openid-configuration",
		"https://second.example.test/.well-known/oauth-authorization-server",
		"https://second.example.test/.well-known/openid-configuration",
	}, requests)
}

func TestDirectRemoteOAuthDiscoveryUsesOIDCCompatibleCandidate(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		switch request.URL.String() {
		case "https://remote.example.test/.well-known/oauth-protected-resource/mcp":
			return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":["https://issuer.example.test/path"]}`)
		case "https://issuer.example.test/.well-known/oauth-authorization-server/path":
			return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
		case "https://issuer.example.test/.well-known/openid-configuration/path":
			return directRemoteTestResponse(request, http.StatusOK, directRemoteIssuerDocument("https://issuer.example.test/path", `"registration_endpoint":"https://issuer.example.test/register"`))
		default:
			return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
		}
	})

	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, "available_dcr", result)
}

// A provider with no registration_endpoint that advertises Client ID Metadata
// Document support for public clients is set up automatically, not by hand.
func TestDirectRemoteOAuthDiscoveryReportsCIMDWithoutDCR(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		switch request.URL.String() {
		case "https://remote.example.test/.well-known/oauth-protected-resource/mcp":
			return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":["https://auth.example.test"]}`)
		case "https://auth.example.test/.well-known/oauth-authorization-server":
			return directRemoteTestResponse(request, http.StatusOK, `{"issuer":"https://auth.example.test","authorization_endpoint":"https://auth.example.test/authorize","token_endpoint":"https://auth.example.test/token","client_id_metadata_document_supported":true,"token_endpoint_auth_methods_supported":["none"],"code_challenge_methods_supported":["S256"]}`)
		default:
			return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
		}
	})

	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, "available_cimd", result)
}

// Attachment skips a server whose dynamic registration endpoint it cannot use
// and connects a later one, so discovery keeps checking past that server and
// reports it only when no later server can be attached.
func TestDirectRemoteOAuthDiscoveryPrefersAnAttachableLaterServer(t *testing.T) {
	t.Parallel()

	dashboardOnly := directRemoteIssuerDocument("https://first.example.test", `"registration_endpoint":"https://first.example.test/register","token_endpoint_auth_methods_supported":["none"]`)
	for _, test := range []struct {
		name       string
		second     string
		want       string
		attachable bool
	}{
		{name: "later server attachable", second: `"client_id_metadata_document_supported":true`, want: "available_cimd", attachable: true},
		{name: "no later server attachable", second: "", want: "available_dcr", attachable: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
				switch request.URL.String() {
				case "https://remote.example.test/.well-known/oauth-protected-resource/mcp":
					return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":["https://first.example.test","https://second.example.test"]}`)
				case "https://first.example.test/.well-known/oauth-authorization-server":
					return directRemoteTestResponse(request, http.StatusOK, dashboardOnly)
				case "https://second.example.test/.well-known/oauth-authorization-server":
					return directRemoteTestResponse(request, http.StatusOK, directRemoteIssuerDocument("https://second.example.test", test.second))
				default:
					return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
				}
			})

			result, attachable, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
			require.NoError(t, err)
			require.Equal(t, test.want, result)
			require.Equal(t, test.attachable, attachable)
		})
	}
}

func TestDirectRemoteAutomaticRegistration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		metadata   string
		want       string
		attachable bool
	}{
		{name: "dynamic registration", metadata: `{"registration_endpoint":"https://auth.example.test/register"}`, want: "available_dcr", attachable: true},
		{name: "dynamic registration preferred over CIMD", metadata: `{"registration_endpoint":"https://auth.example.test/register","client_id_metadata_document_supported":true}`, want: "available_dcr", attachable: true},
		{name: "CIMD without enumerated methods", metadata: `{"client_id_metadata_document_supported":true}`, want: "available_cimd", attachable: true},
		{name: "plain http registration endpoint", metadata: `{"registration_endpoint":"http://auth.example.test/register"}`, want: ""},
		{name: "relative registration endpoint", metadata: `{"registration_endpoint":"/register"}`, want: ""},
		{name: "dynamic registration without client_secret_basic prefers CIMD", metadata: `{"registration_endpoint":"https://auth.example.test/register","client_id_metadata_document_supported":true,"token_endpoint_auth_methods_supported":["none"]}`, want: "available_cimd", attachable: true},
		{name: "dynamic registration without client_secret_basic or CIMD", metadata: `{"registration_endpoint":"https://auth.example.test/register","token_endpoint_auth_methods_supported":["none"]}`, want: "available_dcr"},
		{name: "unusable registration endpoint falls back to CIMD", metadata: `{"registration_endpoint":"http://auth.example.test/register","client_id_metadata_document_supported":true}`, want: "available_cimd", attachable: true},
		{name: "CIMD refusing public clients", metadata: `{"client_id_metadata_document_supported":true,"token_endpoint_auth_methods_supported":["client_secret_basic"]}`, want: ""},
		{name: "neither", metadata: `{"token_endpoint_auth_methods_supported":["none"]}`, want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var document wellknown.IssuerDocument
			require.NoError(t, json.Unmarshal([]byte(test.metadata), &document))
			discovery, attachable := directRemoteAutomaticRegistration(wellknown.IssuerDiscoveryResult{Document: document}.Discovered())
			require.Equal(t, test.want, discovery)
			require.Equal(t, test.attachable, attachable)
		})
	}
}

func TestDirectRemoteOAuthDiscoveryReportsAvailableWithoutDCR(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		switch request.URL.String() {
		case "https://remote.example.test/.well-known/oauth-protected-resource/mcp":
			return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":["https://first.example.test","https://second.example.test"]}`)
		case "https://first.example.test/.well-known/oauth-authorization-server", "https://second.example.test/.well-known/oauth-authorization-server":
			return directRemoteTestResponse(request, http.StatusOK, directRemoteIssuerDocument("https://"+request.URL.Host, ""))
		default:
			return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
		}
	})

	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, "available", result)
}

func TestDirectRemoteOAuthDiscoveryReportsIncompleteWithoutAuthorizationMetadata(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
	})

	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, "incomplete", result)
}

func TestDirectRemoteOAuthDiscoveryPreservesAvailableResultWhenLaterProbeExhaustsBudget(t *testing.T) {
	t.Parallel()

	requests := 0
	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		requests++
		switch requests {
		case 1:
			return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":["https://issuer.example.test"]}`)
		case 2:
			return directRemoteTestResponse(request, http.StatusOK, directRemoteIssuerDocument("https://issuer.example.test", ""))
		default:
			t.Fatalf("request must not run after the budget is exhausted: %s", request.URL)
			return nil
		}
	})
	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 2}), "https://remote.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, "available", result)
	require.Equal(t, 2, requests)
}

func TestDirectRemoteOAuthDiscoveryPropagatesRequestBudgetExhaustion(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		t.Fatalf("request must not run after the budget is exhausted: %s", request.URL)
		return nil
	})
	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 0}), "https://remote.example.test/mcp")
	require.Empty(t, result)
	require.ErrorIs(t, err, ErrDirectRemoteUnavailable)
	require.Equal(t, SetupCategoryTemporarilyUnavailable, setupCategoryFromError(err))
}

func TestDirectRemoteOAuthDiscoveryPropagatesTransientMetadataStatus(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusNotImplemented, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 522} {
		client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
			return directRemoteTestResponse(request, status, `{}`)
		})
		result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
		require.Empty(t, result)
		require.ErrorIs(t, err, ErrDirectRemoteUnavailable)
		require.Equal(t, SetupCategoryTemporarilyUnavailable, setupCategoryFromError(err))
	}
}

func TestDirectRemoteOAuthDiscoveryKeepsNonTransientMissingMetadataIncomplete(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
	})
	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
	require.NoError(t, err)
	require.Equal(t, "incomplete", result)
}

func TestDirectRemoteOAuthDiscoveryPropagatesByteBudgetExhaustion(t *testing.T) {
	t.Parallel()

	client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
		t.Fatalf("request must not run after the byte budget is exhausted: %s", request.URL)
		return nil
	})
	result, _, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 0, requestsRemaining: 1}), "https://remote.example.test/mcp")
	require.Empty(t, result)
	require.ErrorIs(t, err, ErrDirectRemoteUnavailable)
	require.Equal(t, SetupCategoryTemporarilyUnavailable, setupCategoryFromError(err))
}

// Metadata is judged by the shared discovery rules, so inspection reports what
// identity provider attachment would find for the same server.
func TestDirectRemoteOAuthDiscoveryFollowsSharedDiscoveryRules(t *testing.T) {
	t.Parallel()

	const (
		pathResource    = "https://remote.example.test/.well-known/oauth-protected-resource/mcp"
		originResource  = "https://remote.example.test/.well-known/oauth-protected-resource"
		issuerMetadata  = "https://auth.example.test/.well-known/oauth-authorization-server"
		laterMetadata   = "https://later.example.test/.well-known/oauth-authorization-server"
		namesIssuer     = `{"authorization_servers":["https://auth.example.test"]}`
		namesBoth       = `{"authorization_servers":["https://auth.example.test","https://later.example.test"]}`
		registerMembers = `"registration_endpoint":"https://auth.example.test/register"`
	)
	type response struct {
		status      int
		contentType string
		body        string
		err         error
	}
	ok := func(body string) response { return response{status: http.StatusOK, body: body} }
	usable := ok(directRemoteIssuerDocument("https://auth.example.test", registerMembers))

	for _, test := range []struct {
		name        string
		responses   map[string]response
		want        string
		attachable  bool
		unavailable bool
	}{
		{
			name: "JSON served with another content type is read",
			responses: map[string]response{
				pathResource:   {status: http.StatusOK, contentType: "text/plain", body: namesIssuer},
				issuerMetadata: {status: http.StatusOK, contentType: "text/html", body: usable.body},
			},
			want: "available_dcr", attachable: true,
		},
		{
			name:      "path document without authorization servers is final",
			responses: map[string]response{pathResource: ok(`{}`), originResource: ok(namesIssuer), issuerMetadata: usable},
			want:      "incomplete",
		},
		{
			name:      "metadata for another issuer is refused",
			responses: map[string]response{pathResource: ok(namesIssuer), issuerMetadata: ok(directRemoteIssuerDocument("https://other.example.test", registerMembers))},
			want:      "available",
		},
		{
			name:      "metadata without endpoints is not usable",
			responses: map[string]response{pathResource: ok(namesIssuer), issuerMetadata: ok(`{"issuer":"https://auth.example.test",` + registerMembers + `}`)},
			want:      "available",
		},
		{
			name:      "request timeout status means nothing published",
			responses: map[string]response{pathResource: {status: http.StatusRequestTimeout}},
			want:      "incomplete",
		},
		{
			name:      "origin document is read after a path document fault",
			responses: map[string]response{pathResource: {status: http.StatusServiceUnavailable}, originResource: ok(namesIssuer), issuerMetadata: usable},
			want:      "available_dcr", attachable: true,
		},
		{
			name:        "path document fault outlives an absent origin document",
			responses:   map[string]response{pathResource: {status: http.StatusServiceUnavailable}},
			unavailable: true,
		},
		{
			name:        "issuer fault is temporary",
			responses:   map[string]response{pathResource: ok(namesIssuer), issuerMetadata: {status: http.StatusServiceUnavailable}},
			unavailable: true,
		},
		{
			name: "later issuer is used after an issuer fault",
			responses: map[string]response{
				pathResource:   ok(namesBoth),
				issuerMetadata: {status: http.StatusServiceUnavailable},
				laterMetadata:  ok(directRemoteIssuerDocument("https://later.example.test", `"client_id_metadata_document_supported":true`)),
			},
			want: "available_cimd", attachable: true,
		},
		{
			name:      "issuer publishing no metadata still names OAuth",
			responses: map[string]response{pathResource: ok(namesIssuer)},
			want:      "available",
		},
		{
			name: "issuer fault behind an unreachable location is temporary",
			responses: map[string]response{
				pathResource:   ok(namesIssuer),
				issuerMetadata: {err: &net.DNSError{IsNotFound: true}},
				"https://auth.example.test/.well-known/openid-configuration": {status: http.StatusServiceUnavailable},
			},
			unavailable: true,
		},
		{
			name:        "rate limited issuer is temporary",
			responses:   map[string]response{pathResource: ok(namesIssuer), issuerMetadata: {status: http.StatusTooManyRequests}},
			unavailable: true,
		},
		{
			name:        "issuer fault outranks a later unusable issuer",
			responses:   map[string]response{pathResource: ok(namesBoth), issuerMetadata: {status: http.StatusServiceUnavailable}},
			unavailable: true,
		},
		{
			name:      "no protected resource document",
			responses: map[string]response{},
			want:      "incomplete",
		},
		{
			name:      "unreachable issuer still names OAuth",
			responses: map[string]response{pathResource: ok(namesIssuer), issuerMetadata: {err: &net.DNSError{IsNotFound: true}}},
			want:      "available",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: directRemoteTestRoundTripper(func(request *http.Request) (*http.Response, error) {
				found, published := test.responses[request.URL.String()]
				if !published {
					return directRemoteTestResponse(request, http.StatusNotFound, `{}`), nil
				}
				if found.err != nil {
					return nil, found.err
				}
				result := directRemoteTestResponse(request, found.status, found.body)
				if found.contentType != "" {
					result.Header.Set("Content-Type", found.contentType)
				}
				return result, nil
			})}

			result, attachable, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: 4096, requestsRemaining: 8}), "https://remote.example.test/mcp")
			if test.unavailable {
				require.ErrorIs(t, err, ErrDirectRemoteUnavailable)
				require.Equal(t, SetupCategoryTemporarilyUnavailable, setupCategoryFromError(err))
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, test.want, result)
			require.Equal(t, test.attachable, attachable)
		})
	}
}

// A retry has the same budget, so exhausting it once an authorization server
// is named must not fail the inspection, nor downgrade a result already found.
func TestDirectRemoteOAuthDiscoveryBudgetExhaustionAfterNamingIssuer(t *testing.T) {
	t.Parallel()

	const (
		// remainingAfterHandshake is what server/discover and initialize, each
		// answered with a challenge, leave for metadata.
		remainingAfterHandshake = directRemoteProbeMaxRequests - 2
		bothServers             = `"https://first.example.test/tenant","https://second.example.test/tenant"`
		registration            = `"registration_endpoint":"https://first.example.test/register"`
	)
	otherIssuer := directRemoteIssuerDocument("https://other.example.test", "")
	for _, test := range []struct {
		name       string
		requests   int
		firstBody  string
		want       string
		attachable bool
	}{
		{name: "two servers with mismatched metadata", requests: remainingAfterHandshake, firstBody: otherIssuer, want: "available"},
		{name: "before any metadata is read", requests: 1, firstBody: otherIssuer, want: "available"},
		{name: "automatic setup already found", requests: 2, firstBody: directRemoteIssuerDocument("https://first.example.test/tenant", registration), want: "available_dcr", attachable: true},
		{name: "dashboard-only registration already found", requests: 2, firstBody: directRemoteIssuerDocument("https://first.example.test/tenant", registration+`,"token_endpoint_auth_methods_supported":["none"]`), want: "available_dcr"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requests := 0
			client := directRemoteTestClient(t, func(request *http.Request) *http.Response {
				requests++
				switch request.URL.String() {
				case "https://remote.example.test/.well-known/oauth-protected-resource/mcp":
					return directRemoteTestResponse(request, http.StatusOK, `{"authorization_servers":[`+bothServers+`]}`)
				case "https://first.example.test/.well-known/oauth-authorization-server/tenant":
					return directRemoteTestResponse(request, http.StatusOK, test.firstBody)
				case "https://second.example.test/.well-known/oauth-authorization-server/tenant":
					return directRemoteTestResponse(request, http.StatusOK, otherIssuer)
				default:
					return directRemoteTestResponse(request, http.StatusNotFound, `{}`)
				}
			})

			result, attachable, err := directRemoteOAuthDiscovery(t.Context(), testenv.NewLogger(t), clientWithDirectRemoteBudget(t, client, directRemoteResponseBudget{remaining: directRemoteProbeMaxBytes, requestsRemaining: test.requests}), "https://remote.example.test/mcp")
			require.NoError(t, err)
			require.Equal(t, test.want, result)
			require.Equal(t, test.attachable, attachable)
			require.Equal(t, test.requests, requests, "the budget must run out")
		})
	}
}

func directRemoteTestPolicy(t *testing.T) *guardian.Policy {
	t.Helper()
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{}, guardian.WithResolver(dns.NewMockResolver(dns.MockResolverConfig{
		LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("8.8.8.8")}, nil
		},
	})))
	require.NoError(t, err)
	return policy
}

func TestValidDirectRemoteRegistrationURLRequiresCanonicalForm(t *testing.T) {
	t.Parallel()

	require.True(t, validDirectRemoteRegistrationURL("https://example.test/mcp"))
	require.True(t, validDirectRemoteRegistrationURL("https://example.test/mcp?tenant=example"))
	require.False(t, validDirectRemoteRegistrationURL("https://Example.test/mcp"))
	require.False(t, validDirectRemoteRegistrationURL("https://example.test:443/mcp"))
}

type directRemoteTestRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip directRemoteTestRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func directRemoteTestClient(t *testing.T, response func(*http.Request) *http.Response) *http.Client {
	t.Helper()
	return &http.Client{Transport: directRemoteTestRoundTripper(func(request *http.Request) (*http.Response, error) {
		return response(request), nil
	})}
}

// directRemoteIssuerDocument is usable authorization server metadata for issuer
// with members, comma-separated JSON object members, added to it.
func directRemoteIssuerDocument(issuer, members string) string {
	if members != "" {
		members = "," + members
	}
	return fmt.Sprintf(`{"issuer":%q,"authorization_endpoint":%q,"token_endpoint":%q%s}`, issuer, issuer+"/authorize", issuer+"/token", members)
}

func directRemoteTestResponse(request *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    request,
	}
}

func clientWithDirectRemoteBudget(t *testing.T, client *http.Client, budget directRemoteResponseBudget) *http.Client {
	t.Helper()
	transport := &directRemoteRoundTripper{base: client.Transport, policy: directRemoteTestPolicy(t), ctx: t.Context(), budget: budget}
	return &http.Client{Transport: transport, CheckRedirect: transport.checkRedirect}
}

func TestDirectRemoteValidationTimeout(t *testing.T) {
	t.Parallel()
	for _, failAt := range []int{1, 2} {
		t.Run(fmt.Sprintf("lookup_%d", failAt), func(t *testing.T) {
			t.Parallel()
			var lookups atomic.Int32
			policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil, guardian.WithResolver(dns.NewMockResolver(dns.MockResolverConfig{
				LookupIPFunc: func(context.Context, string, string) ([]net.IP, error) {
					if lookups.Add(1) >= int32(failAt) {
						return nil, context.DeadlineExceeded
					}
					return []net.IP{net.ParseIP("8.8.8.8")}, nil
				},
			})))
			require.NoError(t, err)
			client := directRemoteTestClient(t, func(r *http.Request) *http.Response {
				t.Error("a validation timeout must prevent egress")
				return directRemoteTestResponse(r, http.StatusOK, `{}`)
			})
			_, err = NewGuardianDirectRemoteInspector(testenv.NewLogger(t), policy).inspect(t.Context(), "https://remote.example.test/mcp", client)
			require.Equal(t, SetupCategoryTimeout, setupCategoryFromError(err))
		})
	}
}
