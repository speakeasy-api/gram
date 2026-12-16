package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oauth/wellknown"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

// An outbound login names the consent page it returns to only when that page
// is not the per-endpoint one on the resource origin, which outbound sessions
// rebuild and revalidate themselves.
func TestRemoteLoginConsentURL(t *testing.T) {
	t.Parallel()

	const (
		serverURL          = "https://gram.example"
		authenticationHost = "https://id.gram.example"
		stateID            = "state-1"
	)
	sharedIssuerID := uuid.New()
	sharedIssuer := serverURL + "/oauth/usi/" + sharedIssuerID.String()

	for _, tc := range []struct {
		name                  string
		authenticationHost    string
		useAuthenticationHost bool
		customDomain          bool
		shared                bool
		mintOrigin            string
		want                  string
	}{
		{name: "not opted in", authenticationHost: authenticationHost, mintOrigin: serverURL, want: ""},
		{name: "opted in", authenticationHost: authenticationHost, useAuthenticationHost: true, mintOrigin: serverURL, want: authenticationHost + "/mcp/billing/connect?state=" + stateID},
		{name: "opted in on a custom domain", authenticationHost: authenticationHost, useAuthenticationHost: true, customDomain: true, mintOrigin: "https://mcp.customer.example", want: ""},
		{name: "opted in on an extra platform host", authenticationHost: authenticationHost, useAuthenticationHost: true, mintOrigin: "https://app.other.example", want: ""},
		{name: "opted in over a private network", authenticationHost: authenticationHost, useAuthenticationHost: true, mintOrigin: "https://private.customer.internal", want: ""},
		{name: "opted in with the authentication host disabled", authenticationHost: "", useAuthenticationHost: true, mintOrigin: serverURL, want: ""},
		{name: "shared authorization server", authenticationHost: authenticationHost, shared: true, mintOrigin: serverURL, want: sharedIssuer + "/connect?state=" + stateID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			parsed, err := url.Parse(serverURL)
			require.NoError(t, err)
			service := &Service{
				aiCatalog: aivendorstest.NewStore(),
				serverURL: parsed, authenticationHostBaseURL: tc.authenticationHost}
			endpoint := &ResolvedMcpEndpoint{RouteBase: mcproute.MCP, Slug: "billing", useAuthenticationHost: tc.useAuthenticationHost, CustomDomainID: uuid.NullUUID{UUID: uuid.New(), Valid: tc.customDomain}}
			if tc.shared {
				endpoint.sharedAuthorizationServer = &sharedAuthorizationServer{issuerID: sharedIssuerID, issuer: sharedIssuer}
				endpoint.sharedResource = &sharedResource{origin: requestorigin.Origin{Surface: requestorigin.SurfacePlatform, BaseURL: tc.mintOrigin}}
			}
			state := AuthnChallengeState{ID: stateID, Endpoint: EndpointRef{BaseURL: tc.mintOrigin}}

			got, err := service.remoteLoginConsentURL(endpoint, state)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// A flow started on the MCP host for an issuer that opts in to the
// authentication host moves there, and a request already on the
// authentication host never redirects, even when its base URLs differ in form.
func TestRedirectToAuthorizationServer(t *testing.T) {
	t.Parallel()

	const (
		serverURL          = "https://gram.example"
		authenticationHost = "https://id.gram.example"
		path               = "/mcp/billing/authorize?client_id=client"
	)

	for _, tc := range []struct {
		name               string
		arrivedOn          string
		wantRedirectTarget string
	}{
		{name: "MCP host", arrivedOn: "", wantRedirectTarget: authenticationHost + path},
		{name: "authentication host", arrivedOn: authenticationHost, wantRedirectTarget: ""},
		{name: "authentication host with a trailing slash", arrivedOn: authenticationHost + "/", wantRedirectTarget: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			parsed, err := url.Parse(serverURL)
			require.NoError(t, err)
			service := &Service{
				aiCatalog: aivendorstest.NewStore(),
				serverURL: parsed, authenticationHostBaseURL: authenticationHost}
			endpoint := &ResolvedMcpEndpoint{RouteBase: mcproute.MCP, Slug: "billing", useAuthenticationHost: true}

			ctx := requestorigin.WithContext(t.Context(), requestorigin.Origin{Surface: requestorigin.SurfacePlatform, BaseURL: serverURL})
			if tc.arrivedOn != "" {
				ctx = context.WithValue(ctx, authenticationHostContextKey{}, tc.arrivedOn)
			}
			w := httptest.NewRecorder()
			redirected := service.redirectToAuthorizationServer(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil), endpoint)

			require.Equal(t, tc.wantRedirectTarget != "", redirected)
			require.Equal(t, tc.wantRedirectTarget, w.Header().Get("Location"))
		})
	}
}

// routeParamPattern matches a chi route parameter, with or without a regular
// expression.
var routeParamPattern = regexp.MustCompile(`\{[^}]+\}`)

// authenticationHostRouteCORS is the CORS decision for every route the
// authentication host mounts, keyed by method and chi pattern: the method a
// public route is readable with from any origin, or "" for a route that gets
// no CORS policy.
func authenticationHostRouteCORS() map[string]string {
	routes := map[string]string{
		http.MethodGet + " /mcp/consent-page-{hash}.js":  "",
		http.MethodGet + " /mcp/consent-tools-{hash}.js": "",
		http.MethodGet + " /mcp/consent-fonts/{file}":    "",
	}
	authorizationServer := func(metadata []string, base string, firstParty bool) {
		for _, path := range metadata {
			routes[http.MethodGet+" "+path] = http.MethodGet
		}
		for _, endpoint := range []string{"/register", "/token", "/revoke"} {
			routes[http.MethodPost+" "+base+endpoint] = http.MethodPost
		}
		for _, route := range []string{
			http.MethodGet + " " + base + "/authorize",
			http.MethodGet + " " + base + "/connect",
			http.MethodPost + " " + base + "/connect",
			http.MethodPost + " " + base + "/connect/remote-session",
			http.MethodPost + " " + base + "/connect/mcp",
			http.MethodDelete + " " + base + "/connect/mcp",
		} {
			routes[route] = ""
		}
		if firstParty {
			routes[http.MethodGet+" "+base+"/connect/first-party"] = ""
		}
	}
	authorizationServer([]string{wellknown.OAuthAuthorizationServerPath + PublicServerRoute}, PublicServerRoute, true)
	authorizationServer([]string{wellknown.OAuthAuthorizationServerPath + OrganizationGatewayRoute}, OrganizationGatewayRoute, true)
	authorizationServer([]string{wellknown.OAuthAuthorizationServerPath + ProjectGatewayRoute}, ProjectGatewayRoute, true)
	authorizationServer([]string{
		wellknown.OAuthAuthorizationServerPath + sharedAuthorizationServerPattern,
		sharedAuthorizationServerPattern + wellknown.OAuthAuthorizationServerPath,
	}, sharedAuthorizationServerPattern, false)

	// An endpoint whose slug is "gateway" shares these paths with the
	// organization gateway's routes.
	shadowed := "/" + mcproute.OrganizationGateway.String()
	for _, endpoint := range []string{"/register", "/token", "/revoke"} {
		routes[http.MethodPost+" "+shadowed+endpoint] = http.MethodPost
	}
	routes[http.MethodPost+" "+shadowed+"/connect"] = ""
	return routes
}

// Every route mounted on the authentication host has an explicit CORS
// decision, and gets it. Walking the host's own router means a route added to
// it without a decision fails here, as does a decision for a route the host no
// longer mounts.
func TestAuthenticationHostRoutesCORS(t *testing.T) {
	t.Parallel()

	serverURL, err := url.Parse("https://gram.example")
	require.NoError(t, err)
	host, err := NewAuthenticationHost("https://id.gram.example", serverURL, "test")
	require.NoError(t, err)
	AttachAuthenticationHost(host, browserTestService(t))
	handler := middleware.CORSMiddleware("prod", serverURL.String(), nil, nil, middleware.WithAuthenticationHost(host.Matches))(host.Middleware(http.NotFoundHandler()))

	expected := authenticationHostRouteCORS()
	mounted := make(map[string]bool, len(expected))
	err = chi.Walk(host.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		key := method + " " + route
		mounted[key] = true
		public, ok := expected[key]
		if !ok {
			t.Errorf("route %s has no CORS decision", key)
			return nil
		}
		path := routeParamPattern.ReplaceAllString(route, "example")

		t.Run(key, func(t *testing.T) {
			t.Parallel()

			req := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "https://id.gram.example"+path, nil)
			req.Header.Set("Origin", "https://client.example")
			req.Header.Set("Access-Control-Request-Method", method)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			require.Equal(t, http.StatusNoContent, w.Code)
			require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
			if public != "" {
				require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
				require.Equal(t, public, w.Header().Get("Access-Control-Allow-Methods"))
			} else {
				require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
				require.Empty(t, w.Header().Get("Access-Control-Allow-Methods"))
			}
		})
		return nil
	})
	require.NoError(t, err)
	for key := range expected {
		require.True(t, mounted[key], "route %s has a CORS decision but is not mounted", key)
	}
}
