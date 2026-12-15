package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/requestip"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// nonRefillingRate never refills within a test, so a drained bucket stays
// drained however slowly the test runs.
func nonRefillingRate(burst int) ratelimit.Rate {
	return ratelimit.Rate{Tokens: 1, Interval: 24 * time.Hour, Burst: burst}
}

func withCaller(ctx context.Context, addr netip.Addr) context.Context {
	return requestip.WithContext(ctx, requestip.Result{Addr: addr, Source: requestip.SourceHeader})
}

// TestAuthorize_RateLimitedPerCallerAddress pins that every authorize route
// draws on one bucket per caller address, charged before anything is looked
// up, and that a refusal is a 429 page that never returns to the client.
func TestAuthorize_RateLimitedPerCallerAddress(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	const burst = 5
	ti.service.SetAuthorizeRate(t, redisClient, nonRefillingRate(burst))
	router := goahttp.NewMuxer()
	mcp.Attach(router, ti.service.Service, nil)
	authenticationHost := newAuthenticationHostHarness(t, ti).handler

	query := url.Values{"response_type": {"code"}, "client_id": {"unknown"}, "redirect_uri": {"https://client.example/cb"}, "state": {"s"}, "code_challenge": {"challenge"}, "code_challenge_method": {"S256"}}.Encode()
	type route struct {
		handler http.Handler
		host    string
		path    string
	}
	routes := []route{
		{router, "", "/mcp/missing-" + uuid.NewString()[:8] + "/authorize"},
		{router, "", "/oauth/usi/" + uuid.NewString() + "/authorize"},
		{router, "", "/mcp/gateway/missing-" + uuid.NewString()[:8] + "/authorize"},
		{router, "", "/mcp/gateway/missing-" + uuid.NewString()[:8] + "/projects/default/authorize"},
		{authenticationHost, "auth.example.com", "/mcp/missing-" + uuid.NewString()[:8] + "/authorize"},
	}
	get := func(r route, reqCtx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(reqCtx, http.MethodGet, r.path+"?"+query, nil)
		if r.host != "" {
			req.Host = r.host
		}
		w := httptest.NewRecorder()
		r.handler.ServeHTTP(w, req)
		return w
	}

	caller := withCaller(ctx, randomCallerAddr(t))
	for i := range burst {
		w := get(routes[i%len(routes)], caller)
		require.NotEqual(t, http.StatusTooManyRequests, w.Code, "request %d on %s", i, routes[i%len(routes)].path)
	}
	for _, r := range routes {
		w := get(r, caller)
		require.Equal(t, "rate_limit_exceeded", oauthtest.RequireAuthorizationErrorPage(t, w, http.StatusTooManyRequests).Code, r.path)
		require.NotEmpty(t, w.Header().Get("Retry-After"), r.path)
		require.Contains(t, w.Body.String(), "Too many sign-in attempts", r.path)
		// The refusal's public error ID, as in the refusal log.
		require.Regexp(t, `<dt class="text-eyebrow">Error ID</dt>\s*<dd[^>]*>[^<\s]+</dd>`, w.Body.String())
		require.NotContains(t, w.Body.String(), "client.example", r.path)
	}

	// Another address has its own bucket.
	require.NotEqual(t, http.StatusTooManyRequests, get(routes[0], withCaller(ctx, randomCallerAddr(t))).Code)
	// Public requests whose address did not resolve are not charged, so they
	// are not pooled into one shared bucket.
	unresolved := requestip.WithContext(ctx, requestip.Result{Addr: netip.Addr{}, Source: requestip.SourceUnknown})
	for i := range burst + 3 {
		require.NotEqual(t, http.StatusTooManyRequests, get(routes[i%len(routes)], unresolved).Code, "unresolved request %d", i)
	}
	// Nor are requests the public listener never resolved.
	require.NotEqual(t, http.StatusTooManyRequests, get(routes[0], ctx).Code)
}

// recordingMuxer records every route mounted on it.
type recordingMuxer struct {
	goahttp.Muxer
	routes []string
}

func (m *recordingMuxer) Handle(method, pattern string, handler http.HandlerFunc) {
	m.routes = append(m.routes, method+" "+pattern)
	m.Muxer.Handle(method, pattern, handler)
}

var routeParam = regexp.MustCompile(`\{[^}]*\}`)

// chargedRoutes sends one request to every route from an address whose bucket
// is already empty, and returns the routes that refused it.
func chargedRoutes(t *testing.T, ctx context.Context, handler http.Handler, host string, routes []string) []string {
	t.Helper()
	var charged []string
	for _, route := range routes {
		method, pattern, ok := strings.Cut(route, " ")
		require.True(t, ok)
		reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req := httptest.NewRequestWithContext(reqCtx, method, routeParam.ReplaceAllString(pattern, "x"), strings.NewReader(""))
		if host != "" {
			req.Host = host
		}
		w := httptest.NewRecorder()
		func() {
			// An uncharged handler may panic on the placeholder parameters;
			// reaching it at all means it was not refused.
			defer func() { _ = recover() }()
			handler.ServeHTTP(w, req)
		}()
		cancel()
		if w.Code == http.StatusTooManyRequests && strings.Contains(w.Body.String(), "Too many sign-in attempts") {
			charged = append(charged, route)
		}
	}
	slices.Sort(charged)
	return charged
}

// TestAuthorize_ChargedRoutes pins exactly which routes draw on the authorize
// limit, so a new route cannot be limited, or missed, silently.
func TestAuthorize_ChargedRoutes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	ti.service.SetAuthorizeRate(t, redisClient, nonRefillingRate(1))

	public := &recordingMuxer{Muxer: goahttp.NewMuxer(), routes: nil}
	mcp.Attach(public, ti.service.Service, nil)
	private := &recordingMuxer{Muxer: goahttp.NewMuxer(), routes: nil}
	mcp.AttachPrivate(private, ti.service.Service, nil)
	authenticationHost, err := mcp.NewAuthenticationHost(testAuthenticationHostURL, ti.serverURL, "test")
	require.NoError(t, err)
	mcp.AttachAuthenticationHost(authenticationHost, ti.service.Service)
	hostRoutes := mcp.AuthenticationHostRoutes(t, authenticationHost)
	hostHandler := authenticationHost.Middleware(http.NotFoundHandler())

	caller := withCaller(ctx, randomCallerAddr(t))
	drain := httptest.NewRecorder()
	public.ServeHTTP(drain, httptest.NewRequestWithContext(caller, http.MethodGet, "/mcp/x/authorize", nil))
	require.NotEqual(t, http.StatusTooManyRequests, drain.Code)

	gatewayAuthorize := []string{
		"GET /mcp/gateway/{mcpSlug}/authorize",
		"GET /mcp/gateway/{mcpSlug}/projects/{projectSlug}/authorize",
		"GET /mcp/{mcpSlug}/authorize",
		"GET /oauth/usi/{issuerID}/authorize",
	}
	// GET /mcp/gateway/authorize is either the authorize route of an endpoint
	// whose slug is "gateway" or the landing page of an organization gateway
	// named "authorize". It is charged before the lookup that tells them apart.
	require.Equal(t, append([]string{"GET /mcp/gateway/authorize"}, gatewayAuthorize...), chargedRoutes(t, caller, public, "", public.routes))
	require.Equal(t, gatewayAuthorize, chargedRoutes(t, caller, hostHandler, "auth.example.com", hostRoutes))
	require.Equal(t, []string{"GET /mcp/{mcpSlug}/authorize"}, chargedRoutes(t, caller, private, "", private.routes))

	// Steps after authorize are never charged.
	for _, route := range []string{
		"GET /mcp/idp_callback",
		"GET /mcp/remote_login_callback",
		"GET /mcp/{mcpSlug}/idp_callback",
		"GET /mcp/{mcpSlug}/connect",
		"POST /mcp/{mcpSlug}/connect",
		"GET /mcp/{mcpSlug}/connect/first-party",
		"POST /mcp/{mcpSlug}/register",
		"POST /mcp/{mcpSlug}/token",
		"POST /oauth/usi/{issuerID}/connect",
		"POST /oauth/usi/{issuerID}/token",
	} {
		require.Contains(t, public.routes, route)
	}
}

// TestAuthorize_GatewayPathChargedBeforeAnyLookup pins that
// /mcp/gateway/authorize charges the caller before looking anything up, and
// that a caller with budget gets what the route served before it was limited:
// with the "gateway" endpoint's issuer retired, full resolution fails and the
// request falls back to the organization gateway route.
func TestAuthorize_GatewayPathChargedBeforeAnyLookup(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, *authCtx.ProjectID)
	// Retired before the endpoint is attached, which deletion would refuse.
	_, err := usersessionsrepo.New(ti.conn).DeleteUserSessionIssuer(ctx, usersessionsrepo.DeleteUserSessionIssuerParams{ID: issuerID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	createMetaMcpEndpoint(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "gateway", issuerID)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	ti.service.SetAuthorizeRate(t, redisClient, nonRefillingRate(1))
	metadataService := mcpmetadata.NewService(ti.logger, ti.tracerProvider, testenv.NewMeterProvider(t), ti.conn, ti.sessionManager, ti.serverURL, ti.siteURL, ti.cacheAdapter, ti.authzEngine, ti.audit, nil)
	limited := goahttp.NewMuxer()
	mcp.Attach(limited, ti.service.Service, metadataService)
	unlimited := goahttp.NewMuxer()
	ti.service.SetAuthorizeLimiter(nil)
	mcp.Attach(unlimited, ti.service.Service, metadataService)

	get := func(router http.Handler, reqCtx context.Context) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(reqCtx, http.MethodGet, "/mcp/gateway/authorize?client_id=unknown", nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	caller := withCaller(ctx, randomCallerAddr(t))
	budgeted := get(limited, caller)
	unlimitedResponse := get(unlimited, ctx)
	require.Equal(t, unlimitedResponse.Code, budgeted.Code)
	require.Equal(t, unlimitedResponse.Header().Get("Content-Type"), budgeted.Header().Get("Content-Type"))
	// The organization gateway landing page; no organization is named "authorize".
	require.Equal(t, http.StatusNotFound, budgeted.Code)
	require.Contains(t, budgeted.Header().Get("Content-Type"), "text/html")
	require.Contains(t, budgeted.Body.String(), "<title>Server Not Found</title>")
	require.Contains(t, unlimitedResponse.Body.String(), "<title>Server Not Found</title>")

	// With the database gone, any lookup would fail; an exhausted caller is
	// refused before one runs.
	ti.conn.Close()
	refused := get(limited, caller)
	require.Equal(t, "rate_limit_exceeded", oauthtest.RequireAuthorizationErrorPage(t, refused, http.StatusTooManyRequests).Code)
}
