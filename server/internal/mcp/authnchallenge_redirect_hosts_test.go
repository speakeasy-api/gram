package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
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
	authorize := func() *httptest.ResponseRecorder {
		// A different port preserves CIMD's native loopback port matching.
		return doCIMDAuthorize(t, ti, toolset.McpSlug.String, ds.clientID, "http://127.0.0.1:51423/callback", pkceChallenge(pkceVerifier(t)))
	}
	w := authorize()
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")
	require.Empty(t, w.Header().Get("Location"))
	rec.RequireEnded(mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.CodeRedirectHostDenied)
	_, err := usersessions_repo.New(ti.conn).GetUserSessionClientByClientID(ctx, usersessions_repo.GetUserSessionClientByClientIDParams{
		UserSessionIssuerID: issuerID,
		ClientID:            ds.clientID,
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)

	ds.set(t, func(ds *cimdDocServer) { ds.doc["redirect_uris"] = []any{registeredURI} })
	require.Equal(t, http.StatusFound, authorize().Code)
	requests := ds.requests.Load()

	setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example")
	w = authorize()
	requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_request")
	require.Empty(t, w.Header().Get("Location"))
	require.Equal(t, requests, ds.requests.Load(), "a warm cache must not circumvent current policy or cause a refetch")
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
}
