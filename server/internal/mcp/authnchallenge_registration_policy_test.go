package mcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestOAuthIssuerRedirectHostsDCRChecksCurrentPolicy(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	toolset, issuer, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := toolset.McpSlug.String
	setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "localhost")
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, mcproute.MCP)
	require.NoError(t, err)
	queries := usersessions_repo.New(ti.conn)
	params := usersessions_repo.CountUserSessionIssuerClientsForMigrationParams{
		UserSessionIssuerID: issuer.ID,
		OrganizationID:      endpoint.OrganizationID,
	}
	before, err := queries.CountUserSessionIssuerClientsForMigration(ctx, params)
	require.NoError(t, err)

	setIssuerRedirectHosts(t, ctx, ti, issuer.ID, "other.example")
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeRegister(w, newRegisterRequest(t, slug, dcrPublicClientBody), endpoint))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	var response map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.Equal(t, "invalid_redirect_uri", response["error"])
	after, err := queries.CountUserSessionIssuerClientsForMigration(ctx, params)
	require.NoError(t, err)
	require.Equal(t, before, after)
}

func TestOAuthIssuerRedirectHostsCIMDWritesCheckCurrentPolicy(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"create", "refresh", "not_modified"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			ctx, ti, ds, toolset := newTestCIMDService(t)
			issuerID := toolset.UserSessionIssuerID.UUID
			slug := toolset.McpSlug.String
			const redirectURI = "http://127.0.0.1:33418/callback"
			ds.set(t, func(ds *cimdDocServer) { ds.etag = `"v1"` })
			setIssuerRedirectHosts(t, ctx, ti, issuerID, "127.0.0.1")

			var before usersessions_repo.UserSessionClient
			if outcome != "create" {
				w := doCIMDAuthorize(t, ti, slug, ds.clientID, redirectURI, pkceChallenge(pkceVerifier(t)))
				require.Equal(t, http.StatusFound, w.Code)
				before = lapseCIMDCache(t, ctx, ti, getCIMDClientRow(t, ctx, ti, toolset, ds.clientID))
			}
			if outcome == "refresh" {
				ds.set(t, func(ds *cimdDocServer) {
					ds.etag = `"v2"`
					ds.doc["client_name"] = "Updated Client"
				})
			}

			endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, mcproute.MCP)
			require.NoError(t, err)
			setIssuerRedirectHosts(t, ctx, ti, issuerID, "other.example")
			q := url.Values{
				"response_type":         {"code"},
				"client_id":             {ds.clientID},
				"redirect_uri":          {redirectURI},
				"code_challenge":        {pkceChallenge(pkceVerifier(t))},
				"code_challenge_method": {"S256"},
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/mcp/"+slug+"/authorize?"+q.Encode(), nil)
			require.NoError(t, ti.service.ServeAuthorize(w, req, endpoint))
			requireAuthorizeOAuthError(t, w, http.StatusBadRequest, "invalid_client")
			require.Empty(t, w.Header().Get("Location"))

			after, err := usersessions_repo.New(ti.conn).GetUserSessionClientByClientID(ctx, usersessions_repo.GetUserSessionClientByClientIDParams{
				UserSessionIssuerID: issuerID,
				ClientID:            ds.clientID,
			})
			if outcome == "create" {
				require.ErrorIs(t, err, pgx.ErrNoRows)
				return
			}
			require.NoError(t, err)
			require.Equal(t, before, after)
			require.EqualValues(t, 1, ds.conditionalRequests.Load())
		})
	}
}
