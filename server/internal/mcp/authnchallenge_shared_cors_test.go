package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestSharedAuthorizationServer_ConsentHeadersPreserveClientRedirects(t *testing.T) {
	t.Parallel()

	for _, redirectURI := range clientRedirectURIs {
		for _, action := range []string{"approve", "deny"} {
			t.Run(action+"/"+redirectURI, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestMCPService(t)
				f := seedSharedIssuer(t, ctx, ti)
				client, err := usersessions_repo.New(ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
					UserSessionIssuerID:     f.issuer.ID,
					ClientID:                "redirect-client",
					ClientName:              "Redirect client",
					RedirectUris:            []string{redirectURI},
					TokenEndpointAuthMethod: oauthwire.AuthMethodNone,
				})
				require.NoError(t, err)
				f.client = client

				authorized := sharedAuthorize(t, ctx, ti, f, pkceChallenge(pkceVerifier(t)), f.resource(ti, f.slugA))
				require.Equal(t, http.StatusFound, authorized.Code)
				consentURL, err := url.Parse(authorized.Header().Get("Location"))
				require.NoError(t, err)
				stateID := consentURL.Query().Get(oauthwire.ParamState)
				state, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
				require.NoError(t, err)

				handler := middleware.CORSMiddleware("prod", ti.serverURL.String(), nil, nil)(oops.ErrHandle(ti.logger, ti.service.HandleSharedConsent))
				page := httptest.NewRecorder()
				req := sharedRequest(ctx, http.MethodGet, consentURL.String(), f.issuer.ID.String(), nil)
				for _, cookie := range authorized.Result().Cookies() {
					req.AddCookie(cookie)
				}
				req.Header.Set("Origin", "https://client.example")
				handler.ServeHTTP(page, req)
				requireUnframeableConsentPage(t, page)

				form := url.Values{oauthwire.ParamState: {stateID}, "csrf_token": {state.CSRFToken}, "action": {action}}
				posted := httptest.NewRecorder()
				req = sharedRequest(ctx, http.MethodPost, f.issuerURL+"/connect", f.issuer.ID.String(), strings.NewReader(form.Encode()))
				for _, cookie := range authorized.Result().Cookies() {
					req.AddCookie(cookie)
				}
				handler.ServeHTTP(posted, req)
				require.Equal(t, http.StatusSeeOther, posted.Code, posted.Body.String())
				location, err := url.Parse(posted.Header().Get("Location"))
				require.NoError(t, err)
				require.Equal(t, "client-state", location.Query().Get(oauthwire.ParamState))
				if action == "approve" {
					require.NotEmpty(t, location.Query().Get(oauthwire.ParamCode))
				} else {
					require.Equal(t, oautherr.CodeAccessDenied, location.Query().Get(oauthwire.ParamError))
				}
				location.RawQuery = ""
				require.Equal(t, redirectURI, location.String())
			})
		}
	}
}

func TestAuthenticationHostSharedAuthorizationServer_CORS(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedSharedIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti).withCORS()
	setIssuerMode(t, ctx, ti, f.issuer.ID, string(authserver.ModeShared), authenticationHostSharedIssuerURL(f.issuer.ID.String()))
	base := authserver.SharedPath(f.issuer.ID)

	for _, tc := range []struct {
		path   string
		method string
		status int
		origin string
	}{
		{"/.well-known/oauth-authorization-server" + base, http.MethodGet, http.StatusOK, "*"},
		{base + "/.well-known/oauth-authorization-server", http.MethodGet, http.StatusOK, "*"},
		{base + "/token", http.MethodPost, http.StatusBadRequest, "*"},
		{base + "/revoke", http.MethodPost, http.StatusBadRequest, "*"},
		{base + "/register", http.MethodPost, http.StatusBadRequest, "*"},
		{base + "/authorize", http.MethodGet, http.StatusBadRequest, ""},
		{base + "/connect", http.MethodGet, http.StatusBadRequest, ""},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()

			for _, method := range []string{http.MethodOptions, tc.method} {
				req := httptest.NewRequestWithContext(ctx, method, testAuthenticationHostURL+tc.path, nil)
				req.Header.Set("Origin", "https://client.example")
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Access-Control-Request-Method", tc.method)
				w := harness.serveRequest("auth.example.com", req)

				require.Equal(t, tc.origin, w.Header().Get("Access-Control-Allow-Origin"))
				require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
				if method == http.MethodOptions {
					require.Equal(t, http.StatusNoContent, w.Code)
				} else {
					require.Equal(t, tc.status, w.Code, w.Body.String())
				}
			}
		})
	}
}

// clientRedirectURIs are the native client redirect URIs a consent decision
// must return to: a loopback interface and a private-use URI scheme.
var clientRedirectURIs = []string{"http://127.0.0.1:45678/callback", "example-client://oauth/callback"}

// requirePublicOAuthCORS asserts the response is readable from any origin
// without credentials.
func requirePublicOAuthCORS(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()

	require.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(t, w.Header().Get("Access-Control-Allow-Credentials"))
}

// requireNoCORS asserts the response carries no CORS policy.
func requireNoCORS(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()

	for name := range w.Header() {
		require.False(t, strings.HasPrefix(name, "Access-Control-"), "unexpected CORS header %s", name)
	}
}

// requireUnframeableConsentPage asserts w is a rendered consent page that refuses
// framing and carries no CORS policy.
func requireUnframeableConsentPage(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	require.Equal(t, "frame-ancestors 'none'", w.Header().Get("Content-Security-Policy"))
	require.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	requireNoCORS(t, w)
}

// crossOriginRequest is a request to the authentication host from a browser
// page on another origin.
func crossOriginRequest(t *testing.T, method, path, contentType string, body string, cookies ...*http.Cookie) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Origin", "https://client.example")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	return req
}

// authenticationHostBrowserFlow runs a native client's browser flow against
// the authorization server rooted at base on the authentication host, through
// the production CORS middleware: dynamic registration, authorization, the
// consent page and the consent decision, then the code exchange when approved.
func authenticationHostBrowserFlow(t *testing.T, ctx context.Context, ti *testInstance, harness authenticationHostHarness, base, issuer, resource, redirectURI, action string) {
	t.Helper()

	registered := harness.serveRequest("auth.example.com", crossOriginRequest(t, http.MethodPost, base+"/register", "application/json", `{"client_name":"native client","redirect_uris":["`+redirectURI+`"],"token_endpoint_auth_method":"none"}`))
	require.Equal(t, http.StatusCreated, registered.Code, registered.Body.String())
	requirePublicOAuthCORS(t, registered)
	var registration struct {
		ClientID string `json:"client_id"`
	}
	require.NoError(t, json.Unmarshal(registered.Body.Bytes(), &registration))

	verifier := pkceVerifier(t)
	query := url.Values{
		"response_type":         {"code"},
		oauthwire.ParamClientID: {registration.ClientID},
		"redirect_uri":          {redirectURI},
		oauthwire.ParamState:    {"client-state"},
		"code_challenge":        {pkceChallenge(verifier)},
		"code_challenge_method": {"S256"},
	}
	if resource != "" {
		query.Set(oauthwire.ParamResource, resource)
	}
	authorized := harness.serveRequest("auth.example.com", crossOriginRequest(t, http.MethodGet, base+"/authorize?"+query.Encode(), "", ""))
	require.Equal(t, http.StatusFound, authorized.Code, authorized.Body.String())
	requireNoCORS(t, authorized)
	consentURL, err := url.Parse(authorized.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, testAuthenticationHostURL+base+"/connect", consentURL.Scheme+"://"+consentURL.Host+consentURL.Path)
	stored, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+consentURL.Query().Get(oauthwire.ParamState))
	require.NoError(t, err)
	cookies := authorized.Result().Cookies()

	requireUnframeableConsentPage(t, harness.serveRequest("auth.example.com", crossOriginRequest(t, http.MethodGet, consentURL.RequestURI(), "", "", cookies...)))

	form := url.Values{oauthwire.ParamState: {stored.ID}, "csrf_token": {stored.CSRFToken}, "action": {action}}
	decided := harness.serveRequest("auth.example.com", crossOriginRequest(t, http.MethodPost, base+"/connect", "application/x-www-form-urlencoded", form.Encode(), cookies...))
	require.Equal(t, http.StatusSeeOther, decided.Code, decided.Body.String())
	requireNoCORS(t, decided)
	location, err := url.Parse(decided.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "client-state", location.Query().Get(oauthwire.ParamState))
	require.Equal(t, issuer, location.Query().Get("iss"))
	code := location.Query().Get(oauthwire.ParamCode)
	if action == "approve" {
		require.NotEmpty(t, code)
	} else {
		require.Empty(t, code)
		require.Equal(t, oautherr.CodeAccessDenied, location.Query().Get(oauthwire.ParamError))
	}
	location.RawQuery = ""
	require.Equal(t, redirectURI, location.String())
	require.False(t, harness.passedThrough.Load())
	if action != "approve" {
		return
	}

	exchange := url.Values{
		oauthwire.ParamGrantType: {oauthwire.GrantTypeAuthorizationCode},
		oauthwire.ParamCode:      {code},
		"redirect_uri":           {redirectURI},
		oauthwire.ParamClientID:  {registration.ClientID},
		"code_verifier":          {verifier},
	}
	exchanged := harness.serveRequest("auth.example.com", crossOriginRequest(t, http.MethodPost, base+"/token", "application/x-www-form-urlencoded", exchange.Encode()))
	require.Equal(t, http.StatusOK, exchanged.Code, exchanged.Body.String())
	requirePublicOAuthCORS(t, exchanged)
	require.Equal(t, issuer, accessTokenClaims(t, exchanged.Body.Bytes())["iss"])
	require.False(t, harness.passedThrough.Load())
}

// A native client signs in through a shared authorization server on the
// authentication host from start to finish, and either consent decision
// returns to its loopback or private-use scheme redirect URI.
func TestAuthenticationHostSharedAuthorizationServer_BrowserFlowCORS(t *testing.T) {
	t.Parallel()

	for _, redirectURI := range clientRedirectURIs {
		for _, action := range []string{"approve", "deny"} {
			t.Run(action+"/"+redirectURI, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestMCPService(t)
				f := seedSharedIssuer(t, ctx, ti)
				issuerURL := authenticationHostSharedIssuerURL(f.issuer.ID.String())
				setIssuerMode(t, ctx, ti, f.issuer.ID, string(authserver.ModeShared), issuerURL)
				harness := newAuthenticationHostHarness(t, ti).withCORS()

				authenticationHostBrowserFlow(t, ctx, ti, harness, authserver.SharedPath(f.issuer.ID), issuerURL, f.resource(ti, f.slugA), redirectURI, action)
			})
		}
	}
}

// The same flow through an MCP server's own authorization server, for an
// issuer that opts in to the authentication host.
func TestAuthenticationHostEndpointAuthorizationServer_BrowserFlowCORS(t *testing.T) {
	t.Parallel()

	for _, redirectURI := range clientRedirectURIs {
		for _, action := range []string{"approve", "deny"} {
			t.Run(action+"/"+redirectURI, func(t *testing.T) {
				t.Parallel()

				ctx, ti := newTestMCPService(t)
				f := seedAuthenticationHostEndpointIssuer(t, ctx, ti)
				harness := newAuthenticationHostHarness(t, ti).withCORS()

				authenticationHostBrowserFlow(t, ctx, ti, harness, "/mcp/"+f.slugA, testAuthenticationHostURL+"/mcp/"+f.slugA, "", redirectURI, action)
			})
		}
	}
}

// An MCP server's own authorization server on the authentication host answers
// actual requests, errors and preflights with the shared OAuth CORS policy,
// and the same routes on the MCP host keep the platform policy.
func TestAuthenticationHostEndpointAuthorizationServer_CORS(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedAuthenticationHostEndpointIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti).withCORS()
	base := "/mcp/" + f.slugA

	for _, tc := range []struct {
		path   string
		method string
		status int
		public bool
	}{
		{"/.well-known/oauth-authorization-server" + base, http.MethodGet, http.StatusOK, true},
		{base + "/token", http.MethodPost, http.StatusBadRequest, true},
		{base + "/revoke", http.MethodPost, http.StatusBadRequest, true},
		{base + "/register", http.MethodPost, http.StatusBadRequest, true},
		{base + "/authorize", http.MethodGet, http.StatusBadRequest, false},
		{base + "/connect", http.MethodGet, http.StatusBadRequest, false},
		{base + "/connect", http.MethodPost, http.StatusBadRequest, false},
		{"/.well-known/oauth-authorization-server/mcp/gateway/missing-org", http.MethodGet, http.StatusNotFound, true},
		{"/mcp/gateway/missing-org/token", http.MethodPost, http.StatusNotFound, true},
		{"/mcp/gateway/missing-org/projects/missing-project/register", http.MethodPost, http.StatusNotFound, true},
		{"/mcp/gateway/missing-org/authorize", http.MethodGet, http.StatusNotFound, false},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			t.Parallel()

			for _, method := range []string{http.MethodOptions, tc.method} {
				req := crossOriginRequest(t, method, tc.path, "application/x-www-form-urlencoded", "")
				req.Header.Set("Access-Control-Request-Method", tc.method)
				w := harness.serveRequest("auth.example.com", req)

				if tc.public {
					requirePublicOAuthCORS(t, w)
					require.Equal(t, tc.method, w.Header().Get("Access-Control-Allow-Methods"))
				} else {
					requireNoCORS(t, w)
				}
				if method == http.MethodOptions {
					require.Equal(t, http.StatusNoContent, w.Code)
				} else {
					require.Equal(t, tc.status, w.Code, w.Body.String())
				}
			}

			onMCPHost := harness.serveRequest(ti.serverURL.Host, crossOriginRequest(t, tc.method, tc.path, "application/x-www-form-urlencoded", ""))
			require.Equal(t, http.StatusTeapot, onMCPHost.Code, "the MCP host serves its own routes")
			if strings.HasPrefix(tc.path, "/.well-known/") {
				require.Equal(t, "*", onMCPHost.Header().Get("Access-Control-Allow-Origin"))
			} else {
				require.Equal(t, ti.serverURL.String(), onMCPHost.Header().Get("Access-Control-Allow-Origin"))
				require.Equal(t, "true", onMCPHost.Header().Get("Access-Control-Allow-Credentials"))
			}
		})
	}
}
