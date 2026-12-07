package mcp_test

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/requestip"
)

// randomCallerAddr keeps each test in its own rate-limit bucket, since the
// buckets live in a Redis that parallel tests share.
func randomCallerAddr(t *testing.T) netip.Addr {
	t.Helper()
	var b [16]byte
	_, err := rand.Read(b[:])
	require.NoError(t, err)
	b[0], b[1] = 0x20, 0x01 // 2001::/16, a public unicast prefix
	return netip.AddrFrom16(b)
}

// TestOAuthCIMD_FirstFetchRateLimitedPerCallerAddress pins that one caller
// address can make /authorize fetch at most cimdFirstFetchRate unknown
// client_ids a minute. A refusal looks like any other failed fetch on the
// wire, costs no outbound request, and does not touch other addresses.
func TestOAuthCIMD_FirstFetchRateLimitedPerCallerAddress(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	redirectURI := "http://127.0.0.1:33418/callback"
	authorizeFrom := func(addr netip.Addr) *httptest.ResponseRecorder {
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {ds.clientID},
			"redirect_uri":          {redirectURI},
			"code_challenge":        {pkceChallenge(pkceVerifier(t))},
			"code_challenge_method": {"S256"},
		}
		req := httptest.NewRequest(http.MethodGet, "/mcp/"+toolset.McpSlug.String+"/authorize?"+q.Encode(), nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("mcpSlug", toolset.McpSlug.String)
		ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: addr, Source: requestip.SourceHeader})
		req = req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))
		w := httptest.NewRecorder()
		require.NoError(t, ti.service.HandleAuthorize(w, req))
		return w
	}

	// A failed fetch stores no row, so every attempt is a first fetch.
	ds.set(t, func(ds *cimdDocServer) { ds.status = http.StatusInternalServerError })
	prober := randomCallerAddr(t)
	for range 10 {
		w := authorizeFrom(prober)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	require.Equal(t, int64(10), ds.requests.Load())

	limited := authorizeFrom(prober)
	require.Equal(t, http.StatusBadRequest, limited.Code, limited.Body.String())
	require.Contains(t, limited.Body.String(), "the client metadata document could not be retrieved or is not valid")
	require.Equal(t, int64(10), ds.requests.Load(), "a limited caller must not cost an outbound fetch")

	// Another address in the same /64 shares the bucket.
	sibling := prober.As16()
	sibling[15] ^= 0xff
	w := authorizeFrom(netip.AddrFrom16(sibling))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, int64(10), ds.requests.Load(), "rotating within a /64 must not reset the limit")

	// Another address has its own bucket and reaches the now-healthy host.
	ds.set(t, func(ds *cimdDocServer) { ds.status = 0 })
	w = authorizeFrom(randomCallerAddr(t))
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	require.Equal(t, int64(11), ds.requests.Load())

	// The client now has a stored row, so the limited address is not
	// charged for it: only unknown client_ids spend tokens.
	w = authorizeFrom(prober)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
}
