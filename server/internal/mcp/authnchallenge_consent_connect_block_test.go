package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// postCardAction posts a card action and returns the redirect.
func postCardAction(t *testing.T, fx consentActionFixture, action string, clientID uuid.UUID) *url.URL {
	t.Helper()
	form := url.Values{"state": {fx.stateID}, "csrf_token": {"csrf-token"}, "action": {action}, "client_id": {clientID.String()}}
	if fx.server != "" {
		form.Set("server", fx.server)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	require.NoError(t, fx.ti.service.ServeConsentAction(w, req, fx.endpoint))
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	return loc
}

// requireBackToPage asserts a redirect to the consent page the click came from.
func requireBackToPage(t *testing.T, fx consentActionFixture, loc *url.URL) {
	t.Helper()
	require.Empty(t, loc.Host, "no sign-in starts")
	require.True(t, strings.HasSuffix(loc.Path, "/connect"), loc.String())
	require.Equal(t, fx.stateID, loc.Query().Get("state"))
}

// renderPage GETs the connect page and returns its status and normalized body.
func renderPage(t *testing.T, fx consentActionFixture) (int, string) {
	t.Helper()
	target := "/mcp/" + fx.endpoint.Slug + "/connect?state=" + url.QueryEscape(fx.stateID)
	if fx.server != "" {
		target += "&server=" + url.QueryEscape(fx.server)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	oops.BrowserErrHandle(testenv.NewLogger(t), func(w http.ResponseWriter, r *http.Request) error {
		return fx.ti.service.ServeConsent(w, r, fx.endpoint)
	}).ServeHTTP(w, req)
	return w.Code, strings.ReplaceAll(strings.Join(strings.Fields(w.Body.String()), " "), "&#39;", "'")
}

// disconnectedNoConnectConsent is a private server's page whose one service
// the person can connect, after they disconnected it.
func disconnectedNoConnectConsent(t *testing.T) noConnectConsent {
	t.Helper()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	postCardAction(t, fx.consentActionFixture, "disconnect", fx.registration)
	return fx
}

// The connect action checks mcp:connect itself, so a click from a page
// rendered before access was removed returns to the page, which says so.
func TestConsentConnect_StaleClickWithoutAccessReturnsToThePage(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)

	requireBackToPage(t, fx.consentActionFixture, postCardAction(t, fx.consentActionFixture, "connect", fx.registration))

	status, page := fx.renderBrowser(t)
	require.Equal(t, http.StatusForbidden, status)
	require.Contains(t, page, "You don't have access to")
	require.Empty(t, fx.member.drain(), "nothing dials the server")
}

func TestConsentConnect_PersonWithAccessStartsSignIn(t *testing.T) {
	t.Parallel()
	fx := disconnectedNoConnectConsent(t)

	status, page := renderPage(t, fx.consentActionFixture)
	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, `value="connect"`)
	require.NotContains(t, page, "data-connect-block")

	loc := postCardAction(t, fx.consentActionFixture, "connect", fx.registration)
	require.NotEmpty(t, loc.Host, "the sign-in starts at the provider")
}

// A person refused every credential the server signs in with sees Connect
// disabled with why and where to ask, and a stale click returns to the page.
func TestConsentConnect_NoAccessToTheConnectionDisablesConnect(t *testing.T) {
	t.Parallel()
	fx := disconnectedNoConnectConsent(t)
	fx.ti.service.SetAuthClientPermitted(false)

	status, page := renderPage(t, fx.consentActionFixture)
	require.Equal(t, http.StatusOK, status, page)
	block := `id="connect-block-` + fx.registration.String() + `"`
	require.Contains(t, page, block)
	require.Contains(t, page, `disabled aria-describedby="connect-block-`+fx.registration.String()+`"`)
	require.Contains(t, page, "data-connect-block >You don't have access to this server.</span")

	requireBackToPage(t, fx.consentActionFixture, postCardAction(t, fx.consentActionFixture, "connect", fx.registration))

	fx.ti.service.SetAuthClientPermitted(true)
	_, page = renderPage(t, fx.consentActionFixture)
	require.NotContains(t, page, "data-connect-block", "access granted since enables it again")
}

// A blocked card is never connected automatically.
func TestConsentConnect_BlockedCardIsNotAutoConnected(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	_, err := fx.ti.conn.Exec(t.Context(), "UPDATE remote_sessions SET deleted_at = now() WHERE remote_session_client_id = $1", fx.registration) //nolint:glint // notestingrawsql: removes the grant without the disconnect action, which would stop auto-connect itself
	require.NoError(t, err)
	fx.ti.service.SetAuthClientPermitted(false)

	status, page := renderPage(t, fx.consentActionFixture)

	require.Equal(t, http.StatusOK, status, "the page renders instead of redirecting to the provider")
	require.Contains(t, page, "You don't have access to this server.")
}

// A provider's refusal of a registration may be a passing fault that a later
// renewal clears, so Reconnect stays enabled even where connecting again can't
// register anew.
func TestConsentConnect_RejectedRegistrationKeepsReconnect(t *testing.T) {
	t.Parallel()
	fx := disconnectedNoConnectConsent(t)
	fixtures := testrepo.New(fx.ti.conn)
	rows, err := fixtures.ForceRemoteSessionClientRegistrationFixture(t.Context(), testrepo.ForceRemoteSessionClientRegistrationFixtureParams{
		UpstreamRejectedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ID: fx.registration, ProjectID: conv.ToNullUUID(fx.projectID), OrganizationID: conv.ToPGText(fx.orgID),
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)
	rows, err = fixtures.ForceRemoteSessionIssuerRegistrationEndpointFixture(t.Context(), testrepo.ForceRemoteSessionIssuerRegistrationEndpointFixtureParams{
		RegistrationEndpoint: pgtype.Text{}, ClientID: fx.registration, ProjectID: conv.ToNullUUID(fx.projectID), OrganizationID: conv.ToPGText(fx.orgID),
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, rows)

	status, page := renderPage(t, fx.consentActionFixture)

	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, `value="connect"`)
	require.NotContains(t, page, "data-connect-block")
	require.NotContains(t, page, "disabled aria-describedby")
}

// A first-party page judges blocks from the same credential choices as the
// approval page, with typed enforcement off too. A registration offered by no
// auth client has no card there and its Connect is refused, as on main.
func TestConsentConnect_FirstPartyDirectPage(t *testing.T) {
	t.Parallel()
	fx := disconnectedNoConnectConsent(t)
	state, err := fx.ti.authnChallengeCache.Get(t.Context(), "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	state.FirstParty = true
	require.NoError(t, fx.ti.authnChallengeCache.Store(t.Context(), state))

	status, page := renderPage(t, fx.consentActionFixture)
	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, `value="connect"`)
	require.NotContains(t, page, "data-connect-block", "a person with access connects")

	fx.ti.service.SetAuthClientPermitted(false)
	_, page = renderPage(t, fx.consentActionFixture)
	require.Contains(t, page, "data-connect-block >You don't have access to this server.</span")
	fx.ti.service.SetAuthClientPermitted(true)

	legacy := createConsentRemoteClient(t, t.Context(), fx.ti.conn, fx.projectID, fx.orgID, "legacy-"+uuid.NewString()[:8], "")
	_, page = renderPage(t, fx.consentActionFixture)
	require.NotContains(t, page, legacy.String(), "only offered registrations have cards")
	form := url.Values{"state": {fx.stateID}, "csrf_token": {"csrf-token"}, "action": {"connect"}, "client_id": {legacy.String()}}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	require.ErrorContains(t, fx.ti.service.ServeConsentAction(httptest.NewRecorder(), req, fx.endpoint), "unknown Client")
}

// A stored gateway's page that can approve refuses a person who may connect
// to none of its servers before listing them: the MCP client's page and a
// catalog review. A page that approves nothing keeps the servers, which an
// older token may still use: the connect-only page and one server's page.
func TestGatewayConsent_NoGatewayAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		firstParty bool
		review     bool
		focus      bool
		refused    bool
	}{
		{name: "approval page", refused: true},
		{name: "catalog review", firstParty: true, review: true, refused: true},
		{name: "connect-only page", firstParty: true},
		{name: "one server's page", focus: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "gw-no-access-"+uuid.NewString()[:8])
			registerPageClient(t, ctx, fx)
			slug := "member-" + uuid.NewString()[:8]
			member := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, slug, "https://member.example.com/mcp", uuid.NullUUID{}, 0, mcpservers.VisibilityPrivate)
			_, err := fx.ti.conn.Exec(ctx, "DELETE FROM principal_grants WHERE organization_id = $1 AND principal_urn = $2", fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID).String()) //nolint:glint // notestingrawsql: removes the gateway grant the fixture seeds
			require.NoError(t, err)
			state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
			require.NoError(t, err)
			state.FirstParty = tc.firstParty
			if tc.review {
				state.CodeReconnect = &mcp.CodeReconnectBinding{UserID: fx.subject.ID, Server: slug, ServerID: member.mcpServerID, ExpiresAt: time.Now().Add(time.Hour), CatalogID: uuid.New(), ClientID: state.ClientID, ReviewReady: true}
				state.FocusServer, state.AuthorizerUserID, state.AuthorizerImpersonated, state.Browser = slug, fx.subject.ID, new(false), nil
			}
			require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))
			if tc.focus {
				fx.server = slug
			}

			status, page := renderPage(t, fx)

			if !tc.refused {
				require.Equal(t, http.StatusOK, status, page)
				require.NotContains(t, page, "You don't have access to this MCP server")
				return
			}
			require.Equal(t, http.StatusForbidden, status, page)
			require.Contains(t, page, "You don't have access to")
			require.NotContains(t, page, "data-gateway-server=")
			require.NotContains(t, page, "data-connect-link")
		})
	}
}

// A stored gateway has no connection of its own: a person who may connect to
// one of its servers can approve it without any grant on the gateway, and a
// server they may not use is left off the page rather than refusing it.
func TestGatewayConsent_StoredGatewayAdmitsThroughItsServers(t *testing.T) {
	t.Parallel()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "gw-member-access-"+uuid.NewString()[:8])
	registerPageClient(t, ctx, fx)
	reachableSlug := "reachable-" + uuid.NewString()[:8]
	reachable := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, reachableSlug, "https://reachable.example.com/mcp", uuid.NullUUID{}, 0, mcpservers.VisibilityPrivate)
	unreachableSlug := "unreachable-" + uuid.NewString()[:8]
	createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, unreachableSlug, "https://unreachable.example.com/mcp", uuid.NullUUID{}, 1, mcpservers.VisibilityPrivate)
	principal := urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID)
	_, err := fx.ti.conn.Exec(ctx, "DELETE FROM principal_grants WHERE organization_id = $1 AND principal_urn = $2", fx.orgID, principal.String()) //nolint:glint // notestingrawsql: removes the gateway grant the fixture seeds
	require.NoError(t, err)
	seedPrincipalMCPConnectGrant(t, ctx, fx.ti, fx.orgID, principal, reachable.mcpServerID)

	status, page := renderPage(t, fx)

	require.Equal(t, http.StatusOK, status, page)
	require.NotContains(t, page, "You don't have access to")
	require.Contains(t, page, `data-gateway-server="`+reachableSlug+`"`)
	require.NotContains(t, page, `data-gateway-server="`+unreachableSlug+`"`)
}

// A stored gateway's hosted server is public, but the toolset behind it is
// private and the person may not connect to it: that server admits nobody and
// isn't listed, so the person is refused and asked to request access to the
// gateway's servers, never Connect on the gateway itself.
func TestGatewayConsent_StoredGatewayChecksAHostedServersToolset(t *testing.T) {
	t.Parallel()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "gw-private-toolset-"+uuid.NewString()[:8])
	registerPageClient(t, ctx, fx)
	hosted := seedHostedMetaMember(t, ctx, fx.ti, metaServerID, "Hosted", 0, mcpservers.VisibilityPublic)
	testenv.SetHostedMCP(t, ctx, fx.ti.conn, fx.projectID, hosted.toolsetID, testenv.HostedMCP{Visibility: "private"})
	_, err := fx.ti.conn.Exec(ctx, "DELETE FROM principal_grants WHERE organization_id = $1 AND principal_urn = $2", fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID).String()) //nolint:glint // notestingrawsql: removes the gateway grant the fixture seeds
	require.NoError(t, err)

	status, page := renderPage(t, fx)

	require.Equal(t, http.StatusForbidden, status, page)
	require.Contains(t, page, "You don't have access to")
	require.NotContains(t, page, `data-gateway-server="`+hosted.slug+`"`)
	// The request is for Connect on the refused server's toolset, the grant
	// that admits the person, never an empty resource that asks for every
	// server.
	require.Contains(t, page, "/request-access?")
	require.Contains(t, page, "scope=mcp%3Aconnect")
	require.Contains(t, page, "resource_id="+hosted.toolsetID.String())
	require.NotContains(t, page, "resource_id="+metaServerID.String())
	require.NotContains(t, page, "/access/challenges")
}

// A capture can't approve a server the person may no longer use, even while
// they still reach another server on the gateway.
func TestGatewayConsent_ApprovalRefusesACapturedServerNoLongerAdmitted(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "approve-member-gone-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	removed := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Removed", "removed", 1, newCatalogUpstream(t, 1).url)
	seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Kept", "kept", 2, newCatalogUpstream(t, 1).url)
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	inventory := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	require.NoError(t, testrepo.New(ti.conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: mcpservers.VisibilityDisabled, ID: removed, ProjectID: *auth.ProjectID}))

	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {inventory.Attempt}, "tool_filtering": {"off"}, "tool_catalog_mode": {"cached"}}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(t.Context())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	err = ti.service.ServeConsent(w, req, endpoint)
	require.ErrorContains(t, err, "Reload the page")
	require.Empty(t, w.Header().Get("Location"))
}

// An organization gateway has no grant of its own: a person who may connect
// to none of the servers it lists gets the no-access page; one server is enough.
func TestGatewayConsent_OrganizationGatewayWithNoReachableServer(t *testing.T) {
	t.Parallel()
	for _, reachable := range []bool{false, true} {
		t.Run(map[bool]string{false: "none reachable", true: "one reachable"}[reachable], func(t *testing.T) {
			t.Parallel()
			ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "org-gw-"+uuid.NewString()[:8])
			registerPageClient(t, ctx, fx)
			fx.endpoint.RouteBase = mcproute.OrganizationGateway
			fx.endpoint.ProjectID = uuid.Nil
			state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
			require.NoError(t, err)
			state.Endpoint.RouteBase = fx.endpoint.RouteBase
			require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))
			member := createMetaMemberWithVisibility(t, ctx, fx.ti.conn, fx.projectID, metaServerID, "private-"+uuid.NewString()[:8], "https://private.example.com/mcp", uuid.NullUUID{}, 0, mcpservers.VisibilityPrivate)
			if reachable {
				seedPrincipalMCPConnectGrant(t, ctx, fx.ti, fx.orgID, urn.NewPrincipal(urn.PrincipalTypeUser, fx.subject.ID), member.mcpServerID)
			}

			status, page := renderPage(t, fx)

			if reachable {
				require.Equal(t, http.StatusOK, status, page)
				return
			}
			require.Equal(t, http.StatusForbidden, status, page)
			require.Contains(t, page, "You don't have access to")
			require.Contains(t, page, "/access/challenges")
			// A click from the page shown before then returns to the page, even for a service it no longer lists.
			requireBackToPage(t, fx, postCardAction(t, fx, "connect", uuid.New()))
		})
	}
}

// Approving a gateway checks the person's access again, so a page captured
// before access was removed can't approve it.
func TestGatewayConsent_ApprovalAfterAccessIsRemovedIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestMCPServiceWithIdentityResolver(t, &mockIdentityResolver{})
	auth, _ := contextvalues.GetAuthContext(ctx)
	_, issuer, client := seedPrivateToolsetWithIssuer(t, ctx, ti)
	slug := "approve-revoked-" + uuid.NewString()
	gateway := createMetaMcpEndpoint(t, ctx, ti.conn, *auth.ProjectID, auth.ActiveOrganizationID, slug, issuer.ID)
	source := seedMetaMemberWithUpstream(t, ctx, ti.conn, *auth.ProjectID, gateway.ID, "Source", "source", 1, newCatalogUpstream(t, 1).url)
	require.NoError(t, testrepo.New(ti.conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{Visibility: mcpservers.VisibilityPrivate, ID: source, ProjectID: *auth.ProjectID}))
	stateID, csrf := seedGatewayConsentChallenge(t, ctx, ti, issuer.ID, client, gateway.ID, slug)
	inventory := gatewayInventoryFromPage(t, consentGetPageWithContext(t, ctx, ti, slug, stateID))
	_, err := ti.conn.Exec(ctx, "DELETE FROM principal_grants WHERE organization_id = $1 AND principal_urn = $2", auth.ActiveOrganizationID, urn.NewPrincipal(urn.PrincipalTypeUser, mockidp.MockUserID).String()) //nolint:glint // notestingrawsql: removes the person's grants after the page captured the gateway
	require.NoError(t, err)

	endpoint, err := ti.service.LoadResolvedMcpEndpointBySlug(ctx, ti.logger, slug, "mcp")
	require.NoError(t, err)
	form := url.Values{"state": {stateID}, "csrf_token": {csrf}, "action": {"approve"}, "tool_inventory_id": {inventory.Attempt}, "tool_filtering": {"off"}, "tool_catalog_mode": {"cached"}}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode())).WithContext(t.Context())
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	err = ti.service.ServeConsent(w, req, endpoint)
	require.Error(t, err)
	require.Contains(t, err.Error(), "mcp:connect")
	require.Empty(t, w.Header().Get("Location"))
}

// A reconnect the page forces for an agent attachment is blocked like any other.
func TestConsentConnect_ForcedReconnectShowsTheBlock(t *testing.T) {
	t.Parallel()
	fx := seedNoConnectConsent(t, mcpservers.VisibilityPrivate)
	fx.grantConnect(t, fx.endpoint.McpServerID.UUID.String())
	state, err := fx.ti.authnChallengeCache.Get(t.Context(), "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	state.FirstParty = true
	state.AutoConnectDone = true
	state.ReauthenticateClientID = fx.registration
	require.NoError(t, fx.ti.authnChallengeCache.Store(t.Context(), state))
	fx.ti.service.SetAuthClientPermitted(false)

	status, page := renderPage(t, fx.consentActionFixture)

	require.Equal(t, http.StatusOK, status, page)
	require.Contains(t, page, `disabled aria-describedby="connect-block-`+fx.registration.String()+`"`)
	require.Contains(t, page, "data-connect-block >You don't have access to this server.</span")
}

// A gateway row's Connect is judged against that row's own server, not
// another row that signs in through the same service.
func TestGatewayConnect_RowClickChecksThatRowsServer(t *testing.T) {
	t.Parallel()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "row-gw-"+uuid.NewString()[:8])
	registration := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "row-"+uuid.NewString()[:8], "")
	slug := "row-member-" + uuid.NewString()[:8]
	member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, slug, "https://row-member.example.com/mcp", uuid.NullUUID{}, 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, member, registration)
	post := func(row string) *url.URL {
		form := url.Values{"state": {fx.stateID}, "csrf_token": {"csrf-token"}, "action": {"connect"}, "client_id": {registration.String()}, "row": {row}}
		req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		require.NoError(t, fx.ti.service.ServeConsentAction(w, req, fx.endpoint))
		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		loc, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		return loc
	}

	fx.ti.service.SetAuthClientPermission(func() bool { return true })
	require.NotEmpty(t, post(slug).Host, "the row's server can connect, so the sign-in starts")
	requireBackToPage(t, fx, post("no-such-server"))
	fx.ti.service.SetAuthClientPermission(func() bool { return false })
	requireBackToPage(t, fx, post(slug))
}

// seedSharedRegistrationGateway is a gateway whose two members offer one registration, at urlA and urlB.
func seedSharedRegistrationGateway(t *testing.T, urlA, urlB string) (context.Context, consentActionFixture, uuid.UUID, seededMetaMember, string, string) {
	t.Helper()
	ctx, fx, metaServerID := seedMetaConsentEndpoint(t, "shared-gw-"+uuid.NewString()[:8])
	registerPageClient(t, ctx, fx)
	registration := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "shared-"+uuid.NewString()[:8], "")
	issuerID := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, registration)
	slugA, slugB := "shared-a-"+uuid.NewString()[:8], "shared-b-"+uuid.NewString()[:8]
	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, slugA, urlA, conv.ToNullUUID(issuerID), 0)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberA, registration)
	memberB := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaServerID, slugB, urlB, conv.ToNullUUID(issuerID), 1)
	seedAuthorizedMetaConsentOffer(t, ctx, fx, memberB, registration)
	return ctx, fx, registration, memberA, slugA, slugB
}

// postRowConnect clicks one gateway row's Connect and returns the redirect.
func postRowConnect(t *testing.T, fx consentActionFixture, registration uuid.UUID, row string) *url.URL {
	t.Helper()
	form := url.Values{"state": {fx.stateID}, "csrf_token": {"csrf-token"}, "action": {"connect"}, "client_id": {registration.String()}, "row": {row}}
	if fx.server != "" {
		form.Set("server", fx.server)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+fx.endpoint.Slug+"/connect/remote-session", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	require.NoError(t, fx.ti.service.ServeConsentAction(w, req, fx.endpoint))
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	return loc
}

// Two gateway servers at different resources sharing one service can't be told apart at login, so
// both rows ask for an administrator; at one resource they connect as before.
func TestGatewayConnect_ServiceSharedAcrossResources(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		urlB    string
		blocked bool
	}{
		{name: "different resources", urlB: "https://shared-b.example.com/mcp", blocked: true},
		{name: "same resource", urlB: "https://shared-a.example.com/mcp/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, fx, registration, _, slugA, slugB := seedSharedRegistrationGateway(t, "https://shared-a.example.com/mcp", tc.urlB)

			status, page := renderPage(t, fx)

			require.Equal(t, http.StatusOK, status, page)
			if !tc.blocked {
				require.NotContains(t, page, "data-connect-block")
				require.NotEmpty(t, postRowConnect(t, fx, registration, slugA).Host, "the sign-in starts")
				return
			}
			for _, slug := range []string{slugA, slugB} {
				require.Contains(t, page, `disabled aria-describedby="connect-block-`+slug+`"`)
			}
			require.Contains(t, page, "Ask your administrator.")
			requireBackToPage(t, fx, postRowConnect(t, fx, registration, slugA))

			fx.server = slugA
			_, page = renderPage(t, fx)
			require.Contains(t, page, `disabled aria-describedby="connect-block-`+registration.String()+`"`, "the server's own page blocks it too")
			require.Contains(t, page, "This service's sign-in isn't set up yet.")
		})
	}
}

// A reconnect link lists only its own server, and the login then picks that one, so a second server
// sharing the service at another resource leaves its Reconnect working.
func TestGatewayConnect_ReconnectLinkKeepsSharedServiceWorking(t *testing.T) {
	t.Parallel()
	ctx, fx, registration, memberA, slugA, _ := seedSharedRegistrationGateway(t, "https://shared-a.example.com/mcp", "https://shared-b.example.com/mcp")
	state, err := fx.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+fx.stateID)
	require.NoError(t, err)
	state.FirstParty = true
	state.AutoConnectDone = true
	state.CodeReconnect = &mcp.CodeReconnectBinding{UserID: fx.subject.ID, Server: slugA, ServerID: memberA.mcpServerID, ExpiresAt: time.Now().Add(time.Hour), ClientID: state.ClientID}
	state.FocusServer, state.AuthorizerUserID, state.AuthorizerImpersonated, state.Browser = slugA, fx.subject.ID, new(false), nil
	require.NoError(t, fx.ti.authnChallengeCache.Store(ctx, state))

	status, page := renderPage(t, fx)

	require.Equal(t, http.StatusOK, status, page)
	require.NotContains(t, page, "data-connect-block")
	require.NotEmpty(t, postCardAction(t, fx, "connect", registration).Host, "the sign-in starts for the linked server")
}
