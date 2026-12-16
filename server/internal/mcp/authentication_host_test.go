package mcp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const testAuthenticationHostURL = "https://auth.example.com"

// authenticationHostHarness is the authentication host middleware in front of
// a next handler that records whether a request fell through to the main mux.
type authenticationHostHarness struct {
	handler            http.Handler
	passedThrough      *atomic.Bool
	authenticationHost *mcp.AuthenticationHost
	serverURL          string
}

func newAuthenticationHostHarness(t *testing.T, ti *testInstance) authenticationHostHarness {
	t.Helper()

	authenticationHost, err := mcp.NewAuthenticationHost(testAuthenticationHostURL, ti.serverURL, "test")
	require.NoError(t, err)
	mcp.AttachAuthenticationHost(authenticationHost, ti.service.Service)

	var passed atomic.Bool
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		passed.Store(true)
		w.WriteHeader(http.StatusTeapot)
	})
	return authenticationHostHarness{handler: authenticationHost.Middleware(next), passedThrough: &passed, authenticationHost: authenticationHost, serverURL: ti.serverURL.String()}
}

// withCORS puts the production CORS middleware in front of the harness, above
// the authentication host as the server mounts it.
func (h authenticationHostHarness) withCORS() authenticationHostHarness {
	h.handler = middleware.CORSMiddleware("prod", h.serverURL, nil, nil, middleware.WithAuthenticationHost(h.authenticationHost.Matches))(h.handler)
	return h
}

func (h authenticationHostHarness) serve(t *testing.T, method, host, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	return h.serveRequest(host, req)
}

// serveRequest serves req through the harness, addressed to host.
func (h authenticationHostHarness) serveRequest(host string, req *http.Request) *httptest.ResponseRecorder {
	req.Host = host
	w := httptest.NewRecorder()
	h.handler.ServeHTTP(w, req)
	return w
}

func authenticationHostTokenURL(mcpSlug string) string {
	return testAuthenticationHostURL + "/mcp/" + mcpSlug + "/token"
}

// useAuthenticationHost opts an issuer in to announcing the authentication
// host.
func useAuthenticationHost(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, issuerID uuid.UUID) {
	t.Helper()

	updated, err := testrepo.New(ti.conn).SetUserSessionIssuerUseAuthenticationHostFixture(ctx, testrepo.SetUserSessionIssuerUseAuthenticationHostFixtureParams{
		UseAuthenticationHost: true,
		IssuerID:              issuerID,
		OrganizationID:        organizationID,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), updated, "the issuer must exist in this organization")
}

func wellKnownRequest(t *testing.T, prefix, mcpSlug string) *http.Request {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, prefix+mcpSlug, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
}

// fetchProtectedResourceMetadata reads the RFC 9728 document served on the MCP
// host.
func fetchProtectedResourceMetadata(t *testing.T, ti *testInstance, mcpSlug string) map[string]any {
	t.Helper()

	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleGetProtectedResource(w, wellKnownRequest(t, "/.well-known/oauth-protected-resource/mcp/", mcpSlug)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	return meta
}

func requireNotFound(t *testing.T, err error) {
	t.Helper()

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeNotFound, shareable.Code)
}

func accessTokenClaims(t *testing.T, body []byte) map[string]any {
	t.Helper()

	var resp map[string]any
	require.NoError(t, json.Unmarshal(body, &resp))
	accessToken, ok := resp["access_token"].(string)
	require.True(t, ok, "token response must carry an access_token: %s", string(body))
	parts := strings.Split(accessToken, ".")
	require.Len(t, parts, 3)
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var claims map[string]any
	require.NoError(t, json.Unmarshal(payload, &claims))
	return claims
}

// mcpHostRoot is the endpoint's canonical URL on the MCP host: its resource.
func mcpHostRoot(ti *testInstance, mcpSlug string) string {
	return strings.TrimSuffix(ti.serverURL.String(), "/") + "/mcp/" + mcpSlug
}

// For an issuer that opts in, a client assertion naming the token URL on the
// authentication host authenticates a token request sent there, and the
// session it mints carries the authentication host issuer and the MCP host's
// resource.
func TestAuthenticationHost_AuthenticationHostAudienceAccepted(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String
	authIssuer := testAuthenticationHostURL + "/mcp/" + slug

	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	form := withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, authenticationHostTokenURL(slug)))
	form.Set("resource", mcpHostRoot(ti, slug))
	w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", form)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.False(t, harness.passedThrough.Load())
	require.Equal(t, authIssuer, accessTokenClaims(t, w.Body.Bytes())["iss"])

	// The issuer stays the other half of the accepted pair.
	code, verifier = seedAuthorizationCode(t, ctx, ti, toolset, client)
	w = harness.serve(t, http.MethodPost, "auth.example.com:443", "/mcp/"+slug+"/token", withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, authIssuer)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Metadata, served on the authentication host, advertises its token URL.
	w = harness.serve(t, http.MethodGet, "auth.example.com", "/.well-known/oauth-authorization-server/mcp/"+slug, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	require.Equal(t, authenticationHostTokenURL(slug), meta["token_endpoint"])
}

// The authentication host serves no route for an issuer that has not opted
// in: to that issuer it is a host that does not exist.
func TestAuthenticationHost_IssuerNotOptedInIsNotServed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	signer := newAssertionSigner(t)
	assertionClient := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, assertionClient)
	form := withAssertion(codeGrantForm(assertionClient, code, verifier), signer.assertion(t, assertionClient.ClientID, authenticationHostTokenURL(slug)))
	w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", form)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	w = harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/revoke", url.Values{"token": {"x"}, "client_id": {client.ClientID}})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// The clientless workload grant is refused by the host guard too: an
	// issuer that has not opted in is not served here at all, so the grant
	// never runs and cannot answer invalid_grant.
	w = harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", url.Values{
		"grant_type": {workloadGrantJWTBearer},
		"assertion":  {"not.a.token"},
		"resource":   {strings.TrimSuffix(ti.serverURL.String(), "/") + "/mcp/" + slug},
	})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	authorize := url.Values{
		"response_type":         {"code"},
		"client_id":             {client.ClientID},
		"redirect_uri":          {client.RedirectUris[0]},
		"code_challenge":        {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"},
		"code_challenge_method": {"S256"},
	}
	w = harness.serve(t, http.MethodGet, "auth.example.com", "/mcp/"+slug+"/authorize?"+authorize.Encode(), nil)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.False(t, harness.passedThrough.Load())
}

// On the authentication host the accepted audiences are exactly the issuer and
// the authentication host's own token URL; nothing else on either host
// verifies.
func TestAuthenticationHost_OtherAudiencesRefused(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	for _, aud := range []string{
		mcpHostRoot(ti, slug),
		mcpHostRoot(ti, slug) + "/token",
		testAuthenticationHostURL,
		testAuthenticationHostURL + "/mcp/" + slug + "/revoke",
		testAuthenticationHostURL + "/mcp/" + slug + "/token/",
		authenticationHostTokenURL(slug) + "?x=1",
	} {
		code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
		w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, aud)))
		require.Equal(t, http.StatusBadRequest, w.Code, "aud %q: %s", aud, w.Body.String())
		require.Contains(t, w.Body.String(), "invalid_client")
	}

	// The authentication host's URL is not an audience on the MCP host.
	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	w := postForm(t, ti, slug, "token", withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, authenticationHostTokenURL(slug))))
	requireInvalidClient(t, w, http.StatusBadRequest)
}

// The canonical resource is the MCP host's, so a resource naming the
// authentication host matches nothing.
func TestAuthenticationHost_ResourceStaysOnMCPHost(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	form := withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, authenticationHostTokenURL(slug)))
	form.Set("resource", testAuthenticationHostURL+"/mcp/"+slug)
	w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", form)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_target")
}

// authenticationHostIDJAGUpstreamIssuer is the outbound identity provider that
// signs ID-JAG assertions in the authentication host tests.
const authenticationHostIDJAGUpstreamIssuer = "https://identity.example.test"

// authenticationHostIDJAGFixture is an MCP server whose issuer has an ID-JAG
// trust link and opts in to the authentication host.
type authenticationHostIDJAGFixture struct {
	ti       *testInstance
	signer   idJAGTestAssertion
	harness  authenticationHostHarness
	slug     string
	clientID string
}

func newAuthenticationHostIDJAGFixture(t *testing.T) authenticationHostIDJAGFixture {
	t.Helper()

	ctx, ti, signer, jwksURL := newIDJAGTestService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	issuer := createTrustedIDJAGIssuer(t, ctx, ti, authCtx.ActiveOrganizationID, authenticationHostIDJAGUpstreamIssuer, jwksURL)
	toolset = setToolsetIssuer(t, ctx, ti.conn, *authCtx.ProjectID, toolset, issuer.ID)
	client := seedCIMDClient(t, ctx, ti, issuer.ID, codexCIMDClientID)
	seedIDJAGDirectoryUser(t, ctx, ti, authCtx.ActiveOrganizationID)
	seedPrincipalMCPConnectGrant(t, ctx, ti, authCtx.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, mockidp.MockUserID), toolset.ID)
	useAuthenticationHost(t, ctx, ti, authCtx.ActiveOrganizationID, issuer.ID)

	return authenticationHostIDJAGFixture{
		ti:       ti,
		signer:   signer,
		harness:  newAuthenticationHostHarness(t, ti),
		slug:     toolset.McpSlug.String,
		clientID: client.ClientID,
	}
}

// exchange sends the token endpoint on the authentication host an ID-JAG
// addressed to audience.
func (f authenticationHostIDJAGFixture) exchange(t *testing.T, audience string) *httptest.ResponseRecorder {
	t.Helper()

	assertion := f.signer.sign(t, authenticationHostIDJAGUpstreamIssuer, audience, mcpHostRoot(f.ti, f.slug), f.clientID, mockidp.MockUserEmail, uuid.NewString())
	return f.harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+f.slug+"/token", url.Values{
		oauthwire.ParamGrantType: {oauthwire.GrantTypeJWTBearer},
		oauthwire.ParamClientID:  {f.clientID},
		oauthwire.ParamAssertion: {assertion},
	})
}

// The ID-JAG exchange on the authentication host accepts an assertion
// addressed to the issuer the metadata announces there, and binds the session
// to the MCP host's resource.
func TestAuthenticationHost_IDJAGExchangeAddressedToIssuer(t *testing.T) {
	t.Parallel()

	f := newAuthenticationHostIDJAGFixture(t)
	authIssuer := testAuthenticationHostURL + "/mcp/" + f.slug

	w := f.exchange(t, authIssuer)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	claims := accessTokenClaims(t, w.Body.Bytes())
	require.Equal(t, authIssuer, claims["iss"])
	require.Equal(t, []any{mcpHostRoot(f.ti, f.slug)}, claims["aud"])
}

// An ID-JAG addressed to the resource rather than the issuer is refused once
// the issuer has moved to the authentication host.
func TestAuthenticationHost_IDJAGExchangeRefusesResourceAudience(t *testing.T) {
	t.Parallel()

	f := newAuthenticationHostIDJAGFixture(t)

	w := f.exchange(t, mcpHostRoot(f.ti, f.slug))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, oautherr.CodeInvalidGrant, decodeSharedTokenResponse(t, w).Error)
}

// A JWT bearer request presenting no client reaches the workload grant on the
// authentication host and is refused on the assertion, not turned away as
// unsupported_grant_type by the host.
func TestAuthenticationHost_ClientlessAssertionGrantReachesClientlessBranch(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", "header.payload.signature")
	form.Set("resource", "http://0.0.0.0/mcp/"+slug)
	w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", form)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_grant")
	require.NotContains(t, w.Body.String(), "unsupported_grant_type")
}

// MCP traffic, protected-resource metadata and anything outside the
// authorization server never answer on the authentication host.
func TestAuthenticationHost_NonAuthorizationServerRoutesNotFound(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	for _, route := range []struct{ method, path string }{
		{http.MethodPost, "/mcp/" + slug},
		{http.MethodGet, "/mcp/" + slug},
		{http.MethodDelete, "/mcp/" + slug},
		{http.MethodGet, "/mcp/" + slug + "/token"},
		{http.MethodGet, "/mcp/" + slug + "/install"},
		{http.MethodGet, "/.well-known/oauth-protected-resource/mcp/" + slug},
		{http.MethodGet, "/mcp/idp_callback"},
		{http.MethodGet, "/mcp/idp_callback/0190a6f8-5b2c-7d3e-8f41-2a6b9c0d1e2f"},
		{http.MethodGet, "/mcp/remote_login_callback"},
		{http.MethodGet, "/mcp/remote_login_bind"},
		{http.MethodPost, "/rpc/auth.info"},
		{http.MethodGet, "/"},
	} {
		w := harness.serve(t, route.method, "auth.example.com", route.path, nil)
		require.Equal(t, http.StatusNotFound, w.Code, "%s %s", route.method, route.path)
	}
	require.False(t, harness.passedThrough.Load())
}

// An issuer that has not opted in keeps its authorization server metadata on
// the MCP host. Serving it on the authentication host would hand clients a
// document whose issuer does not match the URL it came from.
func TestAuthenticationHost_IssuerNotOptedInKeepsMetadataOnMCPHost(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	w := harness.serve(t, http.MethodGet, "auth.example.com", "/.well-known/oauth-authorization-server/mcp/"+slug, nil)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	advertisedIssuer, _ := fetchAdvertisedIssuer(t, ctx, ti, slug)
	require.Equal(t, strings.TrimSuffix(ti.serverURL.String(), "/")+"/mcp/"+slug, advertisedIssuer)
	require.Equal(t, []any{advertisedIssuer}, fetchProtectedResourceMetadata(t, ti, slug)["authorization_servers"])
}

// An issuer that opts in announces the authentication host everywhere a
// client learns its issuer, while the resource stays on the MCP host.
func TestAuthenticationHost_OptedInIssuerAnnouncesAuthenticationHost(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String
	authIssuer := testAuthenticationHostURL + "/mcp/" + slug

	w := harness.serve(t, http.MethodGet, "auth.example.com", "/.well-known/oauth-authorization-server/mcp/"+slug, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	require.Equal(t, authIssuer, meta["issuer"])
	require.Equal(t, authIssuer+"/authorize", meta["authorization_endpoint"])
	require.Equal(t, authIssuer+"/token", meta["token_endpoint"])
	require.Equal(t, authIssuer+"/register", meta["registration_endpoint"])
	require.Equal(t, authIssuer+"/revoke", meta["revocation_endpoint"])

	prm := fetchProtectedResourceMetadata(t, ti, slug)
	require.Equal(t, strings.TrimSuffix(ti.serverURL.String(), "/")+"/mcp/"+slug, prm["resource"])
	require.Equal(t, []any{authIssuer}, prm["authorization_servers"])
}

// fetchMCPHostAuthorizationServerMetadata reads the RFC 8414 document served
// on the MCP host.
func fetchMCPHostAuthorizationServerMetadata(t *testing.T, ti *testInstance, mcpSlug string) map[string]any {
	t.Helper()

	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleGetAuthorizationServer(w, wellKnownRequest(t, "/.well-known/oauth-authorization-server/mcp/", mcpSlug)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	return meta
}

// After an issuer opts in, the MCP host keeps serving a document under the
// issuer it announced before, so a client that recorded that issuer can
// rediscover it. Every URL it names is on the MCP host, and it offers only the
// grants that work against that issuer.
func TestAuthenticationHost_OptedInMCPHostServesRecordedIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := toolset.McpSlug.String
	newAuthenticationHostHarness(t, ti)
	recordedIssuer, _ := fetchAdvertisedIssuer(t, ctx, ti, slug)
	require.Equal(t, mcpHostRoot(ti, slug), recordedIssuer)

	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)

	meta := fetchMCPHostAuthorizationServerMetadata(t, ti, slug)
	require.Equal(t, recordedIssuer, meta["issuer"])
	require.Equal(t, recordedIssuer+"/authorize", meta["authorization_endpoint"])
	require.Equal(t, recordedIssuer+"/token", meta["token_endpoint"])
	require.Equal(t, recordedIssuer+"/register", meta["registration_endpoint"])
	require.Equal(t, recordedIssuer+"/revoke", meta["revocation_endpoint"])
	require.Equal(t, []any{oauthwire.GrantTypeAuthorizationCode, oauthwire.GrantTypeRefreshToken}, meta["grant_types_supported"])
	require.NotContains(t, meta, "authorization_grant_profiles_supported")
	require.NotEmpty(t, meta["response_types_supported"])

	// Protected resource metadata still sends new clients to the
	// authentication host.
	prm := fetchProtectedResourceMetadata(t, ti, slug)
	require.Equal(t, []any{testAuthenticationHostURL + "/mcp/" + slug}, prm["authorization_servers"])
}

// A client that signed in before its issuer opted in refreshes at the token
// endpoint its recorded metadata names, and the session it gets carries the
// issuer's current issuer.
func TestAuthenticationHost_OptedInRefreshesAtRecordedTokenEndpoint(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := toolset.McpSlug.String
	refreshToken := seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	newAuthenticationHostHarness(t, ti)

	w := postRefreshGrant(t, ti, slug, client.ClientID, refreshToken, mcpHostRoot(ti, slug))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, testAuthenticationHostURL+"/mcp/"+slug, accessTokenClaims(t, w.Body.Bytes())["iss"])
}

// A private_key_jwt client holding the MCP host's metadata signs for the issuer
// it names, which the MCP host's token and revocation endpoints accept. The
// authentication host issuer is accepted there too.
func TestAuthenticationHost_OptedInMCPHostAcceptsRecordedIssuerAudience(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String
	recordedIssuer, ok := fetchMCPHostAuthorizationServerMetadata(t, ti, slug)["issuer"].(string)
	require.True(t, ok)

	for _, aud := range []string{recordedIssuer, testAuthenticationHostURL + "/mcp/" + slug} {
		form := url.Values{}
		form.Set("grant_type", oauthwire.GrantTypeRefreshToken)
		form.Set("refresh_token", seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil))
		form.Set("client_id", client.ClientID)
		w := postForm(t, ti, slug, "token", withAssertion(form, signer.assertion(t, client.ClientID, aud)))
		require.Equal(t, http.StatusOK, w.Code, "aud %q: %s", aud, w.Body.String())
	}

	form := url.Values{}
	form.Set("token", seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil))
	form.Set("token_type_hint", "refresh_token")
	form.Set("client_id", client.ClientID)
	w := postForm(t, ti, slug, "revoke", withAssertion(form, signer.assertion(t, client.ClientID, recordedIssuer)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// The recorded issuer is the root of the MCP server a request addresses, so an
// assertion signed for one server's recorded issuer does not authenticate at
// another server of the same issuer, even for the same client.
func TestAuthenticationHost_OptedInRecordedIssuerAudienceIsPerServer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	first, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	second, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	second = setToolsetIssuer(t, ctx, ti.conn, second.ProjectID, second, issuer.ID)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	newAuthenticationHostHarness(t, ti)

	form := url.Values{}
	form.Set("grant_type", oauthwire.GrantTypeRefreshToken)
	form.Set("refresh_token", seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil))
	form.Set("client_id", client.ClientID)
	w := postForm(t, ti, second.McpSlug.String, "token", withAssertion(form, signer.assertion(t, client.ClientID, mcpHostRoot(ti, first.McpSlug.String))))
	requireInvalidClient(t, w, http.StatusBadRequest)
}

// An MCP server moved onto a shared issuer that opts in to the authentication
// host keeps answering under the issuer its clients recorded, and sessions
// consolidated onto that issuer refresh there.
func TestAuthenticationHost_SharedOptedInMCPHostServesRecordedIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := toolset.McpSlug.String
	refreshToken := seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil)
	setIssuerMode(t, ctx, ti, issuer.ID, string(authserver.ModeShared), "")
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	newAuthenticationHostHarness(t, ti)

	meta := fetchMCPHostAuthorizationServerMetadata(t, ti, slug)
	require.Equal(t, mcpHostRoot(ti, slug), meta["issuer"])
	require.Equal(t, mcpHostRoot(ti, slug)+"/token", meta["token_endpoint"])

	prm := fetchProtectedResourceMetadata(t, ti, slug)
	require.Equal(t, []any{authenticationHostSharedIssuerURL(issuer.ID.String())}, prm["authorization_servers"])

	w := postRefreshGrant(t, ti, slug, client.ClientID, refreshToken, mcpHostRoot(ti, slug))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// A private_key_jwt client of a server moved onto a shared issuer that opts in
// to the authentication host keeps authenticating at the MCP host token and
// revocation endpoints its recorded metadata names, signing for the recorded
// issuer or for the token URL that metadata advertises. Those are the
// server's own authorization server, not the shared one, so the issuer alias
// applies.
func TestAuthenticationHost_SharedOptedInMCPHostAcceptsRecordedIssuerAudience(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := toolset.McpSlug.String
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	setIssuerMode(t, ctx, ti, issuer.ID, string(authserver.ModeShared), "")
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	newAuthenticationHostHarness(t, ti)

	meta := fetchMCPHostAuthorizationServerMetadata(t, ti, slug)
	recordedIssuer, ok := meta["issuer"].(string)
	require.True(t, ok)
	advertisedTokenURL, ok := meta["token_endpoint"].(string)
	require.True(t, ok)

	for _, aud := range []string{recordedIssuer, advertisedTokenURL} {
		form := url.Values{}
		form.Set("grant_type", oauthwire.GrantTypeRefreshToken)
		form.Set("refresh_token", seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil))
		form.Set("client_id", client.ClientID)
		form.Set("resource", mcpHostRoot(ti, slug))
		w := postForm(t, ti, slug, "token", withAssertion(form, signer.assertion(t, client.ClientID, aud)))
		require.Equal(t, http.StatusOK, w.Code, "aud %q: %s", aud, w.Body.String())
	}

	form := url.Values{}
	form.Set("token", seedUserSessionWithSelection(t, ctx, ti, issuer.ID, client.ID, nil))
	form.Set("token_type_hint", "refresh_token")
	form.Set("client_id", client.ClientID)
	w := postForm(t, ti, slug, "revoke", withAssertion(form, signer.assertion(t, client.ClientID, recordedIssuer)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}

// A client registered with the issuer an MCP server used before it moved to
// another issuer is unknown to the new one, so its refresh is refused with
// invalid_client (RFC 6749 §5.2), not invalid_grant. The MCP TypeScript SDK
// answers invalid_client by clearing its stored registration and discovery,
// so it registers again from the protected resource metadata, which names the
// current issuer. On invalid_grant it would keep the recorded metadata and
// start sign-in there.
func TestAuthenticationHost_MovedServerRefusesPreviousIssuerClient(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, previous, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := toolset.McpSlug.String
	refreshToken := seedUserSessionWithSelection(t, ctx, ti, previous.ID, client.ID, nil)

	current, err := usersessions_repo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessions_repo.CreateUserSessionIssuerParams{
		ProjectID:          toolset.ProjectID,
		OrganizationID:     previous.OrganizationID,
		Slug:               slug + "-shared-issuer",
		AuthnChallengeMode: "chain",
		SessionDuration:    pgtype.Interval{Microseconds: 3600 * 1e6, Valid: true},
	})
	require.NoError(t, err)
	setIssuerMode(t, ctx, ti, current.ID, string(authserver.ModeShared), "")
	useAuthenticationHost(t, ctx, ti, current.OrganizationID.String, current.ID)
	setToolsetIssuer(t, ctx, ti.conn, toolset.ProjectID, toolset, current.ID)
	newAuthenticationHostHarness(t, ti)

	require.Equal(t, mcpHostRoot(ti, slug), fetchMCPHostAuthorizationServerMetadata(t, ti, slug)["issuer"])

	w := postRefreshGrant(t, ti, slug, client.ClientID, refreshToken, mcpHostRoot(ti, slug))
	requireInvalidClient(t, w, http.StatusBadRequest)
}

// A token minted for an opted-in issuer names the authentication host as its
// issuer, and the resource a client names is still the MCP host's.
func TestAuthenticationHost_OptedInTokensCarryAuthenticationHostIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	signer := newAssertionSigner(t)
	client := seedAssertionClient(t, ctx, ti, issuer.ID, signer)
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String
	authIssuer := testAuthenticationHostURL + "/mcp/" + slug

	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	form := withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, authIssuer))
	form.Set("resource", strings.TrimSuffix(ti.serverURL.String(), "/")+"/mcp/"+slug)
	w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+slug+"/token", form)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, authIssuer, accessTokenClaims(t, w.Body.Bytes())["iss"])

	// The MCP host's token endpoint mints the same issuer.
	code, verifier = seedAuthorizationCode(t, ctx, ti, toolset, client)
	w = postForm(t, ti, slug, "token", withAssertion(codeGrantForm(client, code, verifier), signer.assertion(t, client.ClientID, authIssuer)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, authIssuer, accessTokenClaims(t, w.Body.Bytes())["iss"])
}

// Authorization on the authentication host keeps the user there: consent is
// served where the issuer lives, and the RFC 8707 resource is the MCP host's.
func TestAuthenticationHost_OptedInAuthorizeRedirectsToConsentOnAuthenticationHost(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	testenv.SetHostedMCP(t, ctx, ti.conn, toolset.ProjectID, toolset.ID, testenv.HostedMCP{Visibility: "public"})
	harness := newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String
	authIssuer := testAuthenticationHostURL + "/mcp/" + slug

	authorizePath := func(resource string) string {
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {client.ClientID},
			"redirect_uri":          {client.RedirectUris[0]},
			"code_challenge":        {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"},
			"code_challenge_method": {"S256"},
			"resource":              {resource},
		}
		return "/mcp/" + slug + "/authorize?" + q.Encode()
	}

	w := harness.serve(t, http.MethodGet, "auth.example.com", authorizePath(strings.TrimSuffix(ti.serverURL.String(), "/")+"/mcp/"+slug), nil)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	require.True(t, strings.HasPrefix(w.Header().Get("Location"), authIssuer+"/connect?"), w.Header().Get("Location"))

	// A resource naming the authentication host is some other server; the
	// error goes back to the client carrying the authentication host issuer.
	w = harness.serve(t, http.MethodGet, "auth.example.com", authorizePath(authIssuer), nil)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "invalid_target", loc.Query().Get("error"))
	require.Equal(t, authIssuer, loc.Query().Get("iss"))
}

// Consent completing a flow minted on the platform host stamps the
// authentication host issuer for an opted-in issuer.
func TestAuthenticationHost_OptedInConsentEmitsAuthenticationHostIss(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	useAuthenticationHost(t, ctx, ti, issuer.OrganizationID.String, issuer.ID)
	_ = newAuthenticationHostHarness(t, ti)
	slug := toolset.McpSlug.String

	loc := postConsent(t, ctx, ctx, ti, consentPostOpts{
		mcpSlug:        slug,
		issuerID:       issuer.ID,
		clientID:       client.ClientID,
		redirectURI:    client.RedirectUris[0],
		baseURL:        ti.serverURL.String(),
		customDomainID: uuid.NullUUID{},
		action:         "approve",
	})
	require.NotEmpty(t, loc.Query().Get("code"))
	require.Equal(t, testAuthenticationHostURL+"/mcp/"+slug, loc.Query().Get("iss"))
}

// seedAuthenticationHostEndpointIssuer is an issuer in endpoint mode, opted in
// to the authentication host, with a registered public client and public MCP
// servers.
func seedAuthenticationHostEndpointIssuer(t *testing.T, ctx context.Context, ti *testInstance) sharedIssuerFixture {
	t.Helper()

	f := seedSharedIssuer(t, ctx, ti)
	setIssuerMode(t, ctx, ti, f.issuer.ID, string(authserver.ModeEndpoint), "")
	useAuthenticationHost(t, ctx, ti, f.issuer.OrganizationID.String, f.issuer.ID)
	return f
}

// authorizeOnAuthenticationHost starts a flow for slug on the authentication
// host and returns the challenge its consent page serves there.
func authorizeOnAuthenticationHost(t *testing.T, ctx context.Context, ti *testInstance, harness authenticationHostHarness, f sharedIssuerFixture, slug string) (mcp.AuthnChallengeState, []*http.Cookie) {
	t.Helper()

	query := url.Values{
		"response_type":         {"code"},
		"client_id":             {f.client.ClientID},
		"redirect_uri":          {sharedTestRedirectURI},
		"state":                 {"client-state"},
		"code_challenge":        {pkceChallenge(pkceVerifier(t))},
		"code_challenge_method": {"S256"},
	}
	authorized := harness.serve(t, http.MethodGet, "auth.example.com", "/mcp/"+slug+"/authorize?"+query.Encode(), nil)
	require.Equal(t, http.StatusFound, authorized.Code, authorized.Body.String())
	consentURL, err := url.Parse(authorized.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, testAuthenticationHostURL+"/mcp/"+slug+"/connect", consentURL.Scheme+"://"+consentURL.Host+consentURL.Path)
	stored, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+consentURL.Query().Get("state"))
	require.NoError(t, err)
	return stored, authorized.Result().Cookies()
}

// An outbound session connect from the consent page on the authentication host
// returns there, not to the MCP host the resource lives on.
func TestAuthenticationHost_RemoteConnectReturnsToAuthenticationHostConsent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	f := seedAuthenticationHostEndpointIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti)
	remoteClientID := createConsentRemoteClient(t, ctx, ti.conn, *authCtx.ProjectID, authCtx.ActiveOrganizationID, "authn-host-rc-"+uuid.NewString()[:8], "")
	placeHostedConsentRegistration(t, ctx, ti, f.slugA, remoteClientID)
	stored, cookies := authorizeOnAuthenticationHost(t, ctx, ti, harness, f, f.slugA)

	w := harness.serve(t, http.MethodPost, "auth.example.com", "/mcp/"+f.slugA+"/connect/remote-session", url.Values{"state": {stored.ID}, "csrf_token": {stored.CSRFToken}, "action": {"connect"}, "client_id": {remoteClientID.String()}}, cookies...)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	bind := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleRemoteLoginBind(bind, httptest.NewRequest(http.MethodGet, w.Header().Get("Location"), nil)))
	confirm, err := url.Parse(bind.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "auth.example.com", confirm.Host)
	refused := harness.serve(t, http.MethodGet, confirm.Host, confirm.RequestURI(), nil)
	require.Equal(t, http.StatusBadRequest, refused.Code)
	require.Empty(t, refused.Header().Get("Location"))
	confirmed := harness.serve(t, http.MethodGet, confirm.Host, confirm.RequestURI(), nil, cookies...)
	require.Equal(t, http.StatusFound, confirmed.Code, confirmed.Body.String())
	upstream, err := url.Parse(confirmed.Header().Get("Location"))
	require.NoError(t, err)

	loginCache := cache.NewTypedObjectCache[remotesessions.RemoteLoginState](ti.logger, ti.cacheAdapter, cache.SuffixNone)
	login, err := loginCache.Get(ctx, "remoteLogin:"+upstream.Query().Get("state"))
	require.NoError(t, err)
	require.Equal(t, testAuthenticationHostURL+"/mcp/"+f.slugA+"/connect?state="+stored.ID, login.ConsentURL)
}

// Turning use_authentication_host off mid-flow moves the issuer, so a flow
// started on the authentication host cannot finish on the MCP host under an
// issuer its client never recorded.
func TestAuthenticationHost_ToggleClosesInFlightFlows(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedAuthenticationHostEndpointIssuer(t, ctx, ti)
	harness := newAuthenticationHostHarness(t, ti)
	stored, cookies := authorizeOnAuthenticationHost(t, ctx, ti, harness, f, f.slugA)

	updated, err := testrepo.New(ti.conn).SetUserSessionIssuerUseAuthenticationHostFixture(ctx, testrepo.SetUserSessionIssuerUseAuthenticationHostFixtureParams{
		UseAuthenticationHost: false,
		IssuerID:              f.issuer.ID,
		OrganizationID:        f.issuer.OrganizationID.String,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), updated)

	form := url.Values{"state": {stored.ID}, "csrf_token": {stored.CSRFToken}, "action": {"approve"}}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+f.slugA+"/connect", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("mcpSlug", f.slugA)
	err = ti.service.HandleConsent(httptest.NewRecorder(), req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, routeCtx)))
	require.Contains(t, requireOopsCode(t, err, oops.CodeBadRequest), "authn challenge state does not match this MCP server")
}

// completeAuthenticationHostFederatedLogin finishes a federated login whose
// first response, start, came from the authentication host, with the IdP
// callback on the platform host. The callback binds its own cookie and hands
// the browser to the consent page at consentURL, which must recognise the
// initiating browser before and after the login. The authentication host
// serves through the production CORS middleware, and the rendered consent page
// refuses framing and carries no CORS policy. It returns the rendered consent
// page's URL and the initiating browser's cookie.
func completeAuthenticationHostFederatedLogin(t *testing.T, ctx context.Context, f *federationLoginFixture, harness authenticationHostHarness, start *httptest.ResponseRecorder, consentURL string) (*url.URL, *http.Cookie) {
	t.Helper()

	ti, provider := f.ti, f.provider
	harness = harness.withCORS()
	callbackURL := ti.serverURL.String() + f.callbackPath()
	require.Equal(t, http.StatusFound, start.Code, start.Body.String())
	bootstrap, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, callbackURL, bootstrap.Scheme+"://"+bootstrap.Host+bootstrap.Path)
	originCookies := slices.DeleteFunc(start.Result().Cookies(), func(cookie *http.Cookie) bool {
		return !strings.HasPrefix(cookie.Name, "__Host-gram-federation-")
	})
	require.Len(t, originCookies, 1)

	// The callback host holds no cookie yet, so it binds one and sends the
	// browser to the consent page.
	handoff := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleIDPCallback(handoff, routeIDPCallback(httptest.NewRequestWithContext(ctx, http.MethodGet, bootstrap.String(), nil))))
	require.Equal(t, http.StatusFound, handoff.Code, handoff.Body.String())
	consent, err := url.Parse(handoff.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, consentURL, consent.Scheme+"://"+consent.Host+consent.Path)
	callbackCookies := handoff.Result().Cookies()
	require.Len(t, callbackCookies, 1)

	confirm := httptest.NewRequestWithContext(ctx, http.MethodGet, consent.RequestURI(), nil)
	confirm.AddCookie(originCookies[0])
	ready := harness.serveRequest("auth.example.com", confirm)
	require.Equal(t, http.StatusFound, ready.Code, ready.Body.String())
	readyURL, err := url.Parse(ready.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, callbackURL, readyURL.Scheme+"://"+readyURL.Host+readyURL.Path)

	begin := httptest.NewRecorder()
	beginRequest := httptest.NewRequestWithContext(ctx, http.MethodGet, readyURL.String(), nil)
	beginRequest.AddCookie(callbackCookies[0])
	require.NoError(t, ti.service.HandleIDPCallback(begin, routeIDPCallback(beginRequest)))
	upstream, err := url.Parse(begin.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, provider.URL+"/authorize", upstream.Scheme+"://"+upstream.Host+upstream.Path)

	id := upstream.Query().Get("state")
	provider.issueCode(t, "authentication-host-code", federationToken{challenge: upstream.Query().Get("code_challenge"), nonce: upstream.Query().Get("nonce"), email: mockidp.MockUserEmail, issuer: provider.URL, verified: true, secret: "selected-secret"})
	callback := httptest.NewRequestWithContext(ctx, http.MethodGet, callbackURL+"?"+url.Values{"state": {id}, "code": {"authentication-host-code"}, "iss": {provider.URL}}.Encode(), nil)
	callback.AddCookie(callbackCookies[0])
	result := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleIDPCallback(result, routeIDPCallback(callback)))
	require.Equal(t, http.StatusFound, result.Code, result.Body.String())
	connect, err := url.Parse(result.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, consentURL, connect.Scheme+"://"+connect.Host+connect.Path)

	page := httptest.NewRequestWithContext(ctx, http.MethodGet, connect.RequestURI(), nil)
	page.AddCookie(originCookies[0])
	page.Header.Set("Origin", "https://client.example")
	requireUnframeableConsentPage(t, harness.serveRequest("auth.example.com", page))
	return connect, originCookies[0]
}

// decideAuthenticationHostFederatedConsent posts the consent decision on the
// page at consent, returned by completeAuthenticationHostFederatedLogin, and
// requires it to return to the federated client's redirectURI under issuer. An approval first grants the person mcp:connect on the MCP server.
func decideAuthenticationHostFederatedConsent(t *testing.T, ctx context.Context, f *federationLoginFixture, harness authenticationHostHarness, consent *url.URL, cookie *http.Cookie, issuer, redirectURI, action string) {
	t.Helper()

	stored, err := f.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+consent.Query().Get(oauthwire.ParamState))
	require.NoError(t, err)
	require.NotNil(t, stored.Subject, "the federated login resolves the person")
	if action == "approve" {
		seedPrincipalMCPConnectGrant(t, ctx, f.ti, f.organizationID, urn.NewPrincipal(urn.PrincipalTypeUser, stored.Subject.ID), f.toolsetID)
	}
	form := url.Values{oauthwire.ParamState: {stored.ID}, "csrf_token": {stored.CSRFToken}, "action": {action}}
	decided := harness.withCORS().serve(t, http.MethodPost, "auth.example.com", consent.Path, form, cookie)
	require.Equal(t, http.StatusSeeOther, decided.Code, decided.Body.String())
	requireNoCORS(t, decided)
	location, err := url.Parse(decided.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "downstream-state", location.Query().Get(oauthwire.ParamState))
	require.Equal(t, issuer, location.Query().Get("iss"))
	if action == "approve" {
		require.NotEmpty(t, location.Query().Get(oauthwire.ParamCode))
	} else {
		require.Equal(t, oautherr.CodeAccessDenied, location.Query().Get(oauthwire.ParamError))
	}
	location.RawQuery = ""
	require.Equal(t, redirectURI, location.String())
}

// federatedRedirectURIs are the native client redirect URIs a federated
// login's consent decision must return to: a loopback interface and an
// authority-less private-use URI scheme.
var federatedRedirectURIs = []string{"http://127.0.0.1/callback", "com.example.client:/oauth/callback"}

// federatedAuthorizeQuery is the authorization request of a client registered
// with the fixture's issuer for redirectURI, in the federated login tests.
func federatedAuthorizeQuery(t *testing.T, ctx context.Context, f *federationLoginFixture, redirectURI string) url.Values {
	t.Helper()

	client, err := usersessions_repo.New(f.ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		UserSessionIssuerID:     f.issuerID,
		ClientID:                "federated-client-" + uuid.NewString(),
		ClientName:              "federated native client",
		RedirectUris:            []string{redirectURI},
		TokenEndpointAuthMethod: oauthwire.AuthMethodNone,
	})
	require.NoError(t, err)
	return url.Values{"response_type": {"code"}, "client_id": {client.ClientID}, "redirect_uri": {redirectURI}, "state": {"downstream-state"}, "code_challenge": {"downstream-pkce"}, "code_challenge_method": {"S256"}}
}

// Federated login started on the authentication host binds the browser there,
// for an MCP server whose issuer opts in to it, and either consent decision
// returns to the client.
func TestAuthenticationHost_FederatedLoginBindsBrowserOnAuthenticationHost(t *testing.T) {
	t.Parallel()

	for _, redirectURI := range federatedRedirectURIs {
		for _, action := range []string{"approve", "deny"} {
			t.Run(action+"/"+redirectURI, func(t *testing.T) {
				t.Parallel()

				ctx, f := newFederationLoginFixture(t, true)
				useAuthenticationHost(t, ctx, f.ti, f.organizationID, f.issuerID)
				harness := newAuthenticationHostHarness(t, f.ti)

				start := harness.withCORS().serve(t, http.MethodGet, "auth.example.com", "/mcp/"+f.toolsetSlug+"/authorize?"+federatedAuthorizeQuery(t, ctx, f, redirectURI).Encode(), nil)
				consent, cookie := completeAuthenticationHostFederatedLogin(t, ctx, f, harness, start, testAuthenticationHostURL+"/mcp/"+f.toolsetSlug+"/connect")
				decideAuthenticationHostFederatedConsent(t, ctx, f, harness, consent, cookie, testAuthenticationHostURL+"/mcp/"+f.toolsetSlug, redirectURI, action)
			})
		}
	}
}

// The dashboard starts first-party connects on the platform host. For an
// issuer that opts in to the authentication host, the flow moves there before
// binding the browser, so the consent page on the authentication host finds
// the browser's cookie.
func TestAuthenticationHost_FederatedFirstPartyConnectMovesToAuthenticationHost(t *testing.T) {
	t.Parallel()

	ctx, f := newFederationLoginFixture(t, true)
	useAuthenticationHost(t, ctx, f.ti, f.organizationID, f.issuerID)
	harness := newAuthenticationHostHarness(t, f.ti)
	path := "/mcp/" + f.toolsetSlug + "/connect/first-party"

	route := chi.NewRouteContext()
	route.URLParams.Add("mcpSlug", f.toolsetSlug)
	moved := httptest.NewRecorder()
	require.NoError(t, f.ti.service.HandleFirstPartyConnect(moved, httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, route), http.MethodGet, path, nil)))
	require.Equal(t, http.StatusFound, moved.Code, moved.Body.String())
	require.Equal(t, testAuthenticationHostURL+path, moved.Header().Get("Location"))
	require.Empty(t, moved.Result().Cookies(), "no browser binding is set on the host the flow left")

	start := harness.serve(t, http.MethodGet, "auth.example.com", path, nil)
	completeAuthenticationHostFederatedLogin(t, ctx, f, harness, start, testAuthenticationHostURL+"/mcp/"+f.toolsetSlug+"/connect")
}

// Federated login through a shared authorization server on the authentication
// host binds the browser there, and either consent decision returns to the
// client.
func TestAuthenticationHost_SharedFederatedLoginBindsBrowserOnAuthenticationHost(t *testing.T) {
	t.Parallel()

	for _, redirectURI := range federatedRedirectURIs {
		for _, action := range []string{"approve", "deny"} {
			t.Run(action+"/"+redirectURI, func(t *testing.T) {
				t.Parallel()

				ctx, f := newFederationLoginFixture(t, true)
				harness := newAuthenticationHostHarness(t, f.ti)
				issuerURL := authenticationHostSharedIssuerURL(f.issuerID.String())
				setIssuerMode(t, ctx, f.ti, f.issuerID, string(authserver.ModeShared), issuerURL)

				query := federatedAuthorizeQuery(t, ctx, f, redirectURI)
				query.Set("resource", mcpHostRoot(f.ti, f.toolsetSlug))
				start := harness.withCORS().serve(t, http.MethodGet, "auth.example.com", "/oauth/usi/"+f.issuerID.String()+"/authorize?"+query.Encode(), nil)
				consent, cookie := completeAuthenticationHostFederatedLogin(t, ctx, f, harness, start, issuerURL+"/connect")
				decideAuthenticationHostFederatedConsent(t, ctx, f, harness, consent, cookie, issuerURL, redirectURI, action)
			})
		}
	}
}

// An authorization request for an issuer that opts in to the authentication
// host, sent to the MCP host by a client holding older metadata, moves to the
// authentication host unchanged.
func TestAuthenticationHost_OptedInAuthorizeOnMCPHostMoves(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	f := seedAuthenticationHostEndpointIssuer(t, ctx, ti)
	newAuthenticationHostHarness(t, ti)
	path := "/mcp/" + f.slugA + "/authorize?" + url.Values{"response_type": {"code"}, "client_id": {f.client.ClientID}, "redirect_uri": {sharedTestRedirectURI}, "state": {"client-state"}}.Encode()

	route := chi.NewRouteContext()
	route.URLParams.Add("mcpSlug", f.slugA)
	moved := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(moved, httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, route), http.MethodGet, path, nil)))
	require.Equal(t, http.StatusFound, moved.Code, moved.Body.String())
	require.Equal(t, testAuthenticationHostURL+path, moved.Header().Get("Location"))
}

// Requests for any other host reach the main mux untouched.
func TestAuthenticationHost_OtherHostsPassThrough(t *testing.T) {
	t.Parallel()

	_, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	harness := newAuthenticationHostHarness(t, ti)

	w := harness.serve(t, http.MethodPost, "0.0.0.0", "/mcp/some-slug/token", url.Values{})
	require.Equal(t, http.StatusTeapot, w.Code)
	require.True(t, harness.passedThrough.Load())
}

func TestNewAuthenticationHost_Disabled(t *testing.T) {
	t.Parallel()

	serverURL, err := url.Parse("https://app.example.com")
	require.NoError(t, err)
	authenticationHost, err := mcp.NewAuthenticationHost("", serverURL, "prod")
	require.NoError(t, err)

	passed := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed = true })
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Host = "auth.example.com"
	authenticationHost.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)
	require.True(t, passed)
}

func TestNewAuthenticationHost_InvalidURLsRefused(t *testing.T) {
	t.Parallel()

	serverURL, err := url.Parse("https://app.example.com")
	require.NoError(t, err)
	for _, raw := range []string{
		"http://auth.example.com",
		"https://app.example.com",
		"https://APP.example.com:443",
		"https://auth.example.com/prefix",
		"https://auth.example.com?x=1",
		"https://user@auth.example.com",
		"https://auth.example.com#frag",
		"auth.example.com",
		"https://",
	} {
		_, err := mcp.NewAuthenticationHost(raw, serverURL, "prod")
		require.Error(t, err, raw)
	}

	_, err = mcp.NewAuthenticationHost("https://auth.example.com/", serverURL, "prod")
	require.NoError(t, err)

	localServerURL, err := url.Parse("http://localhost:8080")
	require.NoError(t, err)
	_, err = mcp.NewAuthenticationHost("http://127.0.0.1:8080", localServerURL, "local")
	require.NoError(t, err)
}

// The authentication host serves no MCP transport, so a POST to a path the
// "gateway" endpoint shares with the organization gateway's URL is that
// endpoint's own route alone. Without such an endpoint, it answers as the
// route does for any unknown endpoint, never as an organization gateway whose
// slug is the route name.
func TestAuthenticationHost_ShadowedGatewayRoutesNeverServeTransport(t *testing.T) {
	t.Parallel()

	for _, route := range []string{"token", "register", "revoke", "connect"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPService(t)
			harness := newAuthenticationHostHarness(t, ti)

			w := harness.serveRequest("auth.example.com", httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/gateway/"+route, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)))
			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			require.NotContains(t, w.Body.String(), `"jsonrpc"`, "an MCP transport error means the request reached an organization gateway")
			require.False(t, harness.passedThrough.Load())
		})
	}
}
