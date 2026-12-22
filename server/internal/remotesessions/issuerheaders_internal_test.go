package remotesessions

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestStaticIssuerHeaderValidation(t *testing.T) {
	t.Parallel()
	for _, values := range []map[string]string{
		{"Authorization": "hidden"}, {"Cookie": "hidden"}, {"Host": "hidden"}, {"X-Forwarded-Host": "hidden"}, {"X-HTTP-Method-Override": "hidden"}, {"Transfer-Encoding": "hidden"}, {"X-Gram-Session": "hidden"}, {"X_Test": "hidden"}, {"X-Bad\r": "hidden"}, {"X-A": "hidden\n"}, {"X-Empty": " "}, {"X-Test": "hidden", "x-test": "other"}, {"X-Test": strings.Repeat("a", 4097)},
	} {
		_, err := newIssuerHeaders("https://issuer.example", values)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "hidden")
	}
	for _, raw := range []string{"http://issuer.example", "https://user@issuer.example", ""} {
		_, err := newIssuerHeaders(raw, map[string]string{"X-Test": "hidden"})
		require.Error(t, err)
	}
	var none issuerHeaders
	client := &http.Client{}
	wrapped, err := none.wrap(client)
	require.NoError(t, err)
	require.Same(t, client, wrapped)
}

func TestStaticIssuerHeadersAcceptGatewayNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"CF-Access-Client-Id", "Ocp-Apim-Subscription-Key", "Api-Key", "X-Api-Key"} {
		headers, err := newIssuerHeaders("https://issuer.example", map[string]string{name: "stored"})
		require.NoError(t, err, name)
		require.Equal(t, "stored", headers.values.Get(name))
	}
}

func TestStaticIssuerHeadersReserveNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"authorization", "Proxy-Authorization", "Cookie", "Set-Cookie", "DPoP",
		"Accept", "Accept-Encoding", "Content-Type", "Content-Length", "User-Agent",
		"Host", "Connection", "Transfer-Encoding", "Expect",
		"Forwarded", "X-Forwarded-For", "X-Real-IP", "X-Original-URL", "X-Envoy-Original-Path",
		"Gram-Key", "Speakeasy-AI-Key", "X-Gram-Tunnel-Id",
	} {
		_, err := newIssuerHeaders("https://issuer.example", map[string]string{name: "hidden"})
		require.ErrorContains(t, err, "cannot be a static header", name)
		require.NotContains(t, err.Error(), "hidden")
	}
}

func TestStaticIssuerHeadersScoped(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CF-Access-Client-Secret") != "stored" || r.Header.Get("Authorization") != "Basic client" {
			t.Error("missing infrastructure or client authentication")
		}
		http.Redirect(w, r, other.URL+"/redirect", http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()
	headers, err := newIssuerHeaders(upstream.URL+"/issuer", map[string]string{"CF-Access-Client-Secret": "stored"})
	require.NoError(t, err)
	require.NotContains(t, fmt.Sprintf("%v %#v", headers, headers), "stored")
	client, err := headers.wrap(upstream.Client())
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, upstream.URL+"/token", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Basic client")
	resp, err := client.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	require.Empty(t, req.Header.Get("CF-Access-Client-Secret"))
	require.Nil(t, upstream.Client().CheckRedirect)
	otherReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, other.URL+"/token", nil)
	require.NoError(t, err)
	resp, err = client.Do(otherReq)
	if resp != nil {
		require.NoError(t, resp.Body.Close())
	}
	require.ErrorContains(t, err, "issuer's own HTTPS host")
	require.False(t, reached.Load(), "another host is never contacted, by redirect or directly")
}

func TestStaticIssuerHeadersRefuseATransportThatCannotCarryThem(t *testing.T) {
	t.Parallel()
	headers, err := newIssuerHeaders("https://issuer.example", map[string]string{"X-Access-Key": "stored"})
	require.NoError(t, err)
	doer, err := headers.wrap(tunnelDoer{client: nil, tunnelID: ""})
	require.ErrorContains(t, err, "issuer headers cannot be sent")
	require.NotContains(t, err.Error(), "stored")
	require.Nil(t, doer)
}

func TestStaticIssuerHeadersRefreshMetadata(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("CF-Access-Client-Id") != "id" || r.Header.Get("CF-Access-Client-Secret") != "secret" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":"https://%[1]s","authorization_endpoint":"https://%[1]s/authorize","token_endpoint":"https://%[1]s/token","response_types_supported":["code"]}`, r.Host)
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{}, guardian.WithTLSRootCAs(roots))
	require.NoError(t, err)
	headers, err := newIssuerHeaders(server.URL, map[string]string{"CF-Access-Client-Id": "id", "CF-Access-Client-Secret": "secret"})
	require.NoError(t, err)
	params, _, err := refreshIssuerMetadata(t.Context(), testenv.NewLogger(t), policy, nil, nil, repo.RemoteSessionIssuer{Issuer: server.URL}, headers)
	require.NoError(t, err)
	require.Equal(t, server.URL+"/token", params.TokenEndpoint)
}

func TestStaticIssuerHeaderAuthority(t *testing.T) {
	t.Parallel()
	h, err := newIssuerHeaders("https://BÜCHER.example:443", map[string]string{"X-Test": "value"})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://xn--bcher-kva.example/keys", nil)
	require.NoError(t, err)
	require.True(t, h.matches(req))
	req.Host = "bücher.example:0443"
	require.True(t, h.matches(req))
	for _, invalid := range []string{"bücher.example:444", "bücher.example:", "bücher.example:65536", "user@bücher.example", "bücher.example/path", "bücher.example:bad"} {
		req.Host = invalid
		require.False(t, h.matches(req))
	}
	req.Host = ""
	req.URL.Host = "bücher.example:444"
	require.False(t, h.matches(req))
	require.True(t, strings.EqualFold("σ.example", "ς.example"))
	require.NotEqual(t, httpsAuthority("σ.example"), httpsAuthority("ς.example"))
	require.Equal(t, "[::1]:443", httpsAuthority("[::1]"))
}
