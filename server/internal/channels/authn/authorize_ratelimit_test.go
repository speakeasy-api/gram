package authn

import (
	"context"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestOAuthAuthorizeRateLimitedPerCallerAddress(t *testing.T) {
	t.Parallel()
	pg, clone, err := testenv.NewTestPostgres(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pg.Terminate(context.Background())) })
	redisContainer, newRedis, err := testenv.NewTestRedis(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, redisContainer.Terminate(context.Background())) })
	redisClient, err := newRedis(t, 0)
	require.NoError(t, err)

	limiter := ratelimit.NewEntryPoints(redisClient, testenv.NewMeterProvider(t), testenv.NewLogger(t)).Authorize
	for _, tc := range []struct {
		name    string
		limiter *ratelimit.Limiter
	}{{"limited", limiter}, {"no limiter", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, err := clone(t, "channels_authorize_limit")
			require.NoError(t, err)
			f := newOAuthFixture(t, db, func(c *Config) { c.AuthorizeLimiter = tc.limiter })
			query := authorizationQuery("unknown-client").Encode()
			send := func(method string, addr netip.Addr) *httptest.ResponseRecorder {
				ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: addr, Source: requestip.SourceHeader})
				w := httptest.NewRecorder()
				f.mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, testOrigin+"/channels/oauth/authorize?"+query, nil))
				return w
			}

			caller := randomCallerAddr(t)
			for range ratelimit.AuthorizeRate.Burst {
				require.NotEqual(t, http.StatusTooManyRequests, send(http.MethodGet, caller).Code)
			}
			var refused *httptest.ResponseRecorder
			for range 10 {
				if w := send(http.MethodGet, caller); w.Code == http.StatusTooManyRequests {
					refused = w
					break
				}
			}
			if tc.limiter == nil {
				require.Nil(t, refused)
				return
			}
			require.NotNil(t, refused, "caller was never limited")
			require.Equal(t, "rate_limit_exceeded", oauthtest.RequireAuthorizationErrorPage(t, refused, http.StatusTooManyRequests).Code)
			require.NotEmpty(t, refused.Header().Get("Retry-After"))
			require.Contains(t, refused.Body.String(), "Too many sign-in attempts")
			// The refusal's public error ID, as in the refusal log.
			require.Regexp(t, `<dt class="text-eyebrow">Error ID</dt>\s*<dd[^>]*>[^<\s]+</dd>`, refused.Body.String())

			require.NotEqual(t, http.StatusTooManyRequests, send(http.MethodGet, randomCallerAddr(t)).Code)
		})
	}
}

// Consent submissions are not authorization starts: a valid one from an
// address whose bucket is empty completes normally.
func TestOAuthConsentNotChargedToAuthorizeLimit(t *testing.T) {
	t.Parallel()
	pg, clone, err := testenv.NewTestPostgres(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pg.Terminate(context.Background())) })
	redisContainer, newRedis, err := testenv.NewTestRedis(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, redisContainer.Terminate(context.Background())) })
	redisClient, err := newRedis(t, 0)
	require.NoError(t, err)
	db, err := clone(t, "channels_consent_limit")
	require.NoError(t, err)

	// One token that never refills, so the bucket stays empty for the test.
	limiter := ratelimit.New(ratelimit.NewRedisStore(redisClient), "authorize_test", ratelimit.Rate{Tokens: 1, Interval: 24 * time.Hour, Burst: 1}, ratelimit.WithKey(ratelimit.ByResolvedCallerIP))
	f := newOAuthFixture(t, db, func(c *Config) { c.AuthorizeLimiter = limiter })
	fields, proof := f.challenge(t, f.register(t))

	caller := requestip.WithContext(t.Context(), requestip.Result{Addr: randomCallerAddr(t), Source: requestip.SourceHeader})
	send := func(req *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, req)
		return w
	}
	authorize := testOrigin + "/channels/oauth/authorize?" + authorizationQuery("unknown-client").Encode()
	require.NotEqual(t, http.StatusTooManyRequests, send(httptest.NewRequestWithContext(caller, http.MethodGet, authorize, nil)).Code)
	require.Equal(t, http.StatusTooManyRequests, send(httptest.NewRequestWithContext(caller, http.MethodGet, authorize, nil)).Code)

	consent := httptest.NewRequestWithContext(caller, http.MethodPost, testOrigin+"/channels/oauth/authorize", strings.NewReader(fields.Encode()))
	consent.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	consent.Header.Set("Origin", testOrigin)
	consent.AddCookie(proof)
	consented := send(consent)
	require.Equal(t, http.StatusSeeOther, consented.Code, consented.Body.String())
	location, err := url.Parse(consented.Header().Get("Location"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(location.String(), testRedirect+"?"), location.String())
	require.NotEmpty(t, location.Query().Get("code"))
	require.Equal(t, "opaque-client-state", location.Query().Get("state"))
}

func randomCallerAddr(t *testing.T) netip.Addr {
	t.Helper()
	var b [16]byte
	_, err := rand.Read(b[:])
	require.NoError(t, err)
	b[0], b[1] = 0x20, 0x01
	return netip.AddrFrom16(b)
}
