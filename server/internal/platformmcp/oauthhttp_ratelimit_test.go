package platformmcp

import (
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	platformoauth "github.com/speakeasy-api/gram/server/internal/platformmcp/oauth"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const unknownClientAuthorizePath = "/platform-mcp/authorize?response_type=code&client_id=unknown&redirect_uri=http%3A%2F%2F127.0.0.1%3A3000%2Fcallback&code_challenge=challenge&code_challenge_method=S256"

func TestOAuthHTTPAuthorizeRateLimitedPerCallerAddress(t *testing.T) {
	t.Parallel()

	redisClient, err := platformMCPInfra.NewRedisClient(t, 0)
	require.NoError(t, err)
	base, err := url.Parse("https://gram.example")
	require.NoError(t, err)
	service, err := NewOAuthHTTP(OAuthHTTPConfig{
		AICatalog:        aivendorstest.NewStore(),
		BaseURL:          base,
		Cache:            &memoryCache{values: map[string]any{}},
		Store:            platformoauth.NewInMemoryStore(),
		Identity:         testIdentity{},
		Gate:             allowGate{},
		Authorizer:       allowAuthorizer{},
		Organizations:    testOrganizationSelector{organizations: []OrganizationOption{{ID: "org-1", Name: "Organization one"}}},
		Signer:           sessiontokens.NewSigner("test-key"),
		Encryption:       testEncryption(t),
		AuthorizeLimiter: ratelimit.NewEntryPoints(redisClient, testenv.NewMeterProvider(t), testenv.NewLogger(t)).Authorize,
	})
	require.NoError(t, err)
	mux := goahttp.NewMuxer()
	service.Attach(mux)

	get := func(addr netip.Addr) *httptest.ResponseRecorder {
		ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: addr, Source: requestip.SourceHeader})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "https://gram.example"+unknownClientAuthorizePath, nil))
		return w
	}

	caller := randomPublicAddr(t)
	for range ratelimit.AuthorizeRate.Burst {
		require.NotEqual(t, http.StatusTooManyRequests, get(caller).Code)
	}
	var refused *httptest.ResponseRecorder
	for range 10 {
		if w := get(caller); w.Code == http.StatusTooManyRequests {
			refused = w
			break
		}
	}
	require.NotNil(t, refused, "caller was never limited")
	require.Equal(t, "rate_limit_exceeded", oauthtest.RequireAuthorizationErrorPage(t, refused, http.StatusTooManyRequests).Code)
	require.NotEmpty(t, refused.Header().Get("Retry-After"))
	require.Contains(t, refused.Body.String(), "Too many sign-in attempts")
	// The refusal's public error ID, as in the refusal log.
	require.Regexp(t, `<dt class="text-eyebrow">Error ID</dt>\s*<dd[^>]*>[^<\s]+</dd>`, refused.Body.String())

	require.NotEqual(t, http.StatusTooManyRequests, get(randomPublicAddr(t)).Code)
}

func TestOAuthHTTPAuthorizeWithoutLimiterAllows(t *testing.T) {
	t.Parallel()

	mux := goahttp.NewMuxer()
	newTestOAuthHTTP(t).Attach(mux)
	caller := randomPublicAddr(t)
	for range ratelimit.AuthorizeRate.Burst + 1 {
		ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: caller, Source: requestip.SourceHeader})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "https://gram.example"+unknownClientAuthorizePath, nil))
		require.Equal(t, "invalid_client", oauthtest.RequireAuthorizationErrorPage(t, w, http.StatusBadRequest).Code)
	}
}

func randomPublicAddr(t *testing.T) netip.Addr {
	t.Helper()
	var b [16]byte
	_, err := rand.Read(b[:])
	require.NoError(t, err)
	b[0], b[1] = 0x20, 0x01
	return netip.AddrFrom16(b)
}
