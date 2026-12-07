package mcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func setIssuerRedirectHosts(t *testing.T, ctx context.Context, ti *testInstance, id uuid.UUID, hosts ...string) {
	t.Helper()
	authCtx := requireProjectAuthContext(t, ctx)
	_, err := usersessions_repo.New(ti.conn).UpdateUserSessionIssuer(ctx, usersessions_repo.UpdateUserSessionIssuerParams{
		AllowedRedirectHosts: hosts,
		ID:                   id,
		ProjectID:            *authCtx.ProjectID,
	})
	require.NoError(t, err)
}

func TestOAuthIssuerRedirectHostsDCR(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"endpoint", "shared"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			rec := recordConnections(t, ti)
			f := seedSharedIssuer(t, ctx, ti)
			path := "/mcp/" + f.slugA
			if route == "shared" {
				path = "/oauth/usi/" + f.issuer.ID.String()
			}
			mux := goahttp.NewMuxer()
			mcp.Attach(mux, ti.service.Service, nil)
			setIssuerRedirectHosts(t, ctx, ti, f.issuer.ID, "localhost")

			// One disallowed URI rejects the entire registration.
			body := `{"client_name":"Test client","redirect_uris":["` + sharedTestRedirectURI + `","https://other.example/callback"],"token_endpoint_auth_method":"none"}`
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, path+"/register", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var registrationError map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &registrationError))
			require.Equal(t, "invalid_redirect_uri", registrationError["error"])
			if route == "endpoint" {
				rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)
			}

			clientID := registerErrorTestClient(t, ctx, mux, path, sharedTestRedirectURI)
			q := url.Values{
				"response_type":         {"code"},
				"client_id":             {clientID},
				"redirect_uri":          {sharedTestRedirectURI},
				"code_challenge":        {pkceChallenge(pkceVerifier(t))},
				"code_challenge_method": {"S256"},
			}
			if route == "shared" {
				q.Set("resource", f.resource(ti, f.slugA))
			}
			authorize := func() *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path+"/authorize?"+q.Encode(), nil))
				return w
			}
			require.Equal(t, http.StatusFound, authorize().Code)

			setIssuerRedirectHosts(t, ctx, ti, f.issuer.ID, "other.example")
			before := len(rec.Rows())
			w = authorize()
			requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
			require.Empty(t, w.Header().Get("Location"))
			rows := rec.Rows()
			require.Len(t, rows, before+1)
			require.Equal(t, mcpconnectionattempts.StepInboundAuthorize.String(), rows[before].Step)
			require.Equal(t, mcpconnectionattempts.CodeRedirectHostDenied.String(), rows[before].Reason)
			require.True(t, rows[before].IsFinal)
			if route == "shared" {
				// A rejected resource would normally auto-redirect to this
				// registered loopback URI, even before authentication.
				q.Del("resource")
				w = authorize()
				requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_target")
				require.Empty(t, w.Header().Get("Location"))
			}
		})
	}
}

func TestOAuthIssuerRedirectHostsCIMD(t *testing.T) {
	t.Parallel()
	ctx, ti, ds, toolset := newTestCIMDService(t)
	rec := recordConnections(t, ti)
	issuerID := toolset.UserSessionIssuerID.UUID
	setIssuerRedirectHosts(t, ctx, ti, issuerID, "127.0.0.1")
	const registeredURI = "http://127.0.0.1:33418/callback"
	ds.set(t, func(ds *cimdDocServer) {
		ds.doc["redirect_uris"] = []any{registeredURI, "https://other.example/callback"}
	})
	// A metadata document is global to the client, so a callback on another
	// host does not disqualify the callbacks this issuer allows.
	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "https://other.example/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"))
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)

	authorize := func() *httptest.ResponseRecorder {
		// A different port preserves CIMD's native loopback port matching.
		return doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/callback", pkceChallenge(pkceVerifier(t)))
	}
	require.Equal(t, http.StatusFound, authorize().Code)
	requests := ds.requests.Load()

	setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example")
	w = authorize()
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"))
	require.Equal(t, requests, ds.requests.Load(), "a warm cache must not circumvent current policy or cause a refetch")
}

func TestOAuthIssuerRedirectHostsCIMDDeniedBeforeFetch(t *testing.T) {
	t.Parallel()
	ctx, ti, ds, toolset := newTestCIMDService(t)
	rec := recordConnections(t, ti)
	setIssuerRedirectHosts(t, ctx, ti, toolset.UserSessionIssuerID.UUID, "allowed.example")
	// A failing document host would answer with a retryable fetch failure if
	// the document were fetched at all.
	ds.set(t, func(ds *cimdDocServer) { ds.status = http.StatusInternalServerError })

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"))
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)
	require.Zero(t, ds.requests.Load(), "a callback host the policy denies must not cause a document fetch")
}

func TestOAuthIssuerRedirectHostsCIMDPolicyChangedDuringFetch(t *testing.T) {
	t.Parallel()
	ctx, ti, ds, toolset := newTestCIMDService(t)
	rec := recordConnections(t, ti)
	issuerID := toolset.UserSessionIssuerID.UUID
	setIssuerRedirectHosts(t, ctx, ti, issuerID, "127.0.0.1")
	ds.onFetch = func() { setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example") }

	w := doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:33418/callback", pkceChallenge(pkceVerifier(t)))
	require.Equal(t, int64(1), ds.requests.Load())
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"), "no sign-in may start for a callback host removed during the fetch")
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)
}

// seedRedirectHostsDCRClient registers a client without a metadata document,
// so the redirect host policy is first checked after the gateway check.
func seedRedirectHostsDCRClient(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, redirectURI string) string {
	t.Helper()
	client, err := usersessions_repo.New(ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		ClientID: "client-" + uuid.NewString(), ClientName: "Test client", RedirectUris: []string{redirectURI},
		TokenEndpointAuthMethod: "none", UserSessionIssuerID: issuerID,
	})
	require.NoError(t, err)
	return client.ClientID
}

func TestOAuthIssuerRedirectHostsDeniedBeforeRetryableGatewayFailure(t *testing.T) {
	t.Parallel()
	idpURL, err := url.Parse("https://idp.example.com/authorize?state=challenge123")
	require.NoError(t, err)
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{buildAuthURLResult: idpURL})
	rec := recordConnections(t, ti)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	authCtx := requireProjectAuthContext(t, ctx)
	clientID := seedRedirectHostsDCRClient(t, ctx, ti, issuer.ID, cimdLoopbackRedirect)
	// An active block on another tool plus an unreadable catalog makes the
	// gateway check fail as retryable.
	blockTarget(t, ctx, ti, authCtx.ActiveOrganizationID, "cursor")
	ti.service.FailAIToolCatalogRead(errAIToolReadUnavailable)

	setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "other.example")
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(w, authorizeRequest(t, toolset.McpSlug.String, clientID, cimdLoopbackRedirect)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"))
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)

	setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "127.0.0.1")
	w = httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(w, authorizeRequest(t, toolset.McpSlug.String, clientID, cimdLoopbackRedirect)))
	requireAuthorizeOAuthError(t, w, http.StatusServiceUnavailable, "temporarily_unavailable")
}

func TestOAuthIssuerRedirectHostsPolicyChangedDuringGatewayCheck(t *testing.T) {
	t.Parallel()
	idpURL, err := url.Parse("https://idp.example.com/authorize?state=challenge123")
	require.NoError(t, err)
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{buildAuthURLResult: idpURL})
	rec := recordConnections(t, ti)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	clientID := seedRedirectHostsDCRClient(t, ctx, ti, issuer.ID, cimdLoopbackRedirect)
	setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "127.0.0.1")

	w := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(w, authorizeRequest(t, toolset.McpSlug.String, clientID, cimdLoopbackRedirect)))
	require.Equal(t, http.StatusFound, w.Code, "the allowed host starts a sign-in")

	ti.service.HookAIToolBlockedIDsRead(func() { setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "other.example") })
	w = httptest.NewRecorder()
	require.NoError(t, ti.service.HandleAuthorize(w, authorizeRequest(t, toolset.McpSlug.String, clientID, cimdLoopbackRedirect)))
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"), "no sign-in may start for a host removed during the gateway check")
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)
}

func TestOAuthIssuerRedirectHostsPendingChallenge(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, _, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	issuerID := toolset.UserSessionIssuerID.UUID
	subject := urn.NewUserSubject("test-user")
	challenge := mcp.AuthnChallengeState{
		ID:                  uuid.NewString(),
		UserSessionIssuerID: issuerID,
		Endpoint: mcp.EndpointRef{
			McpSlug:        toolset.McpSlug.String,
			McpServerID:    uuid.NullUUID{UUID: toolset.ID, Valid: true},
			CustomDomainID: toolset.CustomDomainID,
		},
		ClientID:    client.ClientID,
		RedirectURI: client.RedirectUris[0],
		CSRFToken:   "csrf-token",
		Subject:     &subject,
		CreatedAt:   time.Now(),
	}
	setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example")

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", toolset.McpSlug.String)
	requestCtx := context.WithValue(t.Context(), chi.RouteCtxKey, rctx)
	for _, action := range []string{"approve", "deny"} {
		challenge.ID = uuid.NewString()
		require.NoError(t, ti.authnChallengeCache.Store(ctx, challenge))
		form := url.Values{"state": {challenge.ID}, "csrf_token": {challenge.CSRFToken}, "action": {action}}
		req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/mcp/"+toolset.McpSlug.String+"/connect", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		require.ErrorContains(t, ti.service.HandleConsent(w, req), "redirect_uri host is not allowed by this issuer")
		require.Empty(t, w.Header().Get("Location"))
	}

	challenge.ID = uuid.NewString()
	challenge.Subject = nil
	require.NoError(t, ti.authnChallengeCache.Store(ctx, challenge))
	q := url.Values{"state": {challenge.ID}, "error": {"access_denied"}}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/idp_callback?"+q.Encode(), nil)
	w := httptest.NewRecorder()
	require.ErrorContains(t, ti.service.HandleIDPCallback(w, req), "redirect_uri host is not allowed by this issuer")
	require.Empty(t, w.Header().Get("Location"))

	challenge.ID = uuid.NewString()
	clientID := uuid.New()
	callbackPath := "/mcp/idp_callback/" + clientID.String()
	const callbackOrigin = "https://callback.example"
	challenge.Federation = &mcp.FederatedChallenge{StartPhase: "ready", ClientID: clientID, CallbackURL: callbackOrigin + callbackPath}
	require.NoError(t, ti.authnChallengeCache.Store(ctx, challenge))
	q.Set("state", challenge.ID)
	callbackCtx := requestorigin.WithContext(t.Context(), requestorigin.Origin{Surface: requestorigin.SurfacePlatform, BaseURL: callbackOrigin})
	req = idpCallbackRequest(callbackCtx, callbackOrigin, callbackPath, clientID.String(), q, nil)
	w = httptest.NewRecorder()
	require.ErrorContains(t, ti.service.HandleIDPCallback(w, req), "redirect_uri host is not allowed by this issuer")
	require.Empty(t, w.Header().Get("Location"))
	_, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+challenge.ID)
	require.NoError(t, err, "callback without browser proof must leave the challenge usable")
}

func TestOAuthIssuerRedirectHostsRecheckedAfterPrivateAuthorityLookup(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	toolset, _, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	authCtx := requireProjectAuthContext(t, ctx)
	issuerID := toolset.UserSessionIssuerID.UUID
	setIssuerRedirectHosts(t, ctx, ti, issuerID, "127.0.0.1", "localhost")

	rows, err := testrepo.New(ti.conn).SetMCPServerNetworkAccessModeFixture(ctx, testrepo.SetMCPServerNetworkAccessModeFixtureParams{
		ID: toolset.ID, ProjectID: toolset.ProjectID, NetworkAccessMode: conv.ToPGText("dual"),
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)
	ingressID := uuid.New()
	const privateBaseURL = "https://redirect-hosts.example.ts.net"
	require.NoError(t, testrepo.New(ti.conn).InsertNetworkIngressFixture(ctx, testrepo.InsertNetworkIngressFixtureParams{
		ID: ingressID, OrganizationID: authCtx.ActiveOrganizationID, DnsName: conv.ToPGText("redirect-hosts.example.ts.net"),
	}))
	clientID := uuid.New()
	callbackPath := "/mcp/idp_callback/" + clientID.String()
	const callbackOrigin = "https://callback.example"
	newChallenge := func() mcp.AuthnChallengeState {
		return mcp.AuthnChallengeState{
			ID:                  uuid.NewString(),
			UserSessionIssuerID: issuerID,
			Endpoint: mcp.EndpointRef{
				McpSlug:        toolset.McpSlug.String,
				McpServerID:    uuid.NullUUID{UUID: toolset.ID, Valid: true},
				CustomDomainID: toolset.CustomDomainID,
				BaseURL:        privateBaseURL,
				Authority: networkingress.Authority{
					Surface: requestorigin.SurfacePrivateNetwork, BaseURL: privateBaseURL,
					OrganizationID: authCtx.ActiveOrganizationID, NetworkIngressID: ingressID, NamespaceKind: networkingress.NamespacePlatform,
				},
			},
			ClientID:    client.ClientID,
			RedirectURI: client.RedirectUris[0],
			State:       "client-state",
			CSRFToken:   "csrf-token",
			CreatedAt:   time.Now(),
			Federation:  &mcp.FederatedChallenge{StartPhase: "ready", ClientID: clientID, CallbackURL: callbackOrigin + callbackPath},
		}
	}
	callbackCtx := requestorigin.WithContext(t.Context(), requestorigin.Origin{Surface: requestorigin.SurfacePlatform, BaseURL: callbackOrigin})
	callback := func(challenge mcp.AuthnChallengeState) (*httptest.ResponseRecorder, error) {
		q := url.Values{"state": {challenge.ID}, "error": {"access_denied"}}
		w := httptest.NewRecorder()
		return w, ti.service.HandleIDPCallback(w, idpCallbackRequest(callbackCtx, callbackOrigin, callbackPath, clientID.String(), q, nil))
	}

	// While the host is allowed, an unbound callback returns its error to the client.
	allowed := newChallenge()
	require.NoError(t, ti.authnChallengeCache.Store(ctx, allowed))
	w, err := callback(allowed)
	require.NoError(t, err)
	require.Contains(t, w.Header().Get("Location"), "client-state")

	// Remove the host while the callback waits on the live authority lookup.
	denied := newChallenge()
	require.NoError(t, ti.authnChallengeCache.Store(ctx, denied))
	lock := testenv.BeginTx(t, ctx, ti.conn)
	require.NoError(t, testrepo.New(lock).LockNetworkIngressesTableFixture(ctx))
	type result struct {
		w   *httptest.ResponseRecorder
		err error
	}
	done := make(chan result, 1)
	go func() {
		w, err := callback(denied)
		done <- result{w: w, err: err}
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(lock), "%GetLiveNetworkIngressAuthority :one%")
	setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example")
	require.NoError(t, lock.Commit(ctx))

	got := <-done
	require.ErrorContains(t, got.err, "redirect_uri host is not allowed by this issuer")
	require.Empty(t, got.w.Header().Get("Location"))
	_, err = ti.authnChallengeCache.Get(ctx, "authnChallenge:"+denied.ID)
	require.NoError(t, err, "an unbound callback must leave the challenge usable")
}

func TestOAuthIssuerRedirectHostsRecheckedAtTokenExchange(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	rec := recordConnections(t, ti)
	toolset, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)

	// A code already sent to the callback cannot be redeemed once the issuer
	// stops allowing its host, and the refusal burns it.
	code, verifier := seedAuthorizationCode(t, ctx, ti, toolset, client)
	setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "other.example")
	w := postForm(t, ti, toolset.McpSlug.String, "token", codeGrantForm(client, code, verifier))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	requireTokenOAuthError(t, w, "invalid_grant")
	requireTokenErrorDescription(t, w, "redirect_uri host is not allowed by this issuer")
	rec.RequireEnded(mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeRedirectHostDenied)

	w = postForm(t, ti, toolset.McpSlug.String, "token", codeGrantForm(client, code, verifier))
	requireTokenOAuthError(t, w, "invalid_grant")
	requireTokenErrorDescription(t, w, "code not found or expired")
}

// holdIssuerRedirectHostsChange narrows the issuer's hosts in an open
// transaction, which holds the issuer row lock until the caller commits.
func holdIssuerRedirectHostsChange(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, hosts ...string) pgx.Tx {
	t.Helper()
	authCtx := requireProjectAuthContext(t, ctx)
	tx := testenv.BeginTx(t, ctx, ti.conn)
	_, err := usersessions_repo.New(tx).UpdateUserSessionIssuer(ctx, usersessions_repo.UpdateUserSessionIssuerParams{AllowedRedirectHosts: hosts, ID: issuerID, ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	return tx
}

func TestOAuthIssuerRedirectHostsLockedAtTokenIssuance(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"human", "agent"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			fx := newAgentConsentFixture(t, ctx, ti)
			verifier := "verifier-" + uuid.NewString()
			sum := sha256.Sum256([]byte(verifier))
			grant := mcp.UserSessionGrant{
				Code:                "code-" + uuid.NewString(),
				UserSessionIssuerID: fx.target.UserSessionIssuerID,
				UserSessionClientID: fx.client.ID,
				ClientID:            fx.client.ClientID,
				RedirectURI:         fx.client.RedirectUris[0],
				CodeChallenge:       base64.RawURLEncoding.EncodeToString(sum[:]),
				CodeChallengeMethod: "S256",
				Subject:             urn.NewUserSubject(fx.userID),
				CreatedAt:           time.Now(),
			}
			if kind == "agent" {
				// An agent code takes the agent admission path, which opens the
				// issuance transaction before its own locks and checks.
				agent := createConsentAgent(t, ctx, ti, fx, "Token subject agent")
				seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, fx.userID, fx.target.MCPResourceID.String())
				seedPrincipalMCPConnectGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), fx.target.MCPResourceID)
				grant.Code = "agent-v1." + uuid.NewString()
				grant.AgentAuthorization = &mcp.AgentAuthorizationResult{AgentID: agent.ID, AuthorizerUserID: fx.userID, Target: fx.target}
			}
			grantCache := cache.NewTypedObjectCache[mcp.UserSessionGrant](ti.logger, ti.cacheAdapter, cache.SuffixNone)
			require.NoError(t, grantCache.Store(ctx, grant))
			form := url.Values{
				"grant_type":    {"authorization_code"},
				"code":          {grant.Code},
				"redirect_uri":  {grant.RedirectURI},
				"client_id":     {fx.client.ClientID},
				"code_verifier": {verifier},
			}
			exchange := func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.toolset.McpSlug.String+"/token", strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				route := chi.NewRouteContext()
				route.URLParams.Add("mcpSlug", fx.toolset.McpSlug.String)
				return req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, route))
			}

			// Issuance waits for an in-flight host removal and then sees it.
			tx := holdIssuerRedirectHostsChange(t, ctx, ti, fx.target.UserSessionIssuerID, "other.example")
			type result struct {
				w   *httptest.ResponseRecorder
				err error
			}
			done := make(chan result, 1)
			req := exchange()
			go func() {
				w := httptest.NewRecorder()
				done <- result{w: w, err: ti.service.HandleToken(w, req)}
			}()
			testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(tx), "%LockUserSessionIssuerRedirectHostsForIssuance :one%")
			require.Empty(t, done, "issuance must wait for the issuer change")
			require.NoError(t, tx.Commit(ctx))

			got := <-done
			require.NoError(t, got.err)
			requireTokenOAuthError(t, got.w, "invalid_grant")
			requireTokenErrorDescription(t, got.w, "redirect_uri host is not allowed by this issuer")
			sessions, err := usersessions_repo.New(ti.conn).CountActiveUserSessionsByClientIDs(ctx, []uuid.UUID{fx.client.ID})
			require.NoError(t, err)
			require.Empty(t, sessions, "no session is issued")

			// The refusal burned the code.
			replay := httptest.NewRecorder()
			require.NoError(t, ti.service.HandleToken(replay, exchange()))
			requireTokenOAuthError(t, replay, "invalid_grant")
			requireTokenErrorDescription(t, replay, "code not found or expired")
		})
	}
}

func TestOAuthIssuerRedirectHostsLockedAtConsentApproval(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	projectID, orgID := consentTestTenant(t, ctx)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	endpoint, stateID, _ := mintConsentEndpointState(t, ctx, ti, projectID, orgID, issuerID, "redirect-host-approval-lock")
	registerPageClient(t, ctx, consentActionFixture{ti: ti, shared: issuerID})
	require.NoError(t, ti.service.RequireUserSessionIssuer(ctx, endpoint))

	// The approval waits for an in-flight host removal and then refuses.
	tx := holdIssuerRedirectHostsChange(t, ctx, ti, issuerID, "other.example")
	type result struct {
		w   *httptest.ResponseRecorder
		err error
	}
	done := make(chan result, 1)
	go func() {
		form := url.Values{"state": {stateID}, "csrf_token": {"csrf-token"}, "action": {"approve"}}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+endpoint.Slug+"/connect", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		done <- result{w: w, err: ti.service.ServeConsent(w, req, endpoint)}
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(tx), "%LockUserSessionIssuerRedirectHostsForIssuance :one%")
	require.NoError(t, tx.Commit(ctx))

	got := <-done
	require.ErrorContains(t, got.err, "redirect_uri host is not allowed by this issuer")
	require.Empty(t, got.w.Header().Get("Location"))
}

func TestOAuthIssuerRedirectHostsRecheckedAtHumanConsent(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "deny"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPService(t)
			projectID, orgID := consentTestTenant(t, ctx)
			issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
			endpoint, stateID, _ := mintConsentEndpointState(t, ctx, ti, projectID, orgID, issuerID, "redirect-host-consent")
			registerPageClient(t, ctx, consentActionFixture{ti: ti, shared: issuerID})

			// The POST receives the already resolved endpoint. The issuer policy
			// changes before final consent can send a client redirect.
			require.NoError(t, ti.service.RequireUserSessionIssuer(ctx, endpoint))
			setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example")
			form := url.Values{"state": {stateID}, "csrf_token": {"csrf-token"}, "action": {action}}
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp/"+endpoint.Slug+"/connect", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			require.ErrorContains(t, ti.service.ServeConsent(w, req, endpoint), "redirect_uri host is not allowed by this issuer")
			require.Empty(t, w.Header().Get("Location"))
		})
	}
}

func TestOAuthIssuerRedirectHostsRecheckedAfterAgentEligibility(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, fx.userID, fx.target.MCPResourceID.String())
	agent := createConsentAgent(t, ctx, ti, fx, "Approved agent")
	seedPrincipalMCPConnectGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), fx.target.MCPResourceID)

	// The POST looks the agent up while checking the selection, consumes the
	// challenge, loads the final endpoint, then looks the agent up again in
	// final eligibility. Hand a table lock from one transaction to the next
	// so each agents read waits in turn, and remove the callback host only
	// when an agent lookup waits after the challenge is consumed. One lookup
	// can wait twice (statement preparation and execution); the consumed
	// challenge, not a count, identifies final eligibility.
	lockAgents := func() (pgx.Tx, error) {
		tx := testenv.BeginTx(t, ctx, ti.conn)
		if err := testrepo.New(tx).LockAgentsTableFixture(ctx); err != nil {
			return nil, fmt.Errorf("lock agents table: %w", err)
		}
		return tx, nil
	}
	holder, err := lockAgents()
	require.NoError(t, err)
	type result struct {
		w   *httptest.ResponseRecorder
		err error
	}
	done := make(chan result, 1)
	go func() {
		w, err := serveAgentConsentPost(t, ctx, ti, fx, agent.ID)
		done <- result{w: w, err: err}
	}()
	for {
		pid := testenv.BackendPID(holder)
		testenv.WaitForBackendsBlockedBy(t, ctx, ti.conn, pid, 1)
		holderPID, clamped := conv.ClampedUintToInt32(uint(pid))
		require.False(t, clamped)
		lookup, err := testrepo.New(ti.conn).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: holderPID, QueryPattern: "%GetAgentByID :one%"})
		require.NoError(t, err)
		if lookup {
			_, err := ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
			if err != nil {
				require.ErrorIs(t, err, redisCache.ErrCacheMiss)
				break
			}
		}
		// Queue the next lock behind the waiting read, then let the read run.
		next := make(chan pgx.Tx, 1)
		nextErr := make(chan error, 1)
		go func() {
			tx, err := lockAgents()
			nextErr <- err
			next <- tx
		}()
		testenv.WaitForBackendsBlockedBy(t, ctx, ti.conn, pid, 2)
		require.NoError(t, holder.Commit(ctx))
		require.NoError(t, <-nextErr)
		holder = <-next
	}
	setIssuerRedirectHosts(t, ctx, ti, fx.target.UserSessionIssuerID, "other.example")
	require.NoError(t, holder.Commit(ctx))

	got := <-done
	require.ErrorContains(t, got.err, "redirect_uri host is not allowed by this issuer")
	require.Empty(t, got.w.Header().Get("Location"))
}

func TestOAuthIssuerRedirectHostsRecheckedAfterConsentGrantStore(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, fx.userID, fx.target.MCPResourceID.String())
	agent := createConsentAgent(t, ctx, ti, fx, "Approved agent")
	seedPrincipalMCPConnectGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), fx.target.MCPResourceID)

	// Remove the callback host while consent cleans up its tool inventory,
	// which happens after the grant is stored and before the final policy
	// read.
	grantKeys := ti.service.RecordUserSessionGrantKeys()
	evictions := 0
	ti.service.HookConsentInventoryEviction(func() {
		evictions++
		require.Len(t, grantKeys(), 1, "inventory cleanup runs after the grant is stored")
		setIssuerRedirectHosts(t, ctx, ti, fx.target.UserSessionIssuerID, "other.example")
	})

	w, err := serveAgentConsentPost(t, ctx, ti, fx, agent.ID)
	require.ErrorContains(t, err, "redirect_uri host is not allowed by this issuer")
	require.Empty(t, w.Header().Get("Location"))
	require.Equal(t, 1, evictions, "a refusal after cleanup does not evict the inventory again")
	keys := grantKeys()
	require.Len(t, keys, 1)
	stored, err := ti.service.UserSessionGrantStored(ctx, keys[0])
	require.NoError(t, err)
	require.False(t, stored, "the refused grant is deleted")
}

// A request canceled after the grant is stored fails the final policy read.
// The stored grant must still be deleted, though the request context is gone.
func TestOAuthIssuerRedirectHostsCanceledConsentDeletesStoredGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	fx := newAgentConsentFixture(t, ctx, ti)
	seedUserMCPConnectGrant(t, ctx, ti.conn, fx.orgID, fx.userID, fx.target.MCPResourceID.String())
	agent := createConsentAgent(t, ctx, ti, fx, "Approved agent")
	seedPrincipalMCPConnectGrant(t, ctx, ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeAgent, agent.ID.String()), fx.target.MCPResourceID)

	grantKeys := ti.service.RecordUserSessionGrantKeys()
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ti.service.HookConsentInventoryEviction(func() {
		require.Len(t, grantKeys(), 1, "inventory cleanup runs after the grant is stored")
		cancel()
	})

	w, err := serveAgentConsentPost(t, reqCtx, ti, fx, agent.ID)
	require.Error(t, err)
	require.Empty(t, w.Header().Get("Location"))
	keys := grantKeys()
	require.Len(t, keys, 1)
	stored, err := ti.service.UserSessionGrantStored(ctx, keys[0])
	require.NoError(t, err)
	require.False(t, stored, "the refused grant is deleted with an uncanceled context")
}

func TestOAuthIssuerRedirectHostsRecheckedAfterProviderFailure(t *testing.T) {
	t.Parallel()
	ctx, p := beginPerClientFederation(t, false)
	p.issueCode(t)
	updateResult := make(chan error, 1)
	p.f.provider.mu.Lock()
	p.f.provider.beforeTokenResponse = func() bool {
		_, err := usersessions_repo.New(p.f.ti.conn).UpdateOrganizationUserSessionIssuer(ctx, usersessions_repo.UpdateOrganizationUserSessionIssuerParams{
			ID: p.f.issuerID, OrganizationID: p.f.organizationID, AllowedRedirectHosts: []string{"other.example"},
		})
		updateResult <- err
		return false
	}
	p.f.provider.mu.Unlock()

	query := url.Values{"state": {p.id}, "code": {"one-use-code"}}
	result := httptest.NewRecorder()
	err := p.f.ti.service.HandleIDPCallback(result, p.callback(ctx, p.callbackPath, p.f.clientID.String(), query))
	require.Equal(t, 1, p.f.provider.exchangeCount())
	select {
	case updateErr := <-updateResult:
		require.NoError(t, updateErr)
	default:
		t.Fatal("provider did not run the redirect policy update")
	}
	require.ErrorContains(t, err, "redirect_uri host is not allowed by this issuer")
	require.Empty(t, result.Header().Get("Location"))
}

func TestOAuthIssuerRedirectHostsRecheckedAfterDiscoveryFailure(t *testing.T) {
	t.Parallel()
	ctx, f := newFederationLoginFixture(t, true)
	updateResult := make(chan error, 1)
	f.provider.mu.Lock()
	f.provider.beforeDiscoveryResponse = func() bool {
		_, err := usersessions_repo.New(f.ti.conn).UpdateOrganizationUserSessionIssuer(ctx, usersessions_repo.UpdateOrganizationUserSessionIssuerParams{
			ID: f.issuerID, OrganizationID: f.organizationID, AllowedRedirectHosts: []string{"other.example"},
		})
		select {
		case updateResult <- err:
		default:
		}
		return false
	}
	f.provider.mu.Unlock()
	query := url.Values{
		"response_type": {"code"}, "client_id": {f.downstreamClientID}, "redirect_uri": {"http://127.0.0.1/callback"},
		"state": {"downstream-state"}, "code_challenge": {"downstream-pkce"}, "code_challenge_method": {"S256"},
	}
	route := chi.NewRouteContext()
	route.URLParams.Add("mcpSlug", f.toolsetSlug)
	req := httptest.NewRequestWithContext(context.WithValue(ctx, chi.RouteCtxKey, route), http.MethodGet, "/mcp/"+f.toolsetSlug+"/authorize?"+query.Encode(), nil)
	result := httptest.NewRecorder()
	require.NoError(t, f.ti.service.HandleAuthorize(result, req))
	select {
	case err := <-updateResult:
		require.NoError(t, err)
	default:
		t.Fatal("provider did not run the redirect policy update")
	}
	require.Equal(t, http.StatusBadRequest, result.Code)
	require.Empty(t, result.Header().Get("Location"))
	require.Contains(t, result.Body.String(), "redirect_uri host is not allowed by this issuer")
}
