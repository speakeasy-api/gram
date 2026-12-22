package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/codemode"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/customdomains"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	authclientfixtures "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type catalogUpstream struct {
	url         string
	requests    atomic.Int32
	calls       atomic.Int32
	initializes atomic.Int32
	unavailable atomic.Bool
	future      atomic.Bool
	tools       int
	callHeader  atomic.Value
	// callAuthorization is the Authorization header of the last tools/call.
	callAuthorization atomic.Value
	// holdNextList parks the next tools/list until its release closes.
	holdNextList atomic.Pointer[catalogListHold]
}

type catalogListHold struct {
	reached chan struct{}
	release chan struct{}
}

func newCatalogUpstream(t *testing.T, tools int) *catalogUpstream {
	t.Helper()
	upstream := &catalogUpstream{tools: tools}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.requests.Add(1)
		if upstream.unavailable.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var result any
		switch request.Method {
		case "server/discover":
			w.WriteHeader(http.StatusNotFound)
			return
		case "initialize":
			upstream.initializes.Add(1)
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "catalog-fixture", "version": "1"}}
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
			return
		case "tools/list":
			if hold := upstream.holdNextList.Swap(nil); hold != nil {
				close(hold.reached)
				<-hold.release
			}
			tools := []map[string]any{}
			count := upstream.tools
			if upstream.future.Load() {
				count++
			}
			for i := range count {
				tools = append(tools, map[string]any{"name": fmt.Sprintf("tool_%03d", i), "inputSchema": map[string]any{"type": "object"}, "annotations": map[string]any{"readOnlyHint": true}})
			}
			result = map[string]any{"tools": tools}
		case "tools/call":
			upstream.callHeader.Store(r.Header.Get("X-Typed-Key"))
			upstream.callAuthorization.Store(r.Header.Get("Authorization"))
			upstream.calls.Add(1)
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "executed live"}}}
		case "ping":
			result = map[string]any{}
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	}))
	t.Cleanup(server.Close)
	upstream.url = server.URL
	return upstream
}

type catalogConnection struct {
	token   string
	refresh string
	policy  *toolfilter.SessionPolicy
}

func TestConnectionCatalogPersistsTypedAuthClientWithoutBackfill(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind   string
		mode   toolfilter.CatalogMode
		oauth  string
		source string
	}{
		{"remote_session", toolfilter.CatalogModeCached, "", "backfill"}, {"static_credential", toolfilter.CatalogModeCached, "", "backfill"},
		{"remote_session", toolfilter.CatalogModeLive, "", "backfill"}, {"static_credential", toolfilter.CatalogModeLive, "", "backfill"},
		{"remote_session", toolfilter.CatalogModeCached, "", "admin"}, {"static_credential", toolfilter.CatalogModeCached, "", "admin"},
		{"static_credential", toolfilter.CatalogModeCached, "association-without-offer", "backfill"},
	} {
		t.Run(tc.kind+"/"+string(tc.mode)+"/"+tc.oauth+"/"+tc.source, func(t *testing.T) {
			kind := tc.kind
			t.Parallel()
			ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
			auth, _ := contextvalues.GetAuthContext(ctx)
			_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
			slug := "catalog-typed-" + uuid.NewString()
			gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
			upstream := newCatalogUpstream(t, 1)
			serverID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
			registration := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
			if kind == "remote_session" {
				// An administrator's client is offered without the association
				// a backfilled one mirrors, and need not be linked to the
				// gateway's sign-in.
				registration = uuid.NullUUID{UUID: createConsentRemoteClient(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "typed-"+uuid.NewString()[:8], ""), Valid: true}
				if tc.source == "backfill" {
					_, err := upstreamclientsrepo.New(ti.conn).AssociateMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.AssociateMCPServerRemoteSessionClientParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: *auth.ProjectID, McpServerID: serverID, RemoteSessionClientID: registration.UUID})
					require.NoError(t, err)
				}
				insertQualifiedRemoteSessionToken(t, ctx, ti, issuer.ID, registration.UUID, urn.NewUserSubject(mockidp.MockUserID), "fixture-token", upstream.url)
			}
			if tc.oauth != "" {
				extra := createConsentRemoteClient(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "other-"+uuid.NewString()[:8], "")
				_, err := upstreamclientsrepo.New(ti.conn).AssociateMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.AssociateMCPServerRemoteSessionClientParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: *auth.ProjectID, McpServerID: serverID, RemoteSessionClientID: extra})
				require.NoError(t, err)
			}
			fixtures := authclientfixtures.New(ti.conn)
			source := tc.source
			authClientID, err := fixtures.SeedAuthClientFixture(ctx, authclientfixtures.SeedAuthClientFixtureParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: uuid.NullUUID{UUID: *auth.ProjectID, Valid: true}, ClientType: kind, Source: source, RemoteSessionClientID: registration})
			require.NoError(t, err)
			if kind == "static_credential" {
				server, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: serverID, ProjectID: *auth.ProjectID})
				require.NoError(t, err)
				sealed, err := ti.enc.Encrypt([]byte("fixture-key"))
				require.NoError(t, err)
				_, err = fixtures.SeedRemoteHeaderFixture(ctx, authclientfixtures.SeedRemoteHeaderFixtureParams{RemoteMcpServerID: server.RemoteMcpServerID.UUID, Name: "X-Fixture-Key", IsSecret: true, Value: conv.ToPGText(sealed)})
				require.NoError(t, err)
				require.NoError(t, fixtures.SeedAuthClientHeaderFixture(ctx, authclientfixtures.SeedAuthClientHeaderFixtureParams{AuthClientID: authClientID, OrganizationID: auth.ActiveOrganizationID, Name: "X-Fixture-Key", Value: pgtype.Text{String: "fixture-key", Valid: true}}))
			}
			require.NoError(t, fixtures.SeedServerAuthClientLinkFixture(ctx, authclientfixtures.SeedServerAuthClientLinkFixtureParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, McpServerID: serverID, AuthClientID: authClientID, Source: source}))
			callers := ti.service.RecordAuthClientPermitCallers()
			ti.service.manual = true
			connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, tc.mode, metamcp.DiscoveryModeDirect, nil)
			claims, err := usersessions.NewSigner("test-jwt-secret").Validate(connection.token, urn.NewUserSessionIssuer(issuer.ID).String())
			require.NoError(t, err)
			session, err := usersessionsrepo.New(ti.conn).GetUserSessionByJTI(ctx, usersessionsrepo.GetUserSessionByJTIParams{UserSessionIssuerID: issuer.ID, Jti: claims.ID})
			require.NoError(t, err)
			selected, err := upstreamclientsrepo.New(ti.conn).GetAuthClientSelection(ctx, upstreamclientsrepo.GetAuthClientSelectionParams{OrganizationID: auth.ActiveOrganizationID, CredentialKind: upstreamclients.CredentialKindUserSession, CredentialID: session.ID, McpServerIds: []uuid.UUID{serverID}})
			require.NoError(t, err)
			require.Len(t, selected, 1)
			require.Equal(t, uuid.NullUUID{UUID: authClientID, Valid: true}, selected[0].AuthClientID)
			require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "source--tool_000", map[string]any{}), "executed live")
			require.EqualValues(t, 1, upstream.calls.Load())
			require.NotEmpty(t, callers())
			for _, user := range callers() {
				require.Equal(t, mockidp.MockUserID, user, "credential permission is judged for the consenting person")
			}
		})
	}
}

// Each case uses the real consent, issuance and public tools/call paths. A
// client copied from the server's headers never sends its copies, so execution
// must send the server's current value whether or not the copy still matches.
func TestConnectionCatalogDirectProgressiveRechecksTypedExecution(t *testing.T) {
	t.Parallel()
	for _, discovery := range []metamcp.DiscoveryMode{metamcp.DiscoveryModeDirect, metamcp.DiscoveryModeProgressive} {
		for _, choice := range []struct{ specific, staleHeaders bool }{
			{specific: false, staleHeaders: false},
			{specific: false, staleHeaders: true},
			{specific: true, staleHeaders: false},
			{specific: true, staleHeaders: true},
		} {
			specific, staleHeaders := choice.specific, choice.staleHeaders
			t.Run(fmt.Sprintf("%s/specific=%t/stale_headers=%t", discovery, specific, staleHeaders), func(t *testing.T) {
				t.Parallel()
				ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
				auth, _ := contextvalues.GetAuthContext(ctx)
				_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
				slug := "catalog-recheck-" + uuid.NewString()
				gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
				upstream := newCatalogUpstream(t, 1)
				serverID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
				registration := createConsentRemoteClient(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "typed-"+uuid.NewString()[:8], "")
				_, err := upstreamclientsrepo.New(ti.conn).AssociateMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.AssociateMCPServerRemoteSessionClientParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: *auth.ProjectID, McpServerID: serverID, RemoteSessionClientID: registration})
				require.NoError(t, err)
				insertQualifiedRemoteSessionToken(t, ctx, ti, issuer.ID, registration, urn.NewUserSubject(mockidp.MockUserID), "fixture-token", upstream.url)
				fixtures := authclientfixtures.New(ti.conn)
				// A backfilled client carries copies of the server's headers,
				// which nothing updates when the server's headers change.
				seedClient := func(value, origin string) uuid.UUID {
					id, err := fixtures.SeedAuthClientFixture(ctx, authclientfixtures.SeedAuthClientFixtureParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: uuid.NullUUID{UUID: *auth.ProjectID, Valid: true}, ClientType: "remote_session", Source: origin, RemoteSessionClientID: uuid.NullUUID{UUID: registration, Valid: true}})
					require.NoError(t, err)
					require.NoError(t, fixtures.SeedAuthClientHeaderFixture(ctx, authclientfixtures.SeedAuthClientHeaderFixtureParams{AuthClientID: id, OrganizationID: auth.ActiveOrganizationID, Name: "X-Typed-Key", Value: pgtype.Text{String: value, Valid: true}}))
					require.NoError(t, fixtures.SeedServerAuthClientLinkFixture(ctx, authclientfixtures.SeedServerAuthClientLinkFixtureParams{ProjectID: *auth.ProjectID, OrganizationID: auth.ActiveOrganizationID, McpServerID: serverID, AuthClientID: id, Source: origin}))
					return id
				}
				source, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: serverID, ProjectID: *auth.ProjectID})
				require.NoError(t, err)
				_, err = fixtures.SeedRemoteHeaderFixture(ctx, authclientfixtures.SeedRemoteHeaderFixtureParams{RemoteMcpServerID: source.RemoteMcpServerID.UUID, Name: "X-Typed-Key", Value: pgtype.Text{String: "approved-key", Valid: true}})
				require.NoError(t, err)
				copiedValue := "approved-key"
				if staleHeaders {
					copiedValue = "stale-key"
				}
				original := seedClient(copiedValue, "backfill")
				var permitted atomic.Bool
				permitted.Store(true)
				ti.service.SetAuthClientPermission(permitted.Load)
				var selected []string
				if specific {
					selected = []string{"source--tool_000"}
				}
				ti.service.manual = true
				connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, discovery, selected)
				call := func() string {
					name, args := "source--tool_000", map[string]any{}
					if discovery == metamcp.DiscoveryModeProgressive {
						name, args = metamcp.ToolExecuteTool, map[string]any{"name": "source--tool_000", "arguments": map[string]any{}}
					}
					return callGatewayTool(t, ti, slug, connection.token, name, args)
				}
				require.Contains(t, call(), "executed live")
				require.Equal(t, "approved-key", upstream.callHeader.Load(), "execution must send current credential headers")
				before := upstream.requests.Load()
				permitted.Store(false)
				require.Contains(t, call(), "don't have access")
				require.Equal(t, before, upstream.requests.Load(), "revocation must refuse before any upstream request")
				permitted.Store(true)
				replacement := seedClient("replacement-key", "admin")
				require.NotEqual(t, original, replacement)
				claims, err := usersessions.NewSigner("test-jwt-secret").Validate(connection.token, urn.NewUserSessionIssuer(issuer.ID).String())
				require.NoError(t, err)
				session, err := usersessionsrepo.New(ti.conn).GetUserSessionByJTI(ctx, usersessionsrepo.GetUserSessionByJTIParams{UserSessionIssuerID: issuer.ID, Jti: claims.ID})
				require.NoError(t, err)
				require.NoError(t, fixtures.SwapUpstreamAuthClientFixture(ctx, authclientfixtures.SwapUpstreamAuthClientFixtureParams{AuthClientID: uuid.NullUUID{UUID: replacement, Valid: true}, CredentialID: session.ID, McpServerID: serverID}))
				require.Contains(t, call(), `The sign-in for the \"source\" server changed since you approved it. Reconnect this gateway in your AI app and approve it again.`)
				require.Equal(t, before, upstream.requests.Load(), "a different typed client cannot inherit approval")
			})
		}
	}
}

func TestGatewayConsentRequiresAPickForTypedOffersOnOneRegistration(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-ambiguous-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	serverID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	registration := createConsentRemoteClient(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "ambiguous-"+uuid.NewString()[:8], "")
	_, err := upstreamclientsrepo.New(ti.conn).AssociateMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.AssociateMCPServerRemoteSessionClientParams{OrganizationID: auth.ActiveOrganizationID, ProjectID: *auth.ProjectID, McpServerID: serverID, RemoteSessionClientID: registration})
	require.NoError(t, err)
	insertQualifiedRemoteSessionToken(t, ctx, ti, issuer.ID, registration, urn.NewUserSubject(mockidp.MockUserID), "fixture-token", upstream.url)
	var offers []uuid.UUID
	for range 2 {
		offers = append(offers, seedConsentAuthOffer(t, ctx, ti, auth.ActiveOrganizationID, *auth.ProjectID, serverID, registration, "remote_session"))
	}
	ti.service.manual = true
	stateID, _ := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	page := consentGetPageWithContext(t, ctx, ti, slug, stateID)
	for _, id := range offers {
		require.Contains(t, page, `value="`+id.String()+`"`)
	}
	outcomes := gatewayOutcomesFromPage(page)
	require.Len(t, outcomes, 1)
	require.Equal(t, "source", outcomes[0].Slug)
	require.NotEqual(t, "connected", outcomes[0].Status)
	// The row asks for the choice its picker makes, and offers no other action.
	require.Contains(t, page, ">Choose how to sign in</span")
	require.Contains(t, page, `name="auth_client.source"`)
	require.NotContains(t, page, `data-gateway-server-page`)
	require.Zero(t, upstream.requests.Load(), "the preview cannot infer a typed choice from the shared registration")
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	query := url.Values{"state": {stateID}, "auth_client.source": {offers[0].String()}}
	req := httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/connect?"+query.Encode(), nil).WithContext(ctx)
	w := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeConsent(w, req, endpoint))
	require.Equal(t, http.StatusOK, w.Code)
	require.NotEmpty(t, gatewayInventoryFromPage(t, w.Body.String()).Tools)
	require.Positive(t, upstream.requests.Load(), "an exact typed selection can preview")
}

func approveGatewayCatalog(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, client usersessionsrepo.UserSessionClient, gatewayID uuid.UUID, slug string, mode toolfilter.CatalogMode, discovery metamcp.DiscoveryMode, tools []string, annotations ...string) catalogConnection {
	t.Helper()
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuerID, client, gatewayID, slug)
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	inventory := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	attempt := inventory.Attempt
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {attempt}, "tool_filtering": {"off"}, "tool_catalog_mode": {string(mode)}, "discovery_mode": {string(discovery)}}
	if tools != nil {
		form.Set("tool_filtering", "on")
		form["tools"] = tools
	}
	if len(annotations) > 0 {
		form.Set("tool_filtering", "on")
		form["tool_annotations"] = annotations
	}
	// The approval arrives from the person's browser, which carries no
	// Speakeasy request authentication; the challenge names the person.
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(t.Context())
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeConsent(response, request, endpoint))
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	redirect, err := url.Parse(response.Header().Get("Location"))
	require.NoError(t, err)
	code := redirect.Query().Get("code")
	grants := cache.NewTypedObjectCache[mcp.UserSessionGrant](ti.logger, ti.cacheAdapter, cache.SuffixNone)
	grant, err := grants.Get(ctx, "gatewayCatalogGrant:"+issuerID.String()+":"+code)
	require.NoError(t, err)
	require.NotNil(t, grant.GatewayPolicy.Catalog)
	tokenForm := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "client_id": {client.ClientID}, "redirect_uri": {client.RedirectUris[0]}, "code_verifier": {gatewayConsentVerifier}}
	issued := postForm(t, ti, slug, "token", tokenForm)
	require.Equal(t, http.StatusOK, issued.Code, issued.Body.String())
	var tokens struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	require.NoError(t, json.Unmarshal(issued.Body.Bytes(), &tokens))
	return catalogConnection{token: tokens.AccessToken, refresh: tokens.RefreshToken, policy: grant.GatewayPolicy}
}

func TestConnectionCatalogCachedDiscoveryNeverContactsUpstream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		specific  bool
		discovery metamcp.DiscoveryMode
	}{
		{false, metamcp.DiscoveryModeDirect}, {true, metamcp.DiscoveryModeDirect},
		{false, metamcp.DiscoveryModeProgressive}, {true, metamcp.DiscoveryModeProgressive},
		{false, metamcp.DiscoveryModeCode}, {true, metamcp.DiscoveryModeCode},
	} {
		t.Run(fmt.Sprintf("specific=%t/%s", tc.specific, tc.discovery), func(t *testing.T) {
			specific := tc.specific
			t.Parallel()
			ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
			auth, _ := contextvalues.GetAuthContext(ctx)
			_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
			slug := "catalog-" + uuid.NewString()
			gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
			upstream := newCatalogUpstream(t, 150)
			memberSlug := "source"
			seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", memberSlug, 1, upstream.url)
			var selected []string
			if specific {
				selected = []string{memberSlug + "--tool_000"}
			}
			if tc.discovery == metamcp.DiscoveryModeCode {
				// Consent approval checks the entitlement, so grant it first.
				enableCodeMode(t, ctx, ti)
				mcp.SetTestCodeExecutor(ti.service.Service, &recordingCodeExecutor{run: func(ctx context.Context, code string, host codemode.Host) (*codemode.ExecutionResult, error) {
					if code == "discover" {
						servers, err := host.Servers(ctx, codemode.PageArgs{})
						require.NoError(t, err)
						require.Equal(t, []codemode.Server{{Slug: memberSlug, Name: "Source", Connection: &codemode.ConnectionState{Consent: "approved", Authentication: "verified_at_consent"}}}, servers.Items)
						page, err := host.Search(ctx, codemode.SearchArgs{Query: "tool_000"})
						require.NoError(t, err)
						require.NotEmpty(t, page.Items)
						require.False(t, page.Incomplete)
						described, err := host.Describe(ctx, memberSlug+"--tool_000")
						require.NoError(t, err)
						require.Contains(t, string(described.Definition), `"inputSchema"`)
						return &codemode.ExecutionResult{Value: json.RawMessage(`true`)}, nil
					}
					result, err := host.Call(ctx, code, json.RawMessage(`{}`))
					if err != nil {
						return &codemode.ExecutionResult{Error: &codemode.ExecutionError{Code: "tool_unavailable", Message: err.Error()}}, nil
					}
					value, err := json.Marshal(result)
					require.NoError(t, err)
					return &codemode.ExecutionResult{Value: value}, nil
				}})
			}
			connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, tc.discovery, selected)
			tokenRequests := seedExpiredCatalogCredential(t, ctx, ti, issuer.ID, urn.NewUserSubject(mockidp.MockUserID))
			before := upstream.requests.Load()
			for _, method := range []string{"initialize", "ping", "tools/list", "tools/list"} {
				params := map[string]any{}
				if method == "initialize" {
					params = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "fixture", "version": "1"}}
				}
				response, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, method, params), connection.token, nil)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				if method == "tools/list" && tc.discovery == metamcp.DiscoveryModeDirect {
					var listed struct {
						Result struct {
							Tools      []json.RawMessage `json:"tools"`
							NextCursor string            `json:"nextCursor"`
						} `json:"result"`
					}
					require.NoError(t, json.Unmarshal(response.Body.Bytes(), &listed))
					if specific {
						require.Len(t, listed.Result.Tools, 1)
						require.Empty(t, listed.Result.NextCursor)
					} else {
						require.Len(t, listed.Result.Tools, 150)
						require.Empty(t, listed.Result.NextCursor)
					}
				}
			}
			if tc.discovery == metamcp.DiscoveryModeProgressive {
				for _, call := range []struct {
					name string
					args map[string]any
				}{
					{"list_servers", map[string]any{}},
					{"describe_server", map[string]any{"server": memberSlug}},
					{"describe_tools", map[string]any{"tools": []string{memberSlug + "--tool_000"}}},
					{"connection_status", map[string]any{}},
				} {
					result := callGatewayTool(t, ti, slug, connection.token, call.name, call.args)
					require.NotContains(t, result, `"isError":true`)
					if call.name == "connection_status" {
						require.Contains(t, result, `"status":"verified_at_consent"`)
						require.NotContains(t, result, "servers ready")
						require.Contains(t, result, "current sign-in status has not been checked")
					}
				}
			}
			if tc.discovery == metamcp.DiscoveryModeCode {
				result := callGatewayTool(t, ti, slug, connection.token, "execute", map[string]any{"code": "discover"})
				require.NotContains(t, result, `"isError":true`)
			}
			require.Equal(t, before, upstream.requests.Load(), "discovery must issue zero upstream requests")
			require.Zero(t, tokenRequests.Load(), "discovery must never refresh outbound credentials")
			upstream.future.Store(true)
			switch tc.discovery {
			case metamcp.DiscoveryModeDirect:
				require.Contains(t, callGatewayTool(t, ti, slug, connection.token, memberSlug+"--tool_150", map[string]any{}), `"isError":true`)
			case metamcp.DiscoveryModeCode:
				require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "execute", map[string]any{"code": memberSlug + "--tool_150"}), `"isError":true`)
			default:
				require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "execute_tool", map[string]any{"name": memberSlug + "--tool_150", "arguments": map[string]any{}}), `"isError":true`)
			}
			require.Equal(t, before, upstream.requests.Load(), "an unseen read-only tool is rejected without discovery or execution")

			execute := func(name string) string {
				if tc.discovery == metamcp.DiscoveryModeCode {
					return callGatewayTool(t, ti, slug, connection.token, "execute", map[string]any{"code": name})
				}
				if tc.discovery == metamcp.DiscoveryModeProgressive {
					return callGatewayTool(t, ti, slug, connection.token, "execute_tool", map[string]any{"name": name, "arguments": map[string]any{}})
				}
				return callGatewayTool(t, ti, slug, connection.token, name, map[string]any{})
			}
			initializations := upstream.initializes.Load()
			require.Contains(t, execute(memberSlug+"--tool_000"), "executed live")
			require.EqualValues(t, 1, upstream.calls.Load())
			if specific {
				require.NotContains(t, execute(memberSlug+"--tool_001"), "executed live")
				require.EqualValues(t, 1, upstream.calls.Load())
			}
			if tc.discovery == metamcp.DiscoveryModeCode {
				require.Contains(t, execute(memberSlug+"--tool_000"), "executed live")
				require.EqualValues(t, 2, upstream.calls.Load())
				require.Equal(t, initializations+1, upstream.initializes.Load(), "real Code Mode callbacks reuse the caller's upstream session across executions")
			}
		})
	}
}

func TestConnectionCatalogLiveExcludesNewAndPreviouslyUnavailableMembers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-live-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	approved := newCatalogUpstream(t, 1)
	unavailable := newCatalogUpstream(t, 1)
	unavailable.unavailable.Store(true)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Approved", "approved", 1, approved.url)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Unavailable", "unavailable", 2, unavailable.url)
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeLive, metamcp.DiscoveryModeDirect, nil)
	require.NotNil(t, connection.policy.Catalog)
	var raw []byte
	require.NoError(t, ti.cacheAdapter.Get(ctx, "mcpConnectionCatalog:v1:"+auth.ActiveOrganizationID+":"+connection.policy.Catalog.ID.String(), &raw))
	require.Contains(t, string(raw), `"members"`)
	require.NotContains(t, string(raw), `"tools"`, "live records retain only the approved member boundary")
	require.NotContains(t, string(raw), `"member_outcomes"`)
	require.Contains(t, string(raw), `"shown_server_ids"`, "live records keep which members consent showed")
	approved.future.Store(true)
	unavailable.unavailable.Store(false)
	added := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Added", "added", 3, added.url)
	beforeUnavailable := unavailable.requests.Load()
	response, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, "tools/list", map[string]any{}), connection.token, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "approved--tool_001", "live includes later tools of approved members")
	require.NotContains(t, response.Body.String(), "unavailable--")
	require.NotContains(t, response.Body.String(), "added--")
	for _, name := range []string{"unavailable--tool_000", "added--tool_000"} {
		require.NotContains(t, callGatewayTool(t, ti, slug, connection.token, name, map[string]any{}), "executed live")
	}
	require.Equal(t, beforeUnavailable, unavailable.requests.Load())
	require.Zero(t, added.requests.Load())
	require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "approved--tool_001", map[string]any{}), "executed live")
}

func TestConnectionCatalogEvictionRequiresConsent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-eviction-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	require.NoError(t, ti.cacheAdapter.Delete(ctx, "mcpConnectionCatalog:v1:"+auth.ActiveOrganizationID+":"+connection.policy.Catalog.ID.String()))
	before := upstream.requests.Load()
	response, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, "tools/list", map[string]any{}), connection.token, nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "give consent again to approve tools")
	require.Contains(t, response.Header().Get("WWW-Authenticate"), "resource_metadata")
	require.Equal(t, before, upstream.requests.Load())
}

func TestConnectionCatalogBlocksZeroApprovedMembers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-empty-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	upstream.unavailable.Store(true)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	page := consentGetPageWithContext(t, ctx, ti, slug, stateID)
	require.Contains(t, page, "No servers could be verified")
	require.NotContains(t, page, `id="consent-tools-root"`)
	var captured struct{ Attempt string }
	require.NoError(t, ti.cacheAdapter.Get(ctx, "consentToolInventory:"+stateID+":gateway:", &captured))
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {captured.Attempt}, "tool_catalog_mode": {"cached"}, "tool_filtering": {"off"}}
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	err = ti.service.ServeConsent(httptest.NewRecorder(), request, endpoint)
	require.ErrorContains(t, err, "No servers could be verified")
}

func TestGatewayConsentReloadOverwritesCaptureAndInvalidatesOldPage(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-reload-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	first := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	transport := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)).WithContext(ctx)
	transport.Header.Set("Gram-Consent-State", stateID)
	transport.Header.Set("Gram-Consent-Csrf", csrf)
	transport.Header.Set("Gram-Consent-Inventory-Attempt", first.Attempt)
	transportErr := ti.service.ServeConsentMCP(httptest.NewRecorder(), transport, endpoint)
	var rejected *oops.ShareableError
	require.ErrorAs(t, transportErr, &rejected)
	require.Equal(t, oops.CodeBadRequest, rejected.Code, "gateway rejection precedes loading a single-server draft")
	second := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	require.NotEqual(t, first.Attempt, second.Attempt)
	var captured struct{ Attempt string }
	require.NoError(t, ti.cacheAdapter.Get(ctx, "consentToolInventory:"+stateID+":gateway:", &captured))
	require.Equal(t, second.Attempt, captured.Attempt)
	require.Error(t, ti.cacheAdapter.Get(ctx, "consentToolInventory:"+stateID+":"+first.Attempt+":", &captured))
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {first.Attempt}, "tool_catalog_mode": {"cached"}, "tool_filtering": {"off"}}
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	err = ti.service.ServeConsent(httptest.NewRecorder(), request, endpoint)
	require.Error(t, err, "an older tab cannot approve a replaced capture")
}

func TestGatewayConsentStaleCaptureCannotReplaceNewerReload(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-stale-capture-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)

	// The older tab is still discovering when the newer one loads.
	hold := &catalogListHold{reached: make(chan struct{}), release: make(chan struct{})}
	upstream.holdNextList.Store(hold)
	type rendered struct {
		body string
		err  error
	}
	stale := make(chan rendered, 1)
	go func() {
		req := httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/connect?state="+stateID, nil)
		routeCtx := chi.NewRouteContext()
		routeCtx.URLParams.Add("mcpSlug", slug)
		w := httptest.NewRecorder()
		err := ti.service.HandleConsent(w, req.WithContext(context.WithValue(ctx, chi.RouteCtxKey, routeCtx)))
		stale <- rendered{body: w.Body.String(), err: err}
	}()
	select {
	case <-hold.reached:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the older capture never reached discovery")
	}
	newer := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	close(hold.release)
	var older rendered
	select {
	case older = <-stale:
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the older capture never finished")
	}
	require.NoError(t, older.err)
	require.Contains(t, older.body, "This page was replaced by a newer one")

	var captured struct{ Attempt string }
	require.NoError(t, ti.cacheAdapter.Get(ctx, "consentToolInventory:"+stateID+":gateway:", &captured))
	require.Equal(t, newer.Attempt, captured.Attempt, "the stale capture finishing last does not replace the newer one")
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {newer.Attempt}, "tool_catalog_mode": {"cached"}, "tool_filtering": {"off"}}
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	approve := httptest.NewRecorder()
	require.NoError(t, ti.service.ServeConsent(approve, request, endpoint))
	require.Equal(t, http.StatusSeeOther, approve.Code, approve.Body.String())
}

func TestGatewayConsentFailedReloadInvalidatesOldPage(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-failed-reload-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	source := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	require.NoError(t, testrepo.New(ti.conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: mcpservers.VisibilityPrivate, ID: source, ProjectID: *auth.ProjectID}))
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	first := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	denied := authztest.WithExactGrants(t, ctx)
	reload := httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/connect?state="+stateID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", slug)
	require.Error(t, ti.service.HandleConsent(httptest.NewRecorder(), reload.WithContext(context.WithValue(denied, chi.RouteCtxKey, rctx))), "the reload is refused")
	var capture any
	require.Error(t, ti.cacheAdapter.Get(ctx, "consentToolInventory:"+stateID+":gateway:", &capture))
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {first.Attempt}, "tool_catalog_mode": {"cached"}, "tool_filtering": {"off"}}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	require.Error(t, ti.service.ServeConsent(httptest.NewRecorder(), req, endpoint), "a failed reload invalidates approval from earlier tabs")
}

func TestConnectionCatalogPublicationFailurePreservesChallenge(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithCacheWrapper(t, func(delegate cache.Cache) cache.Cache {
		cas, ok := delegate.(cache.CompareAndSwapCache)
		require.True(t, ok)
		return catalogPublicationFailureCache{failingConditionalCache: failingConditionalCache{Cache: delegate}, CompareAndSwapCache: cas}
	})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-store-outage-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	inventory := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	attempt := inventory.Attempt
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {attempt}, "tool_filtering": {"off"}, "tool_catalog_mode": {"cached"}}
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	err = ti.service.ServeConsent(httptest.NewRecorder(), request, endpoint)
	var unavailable *oops.ShareableError
	require.ErrorAs(t, err, &unavailable)
	require.Equal(t, oops.CodeUnavailable, unavailable.Code)
	_, err = ti.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	require.NoError(t, err, "publication failure must leave approval retryable")
}

// catalogPublicationFailureCache fails catalog publication while keeping the
// ordered gateway capture the consent page publishes.
type catalogPublicationFailureCache struct {
	failingConditionalCache
	cache.CompareAndSwapCache
}

type catalogCountingCache struct {
	cache.Cache
	cache.ConditionalCache
	cache.CompareAndSwapCache
	loads atomic.Int32
}

func (c *catalogCountingCache) Get(ctx context.Context, key string, value any) error {
	if strings.HasPrefix(key, "mcpConnectionCatalog:") {
		c.loads.Add(1)
	}
	if err := c.Cache.Get(ctx, key, value); err != nil {
		return fmt.Errorf("load counted cache: %w", err)
	}
	return nil
}

func TestConnectionCatalogProtocolLoadCost(t *testing.T) {
	t.Parallel()
	for _, mode := range []metamcp.DiscoveryMode{metamcp.DiscoveryModeDirect, metamcp.DiscoveryModeCode} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			var counted *catalogCountingCache
			ctx, ti := newTestMCPServiceWithCacheWrapper(t, func(delegate cache.Cache) cache.Cache {
				conditional, ok := delegate.(cache.ConditionalCache)
				require.True(t, ok)
				cas, ok := delegate.(cache.CompareAndSwapCache)
				require.True(t, ok)
				counted = &catalogCountingCache{Cache: delegate, ConditionalCache: conditional, CompareAndSwapCache: cas}
				return counted
			})
			auth, _ := contextvalues.GetAuthContext(ctx)
			_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
			slug := "catalog-cost-" + uuid.NewString()
			gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
			upstream := newCatalogUpstream(t, 150)
			seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
			if mode == metamcp.DiscoveryModeCode {
				mcp.SetTestCodeExecutor(ti.service.Service, &recordingCodeExecutor{run: func(ctx context.Context, _ string, host codemode.Host) (*codemode.ExecutionResult, error) {
					enableCodeMode(t, ctx, ti)
					_, err := host.Servers(ctx, codemode.PageArgs{})
					require.NoError(t, err)
					page, err := host.Search(ctx, codemode.SearchArgs{Query: "tool_000"})
					require.NoError(t, err)
					require.NotEmpty(t, page.Items)
					_, err = host.Describe(ctx, "source--tool_000")
					require.NoError(t, err)
					return &codemode.ExecutionResult{Value: json.RawMessage(`true`)}, nil
				}})
			}
			connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, mode, nil)
			// The fixture's migration wrapper is outside the production request path.
			ti.service.manual = true
			counted.loads.Store(0)
			beforeUpstream := upstream.requests.Load()
			for _, method := range []string{"initialize", "ping"} {
				params := map[string]any{}
				if method == "initialize" {
					params = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "fixture", "version": "1"}}
				}
				before := ti.conn.Stat().AcquireCount()
				response, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, method, params), connection.token, nil)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, response.Code, response.Body.String())
				// Initialize reads the record once to name only approved servers.
				require.Equal(t, int32(1), counted.loads.Load(), "initialize reads the catalog once and ping not at all")
				// 21 includes the per-request disabled-organization read in
				// authz.PrepareContext: fixed, not catalog-sized.
				require.LessOrEqual(t, ti.conn.Stat().AcquireCount()-before, int64(21), "protocol setup DB work is independent of the catalog size")
			}
			counted.loads.Store(0)
			beforeDB := ti.conn.Stat().AcquireCount()
			response, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, "tools/list", map[string]any{}), connection.token, nil)
			require.NoError(t, err)
			require.Contains(t, response.Body.String(), "source--")
			require.Equal(t, int32(1), counted.loads.Load(), "one immutable record per discovery request")
			require.LessOrEqual(t, ti.conn.Stat().AcquireCount()-beforeDB, int64(20), "discovery uses a single batch configuration check")
			require.Equal(t, beforeUpstream, upstream.requests.Load())
			if mode == metamcp.DiscoveryModeCode {
				beforeDB = ti.conn.Stat().AcquireCount()
				result := callGatewayTool(t, ti, slug, connection.token, "execute", map[string]any{"code": "discover"})
				require.NotContains(t, result, `"isError":true`)
				require.EqualValues(t, 2, counted.loads.Load(), "one catalog load serves every callback in an execution")
				require.LessOrEqual(t, ti.conn.Stat().AcquireCount()-beforeDB, int64(80), "callback authorization cost does not scale with 150 tool definitions")
				require.Equal(t, beforeUpstream, upstream.requests.Load())
			}
		})
	}
}
func seedExpiredCatalogCredential(t *testing.T, ctx context.Context, ti *testInstance, issuerID uuid.UUID, subject urn.SessionSubject) *atomic.Int32 {
	t.Helper()
	auth, _ := contextvalues.GetAuthContext(ctx)
	var tokenRequests atomic.Int32
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tokenRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"refreshed","token_type":"Bearer","expires_in":3600}`))
	}))
	t.Cleanup(tokenServer.Close)
	remoteClient := createConsentRemoteClient(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "refresh-fixture", tokenServer.URL)
	access := sealSessionToken(t, ctx, ti.conn, remoteClient, upstreamtokens.RemoteSessionAccessToken, "expired")
	refresh := sealSessionToken(t, ctx, ti.conn, remoteClient, upstreamtokens.RemoteSessionRefreshToken, "refresh-fixture")
	_, err := remotesessionsrepo.New(ti.conn).UpsertRemoteSessionFixture(ctx, remotesessionsrepo.UpsertRemoteSessionFixtureParams{SubjectUrn: subject, UserSessionIssuerID: issuerID, RemoteSessionClientID: remoteClient, Scopes: []string{}, AccessTokenOrgEncrypted: access, AccessExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true}, RefreshTokenOrgEncrypted: pgtype.Text{String: refresh, Valid: true}, RefreshExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}, Resource: pgtype.Text{String: "https://other.example.test/mcp", Valid: true}})
	require.NoError(t, err)
	return &tokenRequests
}

func TestConnectionCatalogHostedDiscoveryRechecksPermissionsWithoutTokens(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-hosted-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	member := seedHostedMetaMember(t, ctx, ti, gateway.ID, "Hosted", 1, mcpservers.VisibilityPublic, "allowed", "denied")
	setToolsetMcpPrivate(t, ctx, ti, member.toolsetID, *auth.ProjectID)
	// Approving needs a server the person may connect to; the gateway admits nobody on its own.
	seedPrincipalMCPConnectGrant(t, ctx, ti, auth.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, mockidp.MockUserID), member.toolsetID)
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	tokens := seedExpiredCatalogCredential(t, ctx, ti, issuer.ID, urn.NewUserSubject(mockidp.MockUserID))
	selector := authz.NewSelector(authz.ScopeMCPConnect, member.toolsetID.String())
	selector[authz.SelectorKeyTool] = "allowed"
	grants := []authz.Grant{authz.NewGrant(authz.ScopeMCPConnect, gateway.ID.String()), authz.NewGrantWithSelector(authz.ScopeMCPConnect, selector)}
	caller := authztest.WithExactGrants(t, t.Context(), grants...)
	response, err := servePublicHTTP(t, caller, ti, slug, makeMetaRPCBody(t, "tools/list", map[string]any{}), connection.token, nil)
	require.NoError(t, err)
	require.Contains(t, response.Body.String(), member.slug+"--allowed")
	require.NotContains(t, response.Body.String(), member.slug+"--denied")
	selector[authz.SelectorKeyTool] = "other"
	caller = authztest.WithExactGrants(t, t.Context(), authz.NewGrant(authz.ScopeMCPConnect, gateway.ID.String()), authz.NewGrantWithSelector(authz.ScopeMCPConnect, selector))
	response, err = servePublicHTTP(t, caller, ti, slug, makeMetaRPCBody(t, "tools/list", map[string]any{}), connection.token, nil)
	require.NoError(t, err)
	require.NotContains(t, response.Body.String(), member.slug+"--allowed")
	require.Zero(t, tokens.Load())
}

func TestGatewayConsentUnavailableOutcomes(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"timeout", "server_error"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPServiceWithMetaRuntime(t, testenv.NewMeterProvider(t), mcp.MetaRuntimeConfig{MemberCallTimeout: 100 * time.Millisecond})
			auth, _ := contextvalues.GetAuthContext(ctx)
			_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
			slug := "catalog-unavailable-" + uuid.NewString()
			gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
			failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if kind == "timeout" {
					select {
					case <-r.Context().Done():
					case <-time.After(250 * time.Millisecond):
					}
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(failed.Close)
			seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Failed", "failed", 1, failed.URL)
			stateID, _ := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
			outcomes := gatewayOutcomesFromPage(consentGetPageWithContext(t, ctx, ti, slug, stateID))
			require.Len(t, outcomes, 1)
			require.Equal(t, "failed", outcomes[0].Slug)
			require.Equal(t, "unavailable", outcomes[0].Status)
		})
	}
}

// Progressive discovery lists only the servers with an approved tool, the same
// servers Direct listing exposes for a Specific tools consent.
func TestConnectionCatalogProgressiveListsOnlySelectedServers(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-progressive-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Chosen", "chosen", 1, newCatalogUpstream(t, 2).url)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Other", "other", 2, newCatalogUpstream(t, 2).url)
	specific := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeProgressive, []string{"chosen--tool_000"})
	all := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeProgressive, nil)

	listed := callGatewayTool(t, ti, slug, specific.token, "list_servers", map[string]any{})
	require.Contains(t, listed, `\"slug\":\"chosen\"`)
	require.NotContains(t, listed, `\"slug\":\"other\"`)
	require.Contains(t, callGatewayTool(t, ti, slug, specific.token, "describe_server", map[string]any{"server": "other"}), "unknown server")
	require.Contains(t, callGatewayTool(t, ti, slug, all.token, "list_servers", map[string]any{}), `\"slug\":\"other\"`)

	instructions := func(token string) string {
		response, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, mcpversions.MethodInitialize, map[string]any{"protocolVersion": mcpversions.Version20250326}), token, nil)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var result struct {
			Instructions string `json:"instructions"`
		}
		require.NoError(t, json.Unmarshal(decodeRPCResponse(t, response)["result"], &result))
		return result.Instructions
	}
	require.True(t, strings.HasPrefix(instructions(specific.token), `Tools from these servers: "Chosen".`+metamcp.ProgressiveMemberInstructionsHint+"\n\n"), "a connection names only the servers it approved")
	require.True(t, strings.HasPrefix(instructions(all.token), `Tools from these servers: "Chosen", "Other".`+metamcp.ProgressiveMemberInstructionsHint+"\n\n"))
}

func TestConnectionCatalogConfigurationChangeStopsAdvertisingTools(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	ctx, ti := newTestMCPServiceWithLogger(t, slog.New(slog.NewJSONHandler(logs, nil)))
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-config-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	memberID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	// Code Mode helpers name the changed member as needing a new consent
	// instead of silently dropping it.
	enableCodeMode(t, ctx, ti)
	var codeChecked atomic.Bool
	mcp.SetTestCodeExecutor(ti.service.Service, &recordingCodeExecutor{mu: sync.Mutex{}, scopes: nil, run: func(ctx context.Context, _ string, host codemode.Host) (*codemode.ExecutionResult, error) {
		servers, err := host.Servers(ctx, codemode.PageArgs{})
		require.NoError(t, err)
		require.Len(t, servers.Items, 1)
		require.Equal(t, "source", servers.Items[0].Slug)
		require.Equal(t, "Source", servers.Items[0].Name)
		require.Equal(t, "required", servers.Items[0].Connection.Consent)
		require.Equal(t, "unknown", servers.Items[0].Connection.Authentication)
		require.NotEmpty(t, servers.Items[0].Connection.Instructions)
		page, err := host.Search(ctx, codemode.SearchArgs{})
		require.NoError(t, err)
		require.True(t, page.Incomplete)
		require.Equal(t, []codemode.FailedMember{{Server: "source", Reason: "consent_required"}}, page.FailedMembers)
		_, err = host.Describe(ctx, "source--tool_000")
		require.ErrorIs(t, err, codemode.ErrConsentRequired)
		_, err = host.Call(ctx, "source--tool_000", json.RawMessage(`{}`))
		require.ErrorIs(t, err, codemode.ErrConsentRequired)
		codeChecked.Store(true)
		return &codemode.ExecutionResult{}, nil
	}})
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	progressive := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeProgressive, nil)
	code := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeCode, nil)
	server, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: memberID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	remote, err := remotemcprepo.New(ti.conn).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{ID: server.RemoteMcpServerID.UUID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	replacement := newCatalogUpstream(t, 1)
	_, err = remotemcprepo.New(ti.conn).UpdateServer(ctx, remotemcprepo.UpdateServerParams{ID: remote.ID, ProjectID: remote.ProjectID, Name: remote.Name, Slug: remote.Slug, TransportType: remote.TransportType, Url: replacement.url})
	require.NoError(t, err)
	before := upstream.requests.Load()
	listed, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, "tools/list", map[string]any{}), connection.token, nil)
	require.NoError(t, err)
	require.NotContains(t, listed.Body.String(), `"name":"source--tool_000"`)
	require.Equal(t, before, upstream.requests.Load())
	require.Zero(t, replacement.requests.Load())
	require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "source--tool_000", map[string]any{}), `The settings for the \"source\" server changed since you approved it. Reconnect this gateway in your AI app and approve it again.`)
	require.Zero(t, replacement.calls.Load())
	status, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, "tools/call", map[string]any{"name": "connection_status", "arguments": map[string]any{}}), progressive.token, nil)
	require.NoError(t, err)
	require.Contains(t, status.Body.String(), "The settings for this server changed since you approved it.")
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)
	beforeCode := strings.Count(logs.String(), "gateway consent validation failed")
	require.NotContains(t, callGatewayTool(t, ti, slug, code.token, "execute", map[string]any{"code": "discover"}), `"isError":true`)
	require.Equal(t, beforeCode+1, strings.Count(logs.String(), "gateway consent validation failed"), "all helpers share one diagnostic per stale member")
	require.NotContains(t, callGatewayTool(t, ti, slug, code.token, "execute", map[string]any{"code": "discover"}), `"isError":true`)
	require.Equal(t, beforeCode+2, strings.Count(logs.String(), "gateway consent validation failed"), "a new execution has its own diagnostic scope")
	require.True(t, codeChecked.Load())
	// Each execution's refused call writes one row; describe writes none.
	require.Len(t, rec.Rows(), 2)
	for _, row := range rec.Rows() {
		require.Equal(t, mcpconnectionattempts.CodeConsentNotApproved.String(), row.Reason)
		require.Equal(t, "configuration_changed", row.SubReason)
		require.Equal(t, memberID.String(), row.MemberID)
	}
	require.Zero(t, replacement.calls.Load())
}

// The transport is part of a member's approved route: switching it leaves the
// catalog unusable until consent is given again.
func TestConnectionCatalogTransportChangeRequiresConsent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-transport-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	memberID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	server, err := mcpserversrepo.New(ti.conn).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: memberID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	remote, err := remotemcprepo.New(ti.conn).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{ID: server.RemoteMcpServerID.UUID, ProjectID: *auth.ProjectID})
	require.NoError(t, err)
	require.NotEqual(t, "sse", remote.TransportType)
	_, err = remotemcprepo.New(ti.conn).UpdateServer(ctx, remotemcprepo.UpdateServerParams{ID: remote.ID, ProjectID: remote.ProjectID, Name: remote.Name, Slug: remote.Slug, TransportType: "sse", Url: remote.Url})
	require.NoError(t, err)
	rec := mcpconnectionattemptstest.New(t)
	ti.service.SetConnectionRecorder(rec.Recorder)
	require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "source--tool_000", map[string]any{}), `The settings for the \"source\" server changed since you approved it. Reconnect this gateway in your AI app and approve it again.`)
	require.Zero(t, upstream.calls.Load())
	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeConsentNotApproved)
	require.Equal(t, "configuration_changed", row.SubReason)
	require.Equal(t, memberID.String(), row.MemberID)
	require.Len(t, rec.Rows(), 1)
}

// A cached connection reports the members its consent did not approve,
// whether unavailable at consent or added since, as needing new consent,
// while discovery still offers only the approved member.
func TestConnectionCatalogStatusReportsUnapprovedMembers(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		mode      toolfilter.CatalogMode
		discovery metamcp.DiscoveryMode
		source    string
	}{
		{toolfilter.CatalogModeCached, metamcp.DiscoveryModeProgressive, "Source: verified at consent"},
		{toolfilter.CatalogModeLive, metamcp.DiscoveryModeProgressive, "Source: "},
	} {
		t.Run(string(test.mode), func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
			auth, _ := contextvalues.GetAuthContext(ctx)
			_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
			slug := "catalog-unapproved-" + uuid.NewString()
			gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
			seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, newCatalogUpstream(t, 1).url)
			broken := newCatalogUpstream(t, 1)
			broken.unavailable.Store(true)
			seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Broken", "broken", 2, broken.url)
			connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, test.mode, test.discovery, nil)
			broken.unavailable.Store(false)
			seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Added", "added", 3, newCatalogUpstream(t, 1).url)

			status := callGatewayTool(t, ti, slug, connection.token, "connection_status", map[string]any{})
			require.Contains(t, status, test.source)
			require.Contains(t, status, "Broken: new consent required (This server was left out when this gateway was approved")
			require.Contains(t, status, "Added: new consent required (This server was added to the gateway after it was approved")

			rpc := decodeRPCResponse(t, mustServeGatewayTool(t, ti, slug, connection.token, "list_servers"))
			var envelope struct {
				StructuredContent metamcp.ListServersResult `json:"structuredContent"`
			}
			require.NoError(t, json.Unmarshal(rpc["result"], &envelope))
			listed := envelope.StructuredContent
			require.Equal(t, []string{"source"}, listedServerSlugs(listed))
			require.ElementsMatch(t, []metamcp.UnapprovedServer{{Slug: "broken", Name: "Broken"}, {Slug: "added", Name: "Added"}}, listed.Unapproved)
			require.Contains(t, listed.Note, metamcp.UnapprovedNote)
			require.Contains(t, callGatewayTool(t, ti, slug, connection.token, "describe_server", map[string]any{"server": "added"}), "unknown server")
		})
	}
}

func mustServeGatewayTool(t *testing.T, ti *testInstance, slug, token, name string) *httptest.ResponseRecorder {
	t.Helper()
	w, err := servePublicHTTP(t, t.Context(), ti, slug, makeMetaRPCBody(t, "tools/call", map[string]any{"name": name, "arguments": map[string]any{}}), token, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code, "body=%s", w.Body.String())
	return w
}

func TestGatewayConsentNoAccessRetainsRequestAccessLink(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-no-access-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	source := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	require.NoError(t, testrepo.New(ti.conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: mcpservers.VisibilityPrivate, ID: source, ProjectID: *auth.ProjectID}))
	stateID, _ := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	denied := authztest.WithExactGrants(t, ctx)
	req := httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/connect?state="+stateID, nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", slug)
	req = req.WithContext(context.WithValue(denied, chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	oops.BrowserErrHandle(ti.logger, ti.service.HandleConsent).ServeHTTP(w, req)
	page := strings.ReplaceAll(w.Body.String(), "&#39;", "'")
	require.Equal(t, http.StatusForbidden, w.Code, page)
	require.Contains(t, page, "You don't have access to")
	require.Contains(t, page, "Request access</a")
	require.NotContains(t, page, `id="consent-tools-root"`)
	require.NotContains(t, page, "data-gateway-server=")
	require.Zero(t, upstream.requests.Load())
}

func TestGatewayConsentLockdownPreventsCaptureAndApproval(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-lockdown-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, upstream.url)
	domain, err := customdomainsrepo.New(ti.conn).CreateCustomDomain(ctx, customdomainsrepo.CreateCustomDomainParams{OrganizationID: auth.ActiveOrganizationID, Domain: "consent.example.test", ProvisionerKind: "ingress", IpAllowlist: []string{"203.0.113.0/24"}})
	require.NoError(t, err)
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	page := consentGetPageWithContext(t, ctx, ti, slug, stateID)
	require.Contains(t, page, "custom domain is not ready")
	require.NotContains(t, page, `href="https://consent.example.test`)
	_, err = customdomainsrepo.New(ti.conn).SetCustomDomainVerified(ctx, domain.ID)
	require.NoError(t, err)
	page = consentGetPageWithContext(t, ctx, ti, slug, stateID)
	require.Contains(t, page, "custom domain is not ready", "verification alone does not activate a domain")
	_, err = customdomainsrepo.New(ti.conn).ActivateVerifiedCustomDomain(ctx, customdomainsrepo.ActivateVerifiedCustomDomainParams{ID: domain.ID, IngressName: pgtype.Text{String: "fixture", Valid: true}, CertSecretName: pgtype.Text{String: "fixture-cert", Valid: true}, ProvisionerKind: "ingress"})
	require.NoError(t, err)
	page = consentGetPageWithContext(t, ctx, ti, slug, stateID)
	require.Contains(t, page, "Reconnect your AI client")
	require.Contains(t, page, `href="https://consent.example.test/mcp/`+slug+`"`)
	require.NotContains(t, page, `id="consent-tools-root"`)
	require.Zero(t, upstream.requests.Load(), "lockdown prohibits discovery on this origin")
	postAction := func(action string) *oops.ShareableError {
		form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {action}}
		req := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect/remote-session", strings.NewReader(form.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		err := ti.service.ServeConsentAction(httptest.NewRecorder(), req, endpoint)
		var refused *oops.ShareableError
		require.ErrorAs(t, err, &refused)
		return refused
	}
	for _, action := range []string{"identity_chaining_check", "validate", "switch_account"} {
		require.Equal(t, oops.CodeForbidden, postAction(action).Code, action)
	}
	require.Zero(t, upstream.requests.Load())

	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {uuid.NewString()}, "tool_catalog_mode": {"cached"}, "tool_filtering": {"off"}}
	request := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(ctx)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	err = ti.service.ServeConsent(response, request, endpoint)
	var denied *oops.ShareableError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, oops.CodeForbidden, denied.Code)
	status, deniedPage := browserErrorPage(t, err)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, deniedPage, "is set up with an address that doesn't match")
	require.Contains(t, deniedPage, "Check the MCP server URL in your MCP client's settings, or ask your IT administrators for the correct one.")
	require.NotContains(t, deniedPage, "isn't allowed")
	require.NotContains(t, deniedPage, "Try connecting again")
	require.Zero(t, upstream.requests.Load())
	_, err = mcpendpointsrepo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{ProjectID: *auth.ProjectID, CustomDomainID: uuid.NullUUID{UUID: domain.ID, Valid: true}, MetaMcpServerID: uuid.NullUUID{UUID: gateway.ID, Valid: true}, Slug: slug})
	require.NoError(t, err)
	admitted := customdomains.WithContext(ctx, &customdomains.Context{OrganizationID: auth.ActiveOrganizationID, Domain: domain.Domain, DomainID: domain.ID})
	admitted = requestorigin.WithContext(admitted, requestorigin.Origin{Surface: requestorigin.SurfaceCustomDomain, BaseURL: "https://" + domain.Domain, OrganizationID: auth.ActiveOrganizationID})
	domainEndpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(admitted, ti.logger, slug, "mcp")
	require.NoError(t, err)
	admittedState, _ := seedGatewayConsentChallenge(t, admitted, ti, issuer.ID, client, gateway.ID, slug)
	state, err := ti.authnChallengeCache.Get(admitted, "authnChallenge:"+admittedState)
	require.NoError(t, err)
	state.Endpoint, err = domainEndpoint.EndpointRef(admitted, ti.conn, "https://"+domain.Domain)
	require.NoError(t, err)
	require.NoError(t, ti.authnChallengeCache.Store(admitted, state))
	inventory := gatewayInventoryFromPage(t, consentGetPageWithContext(t, admitted, ti, slug, admittedState))
	require.Len(t, inventory.Tools, 1, "admission on the owning custom domain permits capture")
	require.Positive(t, upstream.requests.Load())
}

func TestGatewayConsentPreselectsProgressiveWhenSavedCodeModeUnavailable(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPService(t)
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "code-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Remote", "remote", 0, upstream.url)
	mcp.SetTestCodeExecutor(ti.service.Service, &recordingCodeExecutor{})
	enableCodeMode(t, ctx, ti)
	approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeCode, nil)
	mcp.SetTestCodeExecutor(ti.service.Service, codemode.Disabled{})
	state, _ := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	page := consentGetPageWithContext(t, ctx, ti, slug, state)
	require.Contains(t, page, `<option value="progressive" selected>Progressive</option>`)
	require.NotContains(t, page, `<option value="code_mode"`)
	require.Contains(t, page, "The code runtime is unavailable. Progressive discovery is available for this connection.")
}

// Initial issuance must not create choices for a second gateway merely because
// both gateways use the same inbound issuer.
func TestConnectionCatalogChoicesStayWithinApprovedGateway(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "catalog-scope-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	other := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, "other-"+uuid.NewString(), issuer.ID)
	upstream := newCatalogUpstream(t, 1)
	approvedID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Approved", "approved", 1, upstream.url)
	unrelatedID := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, other.ID, "Unrelated", "unrelated", 1, upstream.url)
	connection := approveGatewayCatalog(t, ctx, ti, issuer.ID, client, gateway.ID, slug, toolfilter.CatalogModeCached, metamcp.DiscoveryModeDirect, nil)
	claims, err := usersessions.NewSigner("test-jwt-secret").Validate(connection.token, urn.NewUserSessionIssuer(issuer.ID).String())
	require.NoError(t, err)
	session, err := usersessionsrepo.New(ti.conn).GetUserSessionPolicyByJTI(ctx, usersessionsrepo.GetUserSessionPolicyByJTIParams{UserSessionIssuerID: issuer.ID, Jti: claims.ID})
	require.NoError(t, err)
	choices, err := upstreamclientsrepo.New(ti.conn).GetAuthClientSelection(ctx, upstreamclientsrepo.GetAuthClientSelectionParams{
		OrganizationID: auth.ActiveOrganizationID, CredentialKind: upstreamclients.CredentialKindUserSession,
		CredentialID: session.CredentialID, McpServerIds: []uuid.UUID{approvedID, unrelatedID},
	})
	require.NoError(t, err)
	require.Len(t, choices, 1)
	require.Equal(t, approvedID, choices[0].McpServerID)
}
