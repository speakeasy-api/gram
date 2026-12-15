package auth_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// testLoginRate never refills during a test, so spending the burst always
// leaves the bucket empty however slowly the requests run.
var testLoginRate = ratelimit.Rate{Tokens: 1, Interval: 24 * time.Hour, Burst: 3}

// loginLimiterSetup says whether and when the test sets the login limiter.
type loginLimiterSetup int

const (
	noLoginLimiter loginLimiterSetup = iota
	loginLimiterBeforeAttach
	loginLimiterAfterAttach
)

func newLoginLimitedMux(t *testing.T, setup loginLimiterSetup) http.Handler {
	t.Helper()

	_, instance := newTestAuthService(t, defaultMockUserInfo())
	setLimiter := func() {
		redisClient, err := infra.NewRedisClient(t, 0)
		require.NoError(t, err)
		name := "dashboard_login_test_" + uuid.NewString()
		instance.service.SetLoginLimiter(ratelimit.New(ratelimit.NewRedisStore(redisClient), name, testLoginRate, ratelimit.WithKey(ratelimit.ByResolvedCallerIP)))
	}
	if setup == loginLimiterBeforeAttach {
		setLimiter()
	}
	mux := goahttp.NewMuxer()
	auth.Attach(mux, instance.service)
	if setup == loginLimiterAfterAttach {
		setLimiter()
	}
	return mux
}

// loginResponse is a response read in full, its body closed.
type loginResponse struct {
	status  int
	header  http.Header
	cookies []*http.Cookie
	body    string
}

func serveFrom(t *testing.T, handler http.Handler, addr, target string) loginResponse {
	t.Helper()

	return serveWithFetchMetadata(t, handler, addr, target, "", "")
}

// serveWithFetchMetadata sends Sec-Fetch-Site and Sec-Fetch-Mode when non-empty.
func serveWithFetchMetadata(t *testing.T, handler http.Handler, addr, target, site, mode string) loginResponse {
	t.Helper()

	ctx := requestip.WithContext(t.Context(), requestip.Result{Addr: netip.MustParseAddr(addr), Source: requestip.SourceHeader})
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	if mode != "" {
		req.Header.Set("Sec-Fetch-Mode", mode)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return loginResponse{status: res.StatusCode, header: res.Header, cookies: res.Cookies(), body: string(body)}
}

func requireLoginRedirect(t *testing.T, res loginResponse) {
	t.Helper()

	require.Equal(t, http.StatusTemporaryRedirect, res.status)
	require.Contains(t, res.header.Get("Location"), "/authorize")
	require.Empty(t, res.header.Get("Retry-After"))
	var binding string
	for _, cookie := range res.cookies {
		if cookie.Name == auth.NonceBindingCookie {
			binding = cookie.Value
		}
	}
	require.NotEmpty(t, binding, "a sign-in start binds its nonce to the browser")
}

func requireLoginRefused(t *testing.T, res loginResponse) {
	t.Helper()

	require.Equal(t, http.StatusTooManyRequests, res.status)
	retryAfter, err := strconv.Atoi(res.header.Get("Retry-After"))
	require.NoError(t, err)
	require.Positive(t, retryAfter)
}

func spendLoginBurst(t *testing.T, handler http.Handler, addr string) {
	t.Helper()

	for range testLoginRate.Burst {
		requireLoginRedirect(t, serveFrom(t, handler, addr, "/rpc/auth.login"))
	}
}

func TestDashboardLoginBudget(t *testing.T) {
	t.Parallel()

	require.Equal(t, ratelimit.Rate{Tokens: 20, Interval: time.Minute, Burst: 40}, ratelimit.DashboardLoginRate)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	limiter := ratelimit.NewEntryPoints(redisClient, testenv.NewMeterProvider(t), testenv.NewLogger(t)).DashboardLogin
	require.NotNil(t, limiter)
	res, err := limiter.Peek(t.Context(), "test-"+uuid.NewString())
	require.NoError(t, err)
	require.True(t, res.Allowed)
	require.Equal(t, 40, res.Remaining)
}

func TestLoginRateLimit(t *testing.T) {
	t.Parallel()

	t.Run("refuses past the burst with a page and no redirect", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, loginLimiterBeforeAttach)
		spendLoginBurst(t, mux, "203.0.113.10")

		sentinel := "sentinel" + strings.ReplaceAll(uuid.NewString(), "-", "")
		target := "/rpc/auth.login?" + url.Values{"redirect": {"/" + sentinel}, "partner_code": {sentinel}}.Encode()
		res := serveFrom(t, mux, "203.0.113.10", target)
		requireLoginRefused(t, res)
		require.Equal(t, "text/html; charset=utf-8", res.header.Get("Content-Type"))
		require.Equal(t, "no-store", res.header.Get("Cache-Control"))
		require.Equal(t, "no-cache", res.header.Get("Pragma"))
		require.Empty(t, res.header.Get("Location"))
		require.Empty(t, res.cookies, "a refused sign-in start must not bind a nonce")

		body := res.body
		require.Contains(t, body, "Too many sign-in attempts")
		require.Contains(t, body, "There have been too many sign-in attempts.")
		require.Contains(t, body, "Wait a few seconds, then try again.")
		require.NotContains(t, body, "<a ")
		require.NotContains(t, body, "auth.login")
		require.NotContains(t, body, sentinel)
		for name, values := range res.header {
			for _, value := range values {
				require.NotContains(t, value, sentinel, "header %s", name)
			}
		}
	})

	t.Run("another address keeps its own budget", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, loginLimiterBeforeAttach)
		spendLoginBurst(t, mux, "203.0.113.20")
		requireLoginRefused(t, serveFrom(t, mux, "203.0.113.20", "/rpc/auth.login"))

		requireLoginRedirect(t, serveFrom(t, mux, "198.51.100.20", "/rpc/auth.login"))
	})

	t.Run("other auth endpoints are not charged or refused", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, loginLimiterBeforeAttach)
		for range testLoginRate.Burst + 1 {
			res := serveFrom(t, mux, "203.0.113.30", "/rpc/auth.callback")
			require.Equal(t, http.StatusTemporaryRedirect, res.status)
		}
		spendLoginBurst(t, mux, "203.0.113.30")

		res := serveFrom(t, mux, "203.0.113.30", "/rpc/auth.callback")
		require.Equal(t, http.StatusTemporaryRedirect, res.status)
		require.Contains(t, res.header.Get("Location"), "signin_error=")
		require.Empty(t, res.header.Get("Retry-After"))
	})

	t.Run("no limiter limits nothing", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, noLoginLimiter)
		for range testLoginRate.Burst + 1 {
			requireLoginRedirect(t, serveFrom(t, mux, "203.0.113.40", "/rpc/auth.login"))
		}
	})

	t.Run("a limiter set after Attach still applies", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, loginLimiterAfterAttach)
		spendLoginBurst(t, mux, "203.0.113.50")

		requireLoginRefused(t, serveFrom(t, mux, "203.0.113.50", "/rpc/auth.login"))
	})

	t.Run("the charge comes before payload validation", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, loginLimiterBeforeAttach)
		invalid := "/rpc/auth.login?partner_code=" + strings.Repeat("a", 81)
		require.Equal(t, http.StatusBadRequest, serveFrom(t, mux, "198.51.100.60", invalid).status)

		spendLoginBurst(t, mux, "203.0.113.60")
		requireLoginRefused(t, serveFrom(t, mux, "203.0.113.60", invalid))
	})

	t.Run("cross-site subresource requests are refused without a charge", func(t *testing.T) {
		t.Parallel()

		mux := newLoginLimitedMux(t, loginLimiterBeforeAttach)
		for _, mode := range []string{"no-cors", "cors", "same-origin", "websocket"} {
			for range testLoginRate.Burst + 1 {
				res := serveWithFetchMetadata(t, mux, "203.0.113.70", "/rpc/auth.login", "cross-site", mode)
				require.Equal(t, http.StatusForbidden, res.status, mode)
				require.Empty(t, res.header.Get("Retry-After"))
				require.Empty(t, res.header.Get("Location"))
				require.Empty(t, res.cookies)
			}
		}
		spendLoginBurst(t, mux, "203.0.113.70")
		requireLoginRefused(t, serveFrom(t, mux, "203.0.113.70", "/rpc/auth.login"))
	})

	t.Run("navigations and same-site requests are charged as before", func(t *testing.T) {
		t.Parallel()

		for _, metadata := range []struct{ site, mode string }{
			{"cross-site", "navigate"},
			{"same-site", "cors"},
			{"same-origin", "no-cors"},
			{"none", "navigate"},
			{"cross-site", ""},
		} {
			mux := newLoginLimitedMux(t, loginLimiterBeforeAttach)
			for range testLoginRate.Burst {
				requireLoginRedirect(t, serveWithFetchMetadata(t, mux, "203.0.113.80", "/rpc/auth.login", metadata.site, metadata.mode))
			}
			requireLoginRefused(t, serveWithFetchMetadata(t, mux, "203.0.113.80", "/rpc/auth.login", metadata.site, metadata.mode))
		}
	})
}
