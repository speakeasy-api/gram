// Integration tests for inbound CIMD (Client ID Metadata Documents) on the
// inbound session OAuth surface: a URL-shaped client_id presented to
// /mcp/{slug}/authorize is resolved by fetching the metadata document from
// an httptest TLS server.

package mcp_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// cimdDocServer hosts a Client ID Metadata Document at
// <TLS server>/oauth/client.json. Tests reshape the served response through
// set before issuing requests; mu covers every mutable field because the
// handler runs on the server's own goroutine and a loopback round trip is
// not a synchronization edge the race detector recognizes.
type cimdDocServer struct {
	srv      *httptest.Server
	clientID string

	mu sync.Mutex

	// doc is the document body, encoded on every 200.
	doc map[string]any

	// etag, when non-empty, is served as the document's ETag and matched
	// against an incoming If-None-Match, which a match answers with 304.
	etag string

	// cacheControl, when non-empty, is sent verbatim as the document's
	// Cache-Control header on both 200 and 304 responses.
	cacheControl string

	// status, when non-zero, replaces every response with that error status,
	// standing in for a document host that has started failing.
	status int

	// requests counts document fetches. Admission control's whole value is
	// that a denial costs no outbound request, and the document cache's is
	// that a warm client costs none either; both are only observable by
	// asserting on this.
	requests atomic.Int64

	// conditionalRequests counts the subset of requests that carried an
	// If-None-Match header.
	conditionalRequests atomic.Int64

	// jwks, when non-empty, is served at /oauth/jwks.json so a document can
	// name a jwks_uri on the same host and the token endpoint can resolve
	// it over the same trusted TLS certificate.
	jwks []byte

	// jwksRequests counts key set fetches, so tests can assert that a
	// warm key cache costs no request and a cold one costs exactly one.
	jwksRequests atomic.Int64

	// onFetch, when set, runs at the start of each document fetch, before
	// the lock is taken, so a test can change server-side state while a
	// fetch is in flight.
	onFetch func()
}

// jwksURI is the URL a document names to publish keys from this host.
func (ds *cimdDocServer) jwksURI() string {
	return ds.srv.URL + "/oauth/jwks.json"
}

// set applies a mutation to the served response under the same lock the
// handler reads with.
func (ds *cimdDocServer) set(t *testing.T, mutate func(ds *cimdDocServer)) {
	t.Helper()

	ds.mu.Lock()
	defer ds.mu.Unlock()
	mutate(ds)
}

func startCIMDDocServer(t *testing.T) *cimdDocServer {
	t.Helper()

	ds := &cimdDocServer{
		srv:                 nil,
		clientID:            "",
		mu:                  sync.Mutex{},
		doc:                 nil,
		etag:                "",
		cacheControl:        "",
		status:              0,
		requests:            atomic.Int64{},
		conditionalRequests: atomic.Int64{},
		jwks:                nil,
		jwksRequests:        atomic.Int64{},
		onFetch:             nil,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/client.json", func(w http.ResponseWriter, r *http.Request) {
		ds.requests.Add(1)
		if ds.onFetch != nil {
			ds.onFetch()
		}
		conditional := r.Header.Get("If-None-Match")
		if conditional != "" {
			ds.conditionalRequests.Add(1)
		}

		// Held for the whole response so the doc map cannot change mid
		// encode; requests in these tests are sequential, so contention is
		// not a concern.
		ds.mu.Lock()
		defer ds.mu.Unlock()

		// Failure injection wins over revalidation: a host that has started
		// erroring does so whether or not the request was conditional.
		if ds.status != 0 {
			http.Error(w, "document host failure", ds.status)
			return
		}

		if ds.cacheControl != "" {
			w.Header().Set("Cache-Control", ds.cacheControl)
		}
		if ds.etag != "" && conditional == ds.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if ds.etag != "" {
			w.Header().Set("ETag", ds.etag)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(ds.doc); err != nil {
			t.Errorf("encode cimd document: %v", err)
		}
	})
	mux.HandleFunc("/oauth/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		ds.jwksRequests.Add(1)
		ds.mu.Lock()
		defer ds.mu.Unlock()
		if len(ds.jwks) == 0 {
			http.NotFound(w, nil)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(ds.jwks); err != nil {
			t.Errorf("write key set: %v", err)
		}
	})
	ds.srv = httptest.NewTLSServer(mux)
	t.Cleanup(ds.srv.Close)

	ds.clientID = ds.srv.URL + "/oauth/client.json"
	ds.doc = map[string]any{
		"client_id":                  ds.clientID,
		"client_name":                "CIMD Integration Client",
		"redirect_uris":              []any{"http://127.0.0.1:33418/callback"},
		"token_endpoint_auth_method": "none",
	}
	return ds
}

func (ds *cimdDocServer) certPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ds.srv.Certificate())
	return pool
}

// newTestCIMDService builds a doc server plus an mcp service whose guardian
// policy trusts the doc server's TLS certificate and seeds a public
// issuer-gated toolset.
//
// The seeded issuer is put in "open" admission mode. These tests exercise
// DOCUMENT validation, and the doc server's URL is (necessarily) not a
// catalog preset, so "presets" mode would deny every one of them
// before a document was ever fetched. Admission itself is covered by
// authnchallenge_cimd_admission_test.go, which seeds modes explicitly.
func newTestCIMDService(t *testing.T) (context.Context, *testInstance, *cimdDocServer, hostedToolset) {
	t.Helper()

	return newTestCIMDServiceWithMeterProvider(t, testenv.NewMeterProvider(t))
}

// newTestCIMDServiceWithMeterProvider is newTestCIMDService over a caller's
// meter provider, for tests that read the admission counter back.
func newTestCIMDServiceWithMeterProvider(t *testing.T, meterProvider metric.MeterProvider) (context.Context, *testInstance, *cimdDocServer, hostedToolset) {
	t.Helper()

	ds := startCIMDDocServer(t)
	ctx, ti := newTestMCPServiceWithMeterProviderAndGuardianOptions(t, meterProvider, guardian.WithTLSRootCAs(ds.certPool()))

	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	setIssuerAdmissionMode(t, ctx, ti, toolset, admission.ModeOpen)
	testenv.SetHostedMCP(t, ctx, ti.conn, toolset.ProjectID, toolset.ID, testenv.HostedMCP{Visibility: "public"})

	return ctx, ti, ds, toolset
}

func doCIMDAuthorize(t *testing.T, ti *testInstance, mcpSlug, clientID, redirectURI, codeChallenge string) *httptest.ResponseRecorder {
	t.Helper()

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {codeChallenge},
		"code_challenge_method": {"S256"},
	}
	req := httptest.NewRequest(http.MethodGet, "/mcp/"+mcpSlug+"/authorize?"+q.Encode(), nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(w, req))
	return w
}

func requireAuthorizeOAuthError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Empty(t, w.Header().Get("WWW-Authenticate"))

	require.Equal(t, status, w.Code)
	body := oauthtest.RequireAuthorizationErrorPage(t, w, status)
	require.Equal(t, code, body.Code)
}

// TestOAuthCIMD_FullFlow drives the complete authorize → consent → token
// flow with a URL-shaped client_id. The request's loopback redirect_uri
// deliberately uses a different port (51423) than the document registers
// (33418) — the Claude Code shape, where RFC 8252 §7.3 requires the AS to
// accept variable loopback ports.
func TestOAuthCIMD_FullFlow(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:51423/callback"
	verifier := pkceVerifier(t)

	// Authorize: resolves the document, upserts the client row, redirects
	// to consent.
	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(verifier))
	require.Equal(t, http.StatusFound, w.Code)
	consentLoc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.Contains(t, consentLoc.Path, "/connect")
	stateID := consentLoc.Query().Get("state")
	require.NotEmpty(t, stateID)

	// The lazily-upserted row is a CIMD row carrying the fetch stamp.
	clientRow, err := usersessions_repo.New(ti.conn).GetUserSessionClientByClientID(ctx, usersessions_repo.GetUserSessionClientByClientIDParams{
		UserSessionIssuerID: toolset.UserSessionIssuerID.UUID,
		ClientID:            ds.clientID,
	})
	require.NoError(t, err)
	require.Equal(t, ds.clientID, clientRow.ClientIDMetadataUri.String)
	require.True(t, clientRow.ClientIDMetadataFetchedAt.Valid)
	require.Equal(t, "CIMD Integration Client", clientRow.ClientName)
	require.False(t, clientRow.ClientSecretHash.Valid)

	// Consent GET: shows the document host as the verifiable trust anchor
	// plus the loopback-redirect caution.
	consentReq := httptest.NewRequest(http.MethodGet, "/mcp/"+mcpSlug+"/connect?state="+stateID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	consentReq = consentReq.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
	for _, cookie := range w.Result().Cookies() {
		consentReq.AddCookie(cookie)
	}
	cw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleConsent(cw, consentReq))
	require.Equal(t, http.StatusOK, cw.Code)
	docHost := strings.TrimPrefix(ds.srv.URL, "https://")
	require.Contains(t, cw.Body.String(), "Client verified from")
	require.Contains(t, cw.Body.String(), docHost)
	require.Contains(t, cw.Body.String(), "local address on your")
	require.Contains(t, cw.Body.String(), "CIMD Integration Client")

	// Consent POST (approve): mints the authorization code.
	stored, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	require.NoError(t, err)
	form := url.Values{}
	form.Set("state", stateID)
	form.Set("csrf_token", stored.CSRFToken)
	form.Set("action", "approve")
	approveReq := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug+"/connect", strings.NewReader(form.Encode()))
	approveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	approveReq = approveReq.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
	for _, cookie := range w.Result().Cookies() {
		approveReq.AddCookie(cookie)
	}
	aw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleConsent(aw, approveReq))
	require.Equal(t, http.StatusSeeOther, aw.Code)
	codeLoc, err := url.Parse(aw.Header().Get("Location"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(aw.Header().Get("Location"), redirectURI), "code must be delivered to the variable-port loopback redirect")
	code := codeLoc.Query().Get("code")
	require.NotEmpty(t, code)

	// Token: public-client exchange with form client_id and PKCE only.
	tokenForm := url.Values{}
	tokenForm.Set("grant_type", "authorization_code")
	tokenForm.Set("code", code)
	tokenForm.Set("redirect_uri", redirectURI)
	tokenForm.Set("client_id", ds.clientID)
	tokenForm.Set("code_verifier", verifier)
	tokenReq := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug+"/token", strings.NewReader(tokenForm.Encode()))
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rctx = chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	tokenReq = tokenReq.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
	tw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleToken(tw, tokenReq))
	require.Equal(t, http.StatusOK, tw.Code, "token response: %s", tw.Body.String())
	var tokenBody map[string]any
	require.NoError(t, json.Unmarshal(tw.Body.Bytes(), &tokenBody))
	require.NotEmpty(t, tokenBody["access_token"])
}

// TestOAuthCIMD_DisabledAfterResolution_RejectsAtAuthorize pins the
// off-switch semantics: once the issuer's admission mode is switched to
// disabled, even a previously-resolved CIMD client is rejected on new
// authorize flows. Admission runs before the row-cache read, so the cached
// row must not buy the client past a policy that no longer admits it — and
// the denial must cost no document fetch.
func TestOAuthCIMD_DisabledAfterResolution_RejectsAtAuthorize(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	redirectURI := "http://127.0.0.1:33418/callback"
	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	require.Equal(t, int64(1), ds.requests.Load())

	setIssuerAdmissionMode(t, ctx, ti, toolset, admission.ModeDisabled)

	w = doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")
	requireAuthorizeErrorDescription(t, w, "does not accept client ID metadata documents")
	require.Equal(t, int64(1), ds.requests.Load(), "a denied client_id must not cost an outbound document fetch")
}

func TestOAuthCIMD_ConfidentialAuthMethodRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["token_endpoint_auth_method"] = "client_secret_basic" })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")
}

func TestOAuthCIMD_DocumentClientIDMismatchRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_id"] = ds.srv.URL + "/oauth/other.json" })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")
}

// TestOAuthCIMD_CrossOriginRedirectURIAccepted: a document may register
// redirect_uris on a different origin than the client_id URL (AIS-597
// removed the same-origin binding); the authorization request matching the
// registered URI exactly proceeds to consent.
func TestOAuthCIMD_CrossOriginRedirectURIAccepted(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{"https://elsewhere.example.com/callback"} })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "https://elsewhere.example.com/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code, "cross-origin registered redirect_uris must be accepted: %s", w.Body.String())
}

func TestOAuthCIMD_UnregisteredRedirectURIRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/other-path", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Contains(t, w.Body.String(), "or its return address")
	require.NotContains(t, w.Body.String(), "started sign-in in a way")
}

// TestOAuthCIMD_NonLoopbackPortVarianceRejected: the loopback variable-port
// exception must not leak to non-loopback hosts — a same-origin https
// redirect registered in the document does not match a request that only
// differs by port.
func TestOAuthCIMD_NonLoopbackPortVarianceRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{ds.srv.URL + "/callback"} })

	docURL, err := url.Parse(ds.srv.URL)
	require.NoError(t, err)
	variedPort := "https://" + docURL.Hostname() + ":1/callback"

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, variedPort, pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}

func TestOAuthCIMD_UnknownExtensionFieldsAccepted(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["software_statement"] = "eyJhbGciOiJub25lIn0.e30." })
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_id_expires_at"] = 4102444800 })
	ds.set(t, func(ds *cimdDocServer) { ds.doc["x_vendor_extension"] = map[string]any{"nested": true} })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code, "documents with unrecognized extension fields must be accepted: %s", w.Body.String())
}

// TestOAuthCIMD_TokenRejectsSecretForCIMDClient: a CIMD row is public by
// construction; presenting any client secret at /token is rejected even
// though the row exists and the secret column is NULL.
func TestOAuthCIMD_TokenRejectsSecretForCIMDClient(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	tokenForm := url.Values{}
	tokenForm.Set("grant_type", "authorization_code")
	tokenForm.Set("code", "any-code")
	tokenForm.Set("redirect_uri", "http://127.0.0.1:33418/callback")
	tokenForm.Set("client_id", ds.clientID)
	tokenForm.Set("client_secret", "not-a-real-secret")
	tokenForm.Set("code_verifier", pkceVerifier(t))
	tokenReq := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug+"/token", strings.NewReader(tokenForm.Encode()))
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	tokenReq = tokenReq.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
	tw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleToken(tw, tokenReq))
	require.Equal(t, http.StatusBadRequest, tw.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(tw.Body.Bytes(), &body))
	require.Equal(t, "invalid_client", body["error"])
}

func TestOAuthCIMD_ASMetadataAdvertisesSupport(t *testing.T) {
	t.Parallel()

	_, ti, _, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server/mcp/"+mcpSlug, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleGetAuthorizationServer(w, req))
	require.Equal(t, http.StatusOK, w.Code)

	var meta map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &meta))
	require.Equal(t, true, meta["client_id_metadata_document_supported"])
	require.Equal(t, []any{"authorization"}, meta["refresh_token_expiration_types_supported"])
}

func doCIMDConsentGet(t *testing.T, ti *testInstance, mcpSlug, stateID string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodGet, "/mcp/"+mcpSlug+"/connect?state="+stateID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleConsent(w, req))
	return w
}

// getCIMDClientRow reads the persisted client row for the doc server's
// client_id, which every cache assertion is made against.
func getCIMDClientRow(t *testing.T, ctx context.Context, ti *testInstance, toolset hostedToolset, clientID string) usersessions_repo.UserSessionClient {
	t.Helper()

	row, err := usersessions_repo.New(ti.conn).GetUserSessionClientByClientID(ctx, usersessions_repo.GetUserSessionClientByClientIDParams{
		UserSessionIssuerID: toolset.UserSessionIssuerID.UUID,
		ClientID:            clientID,
	})
	require.NoError(t, err)
	return row
}

// lapseCIMDCache back-dates a client's cache expiry, leaving its stored
// validator in place so the next authorize revalidates conditionally. Tests
// need it because the floor on a cache lifetime is five minutes, which no
// test can wait out.
//
// It drives the same writer the 304 path uses, with a negative lifetime the
// [5m, 24h] clamp can never produce in production. Nothing in the query
// treats a negative interval specially, so the only effect is landing the
// expiry in the past. The returned row is the state the client is in when the
// authorize under test runs, so assertions about what that authorize changed
// should compare against it rather than against the pre-lapse row.
func lapseCIMDCache(t *testing.T, ctx context.Context, ti *testInstance, client usersessions_repo.UserSessionClient) usersessions_repo.UserSessionClient {
	t.Helper()

	row, err := usersessions_repo.New(ti.conn).UpdateUserSessionClientCIMDCache(ctx, usersessions_repo.UpdateUserSessionClientCIMDCacheParams{
		ID:                   client.ID,
		CacheTtlSeconds:      -60,
		ClientIDMetadataEtag: client.ClientIDMetadataEtag,
	})
	require.NoError(t, err)
	require.True(t, row.ClientIDMetadataCacheExpiresAt.Time.Before(time.Now()), "the cache must actually be lapsed for the test to exercise a refresh")
	return row
}

// TestOAuthCIMD_RepeatAuthorizeServesFromCache pins the headline behaviour: a
// client connecting twice in quick succession costs exactly one upstream
// fetch, and the second authorize answers from the stored row even though the
// document behind it has since changed.
func TestOAuthCIMD_RepeatAuthorizeServesFromCache(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.True(t, first.ClientIDMetadataCacheExpiresAt.Valid, "the first fetch must establish a cache expiry")
	require.True(t, first.ClientIDMetadataCacheExpiresAt.Time.After(time.Now()), "a freshly written expiry must be in the future")

	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_name"] = "Renamed CIMD Client" })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	require.Equal(t, int64(1), ds.requests.Load(), "a warm cache must cost no upstream request")
	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "CIMD Integration Client", second.ClientName, "a cache hit writes nothing")
	require.Equal(t, first.ClientIDMetadataFetchedAt.Time, second.ClientIDMetadataFetchedAt.Time)
	require.Equal(t, first.ClientIDMetadataCacheExpiresAt.Time, second.ClientIDMetadataCacheExpiresAt.Time)
}

// TestOAuthCIMD_RepeatAuthorizeRefreshesClient exercises the ON CONFLICT DO
// UPDATE branch of the lazy upsert — the path a returning user hits once the
// cache has lapsed: the refetch must reuse the same row (stable id for
// consent/session FKs) while replacing the mutable metadata.
func TestOAuthCIMD_RepeatAuthorizeRefreshesClient(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)

	lapsed := lapseCIMDCache(t, ctx, ti, first)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_name"] = "Renamed CIMD Client" })
	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{redirectURI, "http://localhost:3000/other"} })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	require.Equal(t, int64(2), ds.requests.Load(), "a lapsed cache must refetch")
	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, first.ID, second.ID, "repeat authorize must update the existing row, not create a new one")
	require.Equal(t, "Renamed CIMD Client", second.ClientName)
	require.Equal(t, []string{redirectURI, "http://localhost:3000/other"}, second.RedirectUris)
	require.True(t, second.ClientIDMetadataFetchedAt.Time.After(lapsed.ClientIDMetadataFetchedAt.Time), "fetch stamp must be refreshed")
	require.True(t, second.ClientIDMetadataCacheExpiresAt.Time.After(time.Now()), "the refetch must re-establish the expiry")
}

// TestOAuthCIMD_LapsedCacheRevalidatesWithETag drives the full validator
// round trip: the first authorize stores the host's ETag, and the refresh
// after the cache lapses is conditional. The 304 must leave the stored
// document alone — including a client_name the host has since changed, which
// it never gets to report because the body is not re-sent.
func TestOAuthCIMD_LapsedCacheRevalidatesWithETag(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.etag = `"v1"` })

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, `"v1"`, first.ClientIDMetadataEtag.String, "the host's validator must be persisted")

	lapsed := lapseCIMDCache(t, ctx, ti, first)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_name"] = "Never Served" })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	require.Equal(t, int64(2), ds.requests.Load())
	require.Equal(t, int64(1), ds.conditionalRequests.Load(), "the stored validator must be replayed")

	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "CIMD Integration Client", second.ClientName, "a 304 must not blow away the cached document")
	require.Equal(t, []string{redirectURI}, second.RedirectUris)
	require.Equal(t, `"v1"`, second.ClientIDMetadataEtag.String)
	require.True(t, second.ClientIDMetadataFetchedAt.Time.After(lapsed.ClientIDMetadataFetchedAt.Time), "a revalidation is a successful fetch")
	require.True(t, second.ClientIDMetadataCacheExpiresAt.Time.After(time.Now()), "a 304 must re-establish the expiry")
}

// TestOAuthCIMD_RevalidationPicksUpRotatedDocument is the other half of the
// conditional refresh: when the host's validator has moved on it answers the
// conditional request with a body, and the rotated metadata must land in the
// row. This is how a client that changes its redirect_uris keeps working.
func TestOAuthCIMD_RevalidationPicksUpRotatedDocument(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.etag = `"v1"` })

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)

	lapseCIMDCache(t, ctx, ti, first)
	ds.set(t, func(ds *cimdDocServer) { ds.etag = `"v2"` })
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_name"] = "Rotated CIMD Client" })
	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{redirectURI, "http://localhost:3000/other"} })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	require.Equal(t, int64(1), ds.conditionalRequests.Load(), "the stale validator is still offered")
	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "Rotated CIMD Client", second.ClientName)
	require.Equal(t, []string{redirectURI, "http://localhost:3000/other"}, second.RedirectUris)
	require.Equal(t, `"v2"`, second.ClientIDMetadataEtag.String, "the superseding validator replaces the stored one")
}

// TestOAuthCIMD_PurgeForcesUnconditionalReread pins the ops lever: purging
// clears the validator along with the expiry, so the next authorize re-reads
// and re-validates a full body rather than accepting a 304 that would confirm
// the very document being purged.
func TestOAuthCIMD_PurgeForcesUnconditionalReread(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.etag = `"v1"` })

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, `"v1"`, first.ClientIDMetadataEtag.String)

	purged, err := usersessions_repo.New(ti.conn).PurgeUserSessionClientCIMDCache(ctx, usersessions_repo.PurgeUserSessionClientCIMDCacheParams{
		ID:        first.ID,
		ProjectID: first.ProjectID.UUID,
	})
	require.NoError(t, err)
	require.False(t, purged.ClientIDMetadataCacheExpiresAt.Valid)
	require.False(t, purged.ClientIDMetadataEtag.Valid)

	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_name"] = "Renamed After Purge" })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	require.Equal(t, int64(2), ds.requests.Load())
	require.Zero(t, ds.conditionalRequests.Load(), "a purge must leave nothing to revalidate against")
	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, "Renamed After Purge", second.ClientName)
	require.Equal(t, `"v1"`, second.ClientIDMetadataEtag.String, "the re-read stores the host's validator again")
}

// TestOAuthCIMD_UpstreamMaxAgeClampedToFloor pins the lower bound: a host
// asking for two minutes gets the five minute floor, so an unauthenticated
// endpoint cannot be pushed into fetching on every authorize.
func TestOAuthCIMD_UpstreamMaxAgeClampedToFloor(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.cacheControl = "public, max-age=120" })

	before := time.Now()
	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)

	row := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.True(t, row.ClientIDMetadataCacheExpiresAt.Time.After(before.Add(4*time.Minute)), "max-age below the floor must be raised to it")
	require.True(t, row.ClientIDMetadataCacheExpiresAt.Time.Before(before.Add(6*time.Minute)), "the floor must not be exceeded either")
}

// TestOAuthCIMD_RefreshFailureDoesNotPoisonCache pins the fail-closed rule: a
// failing document host aborts the authorize (-02 §5.1) and leaves every
// cache column exactly as it was, so nothing stale is served and no expiry is
// silently extended.
func TestOAuthCIMD_RefreshFailureDoesNotPoisonCache(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)

	lapsed := lapseCIMDCache(t, ctx, ti, first)
	ds.set(t, func(ds *cimdDocServer) { ds.status = http.StatusInternalServerError })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusBadRequest, w.Code, "a failed refresh aborts rather than serving stale")

	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, "CIMD Integration Client", second.ClientName)
	require.True(t, second.ClientIDMetadataCacheExpiresAt.Time.Equal(lapsed.ClientIDMetadataCacheExpiresAt.Time), "a failed refresh must not extend the expiry")
	require.Equal(t, lapsed.ClientIDMetadataFetchedAt.Time, second.ClientIDMetadataFetchedAt.Time, "a failed refresh must not move the fetch stamp")
}

// TestOAuthCIMD_InvalidDocumentOnRefreshDoesNotPoisonCache is the same rule
// for a host that answers 200 with something unparseable: an error response
// and an invalid document are both uncacheable (-02 §5.2).
func TestOAuthCIMD_InvalidDocumentOnRefreshDoesNotPoisonCache(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	mcpSlug := toolset.McpSlug.String
	redirectURI := "http://127.0.0.1:33418/callback"

	w := doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	first := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)

	lapsed := lapseCIMDCache(t, ctx, ti, first)
	// A document that no longer satisfies the spec: -02 §4.1 forbids a
	// client_secret in a document that is public by definition.
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_secret"] = "leaked" })

	w = doCIMDAuthorize(t, ti, mcpSlug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")

	second := getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	require.Equal(t, "CIMD Integration Client", second.ClientName)
	require.True(t, second.ClientIDMetadataCacheExpiresAt.Time.Equal(lapsed.ClientIDMetadataCacheExpiresAt.Time), "an invalid document must not refresh the expiry")
}

// TestOAuthCIMD_SecretBearingCollisionRejected pins the upsert guard: a
// pre-existing row sharing the client_id but carrying a secret hash must
// surface as invalid_client, not as a CHECK-constraint 500 and not as a
// silent rewrite of a confidential client into a CIMD one.
func TestOAuthCIMD_SecretBearingCollisionRejected(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)

	_, err := usersessions_repo.New(ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		UserSessionIssuerID:     toolset.UserSessionIssuerID.UUID,
		ClientID:                ds.clientID,
		ClientSecretHash:        conv.ToPGText("bcrypt-hash-placeholder"),
		ClientName:              "Confidential DCR Client",
		RedirectUris:            []string{"http://127.0.0.1:33418/callback"},
		ClientSecretExpiresAt:   pgtype.Timestamptz{},
		TokenEndpointAuthMethod: "client_secret_basic",
	})
	require.NoError(t, err)

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")

	row, err := usersessions_repo.New(ti.conn).GetUserSessionClientByClientID(ctx, usersessions_repo.GetUserSessionClientByClientIDParams{
		UserSessionIssuerID: toolset.UserSessionIssuerID.UUID,
		ClientID:            ds.clientID,
	})
	require.NoError(t, err)
	require.Equal(t, "Confidential DCR Client", row.ClientName, "the secret-bearing row must be left untouched")
	require.False(t, row.ClientIDMetadataUri.Valid)
}

// TestOAuthCIMD_LoopbackQueryInjectionRejected: the loopback carve-out may
// vary ONLY the port — extra query parameters on the requested redirect_uri
// must not match a registered URI without them.
func TestOAuthCIMD_LoopbackQueryInjectionRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/callback?injected=1", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}

// TestOAuthCIMD_LoopbackUserinfoRejected: userinfo in the requested
// redirect_uri must never match — it would make the victim's browser send
// attacker-chosen Basic credentials to the local listener.
func TestOAuthCIMD_LoopbackUserinfoRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://user:pass@127.0.0.1:51423/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}

// TestOAuthDCR_LoopbackPortVarianceRejected: the loopback variable-port
// carve-out is CIMD-only; DCR-registered rows keep byte-exact matching.
func TestOAuthDCR_LoopbackPortVarianceRejected(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, _, client := seedPrivateToolsetWithIssuer(t, ctx, ti)

	// The seeded DCR client registers http://localhost:3000/callback.
	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, client.ClientID, "http://localhost:9999/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}

// TestOAuthCIMD_FetchFailureAndInvalidDocumentLookAlike pins that /authorize
// answers an unreachable document, a document that is not JSON, and a JSON
// document that fails validation with the same status, error code and
// description. The page body is not compared: each render carries its own CSP
// nonce, timestamp and presented client_id. Any difference in what is compared
// would tell an anonymous caller whether a host it chose is reachable through
// Speakeasy.
func TestOAuthCIMD_FetchFailureAndInvalidDocumentLookAlike(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	authorize := func(clientID string) *httptest.ResponseRecorder {
		return doCIMDAuthorize(t, ti, toolset.McpSlug.String, clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	}

	// One client_id throughout, so only the document host's answer differs.
	ds.set(t, func(ds *cimdDocServer) { ds.status = http.StatusNotFound })
	missing := authorize(ds.clientID)
	ds.set(t, func(ds *cimdDocServer) {
		ds.status = 0
		ds.doc["client_id"] = ds.srv.URL + "/oauth/other.json"
	})
	invalid := authorize(ds.clientID)

	for name, w := range map[string]*httptest.ResponseRecorder{"missing": missing, "invalid": invalid} {
		body := oauthtest.RequireAuthorizationErrorPage(t, w, http.StatusBadRequest)
		require.Equal(t, "invalid_client", body.Code, name)
		require.Equal(t, "the client metadata document could not be retrieved or is not valid", body.Description, name)
	}
}

// TestOAuthCIMD_ConsentEscapesHostileClientName: client_name is
// attacker-chosen for any accepted document; the consent page must render it
// inert.
func TestOAuthCIMD_ConsentEscapesHostileClientName(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["client_name"] = `<img src=x onerror=alert(1)> Client` })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	consentLoc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)

	cw := doCIMDConsentGet(t, ti, toolset.McpSlug.String, consentLoc.Query().Get("state"), w.Result().Cookies()...)
	require.Equal(t, http.StatusOK, cw.Code)
	require.NotContains(t, cw.Body.String(), "<img src=x")
	require.Contains(t, cw.Body.String(), "&lt;img src=x onerror=alert(1)&gt; Client")
}

// TestOAuthCIMD_ConsentNoLoopbackWarningForSameOriginRedirect: the loopback
// caution is scoped to loopback redirects; a same-origin https redirect
// shows the trust anchor without the warning.
func TestOAuthCIMD_ConsentNoLoopbackWarningForSameOriginRedirect(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	redirectURI := ds.srv.URL + "/callback"
	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{redirectURI} })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	consentLoc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)

	cw := doCIMDConsentGet(t, ti, toolset.McpSlug.String, consentLoc.Query().Get("state"), w.Result().Cookies()...)
	require.Equal(t, http.StatusOK, cw.Code)
	require.Contains(t, cw.Body.String(), "Client verified from")
	require.NotContains(t, cw.Body.String(), "local address on your")
}

// TestOAuthCIMD_LoopbackEncodedPathRejected: the variable-port exception
// compares escaped components, so a percent-encoding variant of a registered
// path must not match.
func TestOAuthCIMD_LoopbackEncodedPathRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)

	// The document registers /callback; /%63allback decodes to the same
	// path but is a different URI byte-for-byte.
	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/%63allback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}

// TestOAuthCIMD_LoopbackFragmentRejected: a fragment on the requested
// redirect_uri (prohibited by RFC 6749 section 3.1.2) must not match a
// registered URI without one.
func TestOAuthCIMD_LoopbackFragmentRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/callback#frag", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}

// TestOAuthCIMD_LoopbackEmptyFragmentRegistrationRejected: a registered URI
// carrying an explicit empty fragment ("...#") must not satisfy the
// variable-port exception for a fragment-less request. URL.String() drops a
// bare "#", so without the raw-string fragment guard the two would compare
// equal despite differing by more than the port.
func TestOAuthCIMD_LoopbackEmptyFragmentRegistrationRejected(t *testing.T) {
	t.Parallel()

	_, ti, ds, toolset := newTestCIMDService(t)
	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{"http://127.0.0.1:33418/callback#"} })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
}
