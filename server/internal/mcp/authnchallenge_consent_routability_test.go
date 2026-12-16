// A remote_session is one grant per (subject, client), shared by every
// endpoint bound to that client, so the consent page sees live sessions the
// endpoint's runtime routing will never forward. Those must render as needing
// a reconnect, never as "Connected".

package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	tunneledmcp_repo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const consentReconnectCopy = ">Needs reconnecting</span>"

// grant writes a live session for the fixture subject on clientID; an empty
// resource is the pre-resource legacy shape.
func grant(t *testing.T, ctx context.Context, fx consentActionFixture, clientID uuid.UUID, resource string) {
	t.Helper()
	encrypted := sealSessionToken(t, ctx, fx.ti.conn, clientID, upstreamtokens.RemoteSessionAccessToken, "token-"+clientID.String())
	_, err := remotesessions_repo.New(fx.ti.conn).UpsertRemoteSessionFixture(ctx, remotesessions_repo.UpsertRemoteSessionFixtureParams{
		SubjectUrn:               fx.subject,
		UserSessionIssuerID:      fx.shared,
		RemoteSessionClientID:    clientID,
		AccessTokenOrgEncrypted:  encrypted,
		AccessExpiresAt:          pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
		RefreshTokenOrgEncrypted: pgtype.Text{String: "", Valid: false},
		AuthorizationExpiresAt:   pgtype.Timestamptz{Valid: false},
		RefreshExpiresAt:         pgtype.Timestamptz{Valid: false},
		Scopes:                   []string{},
		Resource:                 conv.ToPGTextEmpty(resource),
		AutoRefresh:              true,
	})
	require.NoError(t, err)
}

// registerPageClient registers the OAuth client the challenge names, which
// the page looks up before rendering.
func registerPageClient(t *testing.T, ctx context.Context, fx consentActionFixture) {
	t.Helper()
	_, err := usersessions_repo.New(fx.ti.conn).CreateUserSessionClient(ctx, usersessions_repo.CreateUserSessionClientParams{
		UserSessionIssuerID:     fx.shared,
		ClientID:                "age3328-mcp-client",
		ClientSecretHash:        pgtype.Text{String: "", Valid: false},
		ClientName:              "Routability Client",
		RedirectUris:            []string{"http://example.com/cb"},
		ClientSecretExpiresAt:   pgtype.Timestamptz{},
		TokenEndpointAuthMethod: "none",
		ClientJwks:              nil,
		ClientJwksUri:           pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
}

// metaConsent seeds a gateway consent challenge plus one provider client,
// returning the client and its authorization server.
func metaConsent(t *testing.T, tag string) (context.Context, consentActionFixture, uuid.UUID, uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx, fx, metaID := seedMetaConsentEndpoint(t, tag+"-gw")
	registerPageClient(t, ctx, fx)
	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, tag, "")
	return ctx, fx, metaID, clientID, clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientID)
}

// standaloneConsent seeds a consent challenge for the single proxied server
// build creates, resolving to upstream.
func standaloneConsent(t *testing.T, tag, upstream string, build func(ctx context.Context, ti *testInstance, projectID, issuerID uuid.UUID, slug string) uuid.UUID) (context.Context, consentActionFixture) {
	t.Helper()
	ctx, ti := newTestMCPService(t)
	projectID, orgID := consentTestTenant(t, ctx)
	issuerID := createUserSessionIssuer(t, ctx, ti.conn, projectID)
	slug := tag + "-" + uuid.NewString()[:8]
	serverID := build(ctx, ti, projectID, issuerID, slug)
	endpoint, stateID, subject := mintConsentEndpointState(t, ctx, ti, projectID, orgID, issuerID, slug)
	endpoint.McpServerID = conv.ToNullUUID(serverID)
	endpoint.UpstreamResource = upstream
	fx := consentActionFixture{ti: ti, endpoint: endpoint, stateID: stateID, projectID: projectID, orgID: orgID, shared: issuerID, subject: subject, clientA: uuid.Nil, clientB: uuid.Nil, clientC: uuid.Nil, clientD: uuid.Nil}
	registerPageClient(t, ctx, fx)
	return ctx, fx
}

func createTunneledServer(t *testing.T, ctx context.Context, ti *testInstance, projectID, issuerID uuid.UUID, slug, identifier string) uuid.UUID {
	t.Helper()
	tunneled, err := tunneledmcp_repo.New(ti.conn).CreateServer(ctx, tunneledmcp_repo.CreateServerParams{
		ID:                 uuid.New(),
		ProjectID:          projectID,
		Name:               slug,
		KeyHash:            "hash-" + slug,
		KeyPrefix:          "pfx",
		ResourceIdentifier: conv.ToPGTextEmpty(identifier),
	})
	require.NoError(t, err)
	server, err := mcpservers_repo.New(ti.conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID:                  uuid.New(),
		ProjectID:           projectID,
		Name:                conv.ToPGText(slug),
		Slug:                conv.ToPGText(slug),
		TunneledMcpServerID: conv.ToNullUUID(tunneled.ID),
		Visibility:          "public",
		UserSessionIssuerID: conv.ToNullUUID(issuerID),
	})
	require.NoError(t, err)
	return server.ID
}

// render GETs the consent page: the rendered html, or the auto-connect
// redirect the page issues once per challenge when its sole card is unlinked.
func render(t *testing.T, fx consentActionFixture, cookies ...*http.Cookie) (int, string, *url.URL) {
	t.Helper()
	target := "/mcp/" + fx.endpoint.Slug + "/connect?state=" + url.QueryEscape(fx.stateID)
	if fx.server != "" {
		target += "&server=" + url.QueryEscape(fx.server)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for _, cookie := range cookies {
		if cookie != nil {
			req.AddCookie(cookie)
		}
	}
	w := httptest.NewRecorder()
	require.NoError(t, fx.ti.service.ServeConsent(w, req, fx.endpoint))
	if w.Code == http.StatusOK {
		require.Equal(t, "frame-ancestors 'none'", w.Header().Get("Content-Security-Policy"))
		require.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	}
	var loc *url.URL
	if l := w.Header().Get("Location"); l != "" {
		var err error
		loc, err = url.Parse(l)
		require.NoError(t, err)
	}
	return w.Code, strings.Join(strings.Fields(w.Body.String()), " "), loc
}

// expect asserts the connected count and whether the reconnect prompt shows.
func expect(t *testing.T, fx consentActionFixture, connected, total int, reconnect bool) {
	t.Helper()
	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Contains(t, html, strconv.Itoa(connected)+" of "+strconv.Itoa(total)+" connected")
	if reconnect {
		require.Contains(t, html, consentReconnectCopy)
		require.Contains(t, html, "> Reconnect </button>")
	} else {
		require.NotContains(t, html, consentReconnectCopy)
	}
}

func expectRechecks(t *testing.T, fx consentActionFixture, count int) {
	t.Helper()
	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Equal(t, count, strings.Count(html, "data-validate-link"), html)
}

// expectAutoReconnect asserts the page sent the subject straight to the
// provider with the resource the new grant will record.
func expectAutoReconnect(t *testing.T, fx consentActionFixture, resource string) {
	t.Helper()
	code, html, loc := render(t, fx)
	require.Equal(t, http.StatusSeeOther, code, html)
	require.NotNil(t, loc)
	require.Equal(t, resource, loc.Query().Get("resource"))
}

// The production shape: a grant minted through a sibling server before
// resources were recorded is live, shared with the gateway, and unroutable.
func TestServeConsent_MetaRemoteMemberLegacyGrantAsksForReconnect(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "rt-legacy")
	const upstream = "https://member.example.com/mcp"
	member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, "rt-legacy-member", upstream, conv.ToNullUUID(issuerID), 0)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, member.mcpServerID, clientID, authz.AuthClientTypeRemoteSession)
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, member.mcpServerID.String())
	fx.server = "rt-legacy-member"

	grant(t, ctx, fx, clientID, "")
	expect(t, fx, 0, 1, true)
	require.Equal(t, upstream, postConnectAction(t, fx, clientID).Query().Get("resource"))
	grant(t, ctx, fx, clientID, "https://elsewhere.example.com/mcp")
	expect(t, fx, 0, 1, true)
	grant(t, ctx, fx, clientID, upstream+"/")
	expect(t, fx, 1, 1, false)
	expectRechecks(t, fx, 1)
}

// A tunneled member accepts an unqualified grant; only one qualified to
// another identifier is refused.
func TestServeConsent_MetaTunneledMemberHonoursIdentifierRule(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "rt-tunnel")
	const identifier = "urn:gram:tunnel:routability"
	member := createTunneledMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, "rt-tunnel-member", identifier, conv.ToNullUUID(issuerID), 0)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, member.mcpServerID, clientID, authz.AuthClientTypeRemoteSession)
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, member.mcpServerID.String())
	fx.server = "rt-tunnel-member"

	grant(t, ctx, fx, clientID, "")
	expect(t, fx, 1, 1, false)
	grant(t, ctx, fx, clientID, identifier)
	expect(t, fx, 1, 1, false)
	grant(t, ctx, fx, clientID, "urn:gram:tunnel:other")
	expect(t, fx, 0, 1, true)
	require.Equal(t, identifier, postConnectAction(t, fx, clientID).Query().Get("resource"))
}

// A provider no member claims serves no server on the gateway, so neither
// the gateway's page nor any server's page shows it.
func TestServeConsent_MetaUnclaimedProviderIsNotShown(t *testing.T) {
	t.Parallel()
	ctx, fx, _, clientID, _ := metaConsent(t, "rt-unclaimed")
	grant(t, ctx, fx, clientID, "")
	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.NotContains(t, html, "data-remote-client")
	require.Contains(t, html, "You don't have access to any servers on this gateway yet.")
}

// Two members on one upstream each use their own client, so another member's
// grant for the same upstream never competes with this member's.
func TestServeConsent_AnotherMembersGrantForTheSameUpstreamDoesNotCompete(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientA, issuerA := metaConsent(t, "rt-dup-a")
	const upstream = "https://dup.example.com/mcp"
	clientB := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "rt-dup-b", "")
	issuerB := clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, clientB)
	memberA := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, "rt-dup-member-a", upstream, conv.ToNullUUID(issuerA), 0)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, memberA.mcpServerID, clientA, authz.AuthClientTypeRemoteSession)
	memberB := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, "rt-dup-member-b", upstream, conv.ToNullUUID(issuerB), 1)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, memberB.mcpServerID, clientB, authz.AuthClientTypeRemoteSession)
	// Before any grant, the focused member offers only its own client.
	fx.server = "rt-dup-member-a"
	expect(t, fx, 0, 1, false)

	grant(t, ctx, fx, clientA, upstream)
	expect(t, fx, 1, 1, false)
	grant(t, ctx, fx, clientB, upstream)
	expect(t, fx, 1, 1, false)
	fx.server = "rt-dup-member-b"
	expect(t, fx, 1, 1, false)
}

// A single remote-backed server applies the rule against its one upstream.
func TestServeConsent_RemoteServerLegacyGrantAsksForReconnect(t *testing.T) {
	t.Parallel()
	const upstream = "https://single.example.com/mcp"
	ctx, fx := standaloneConsent(t, "rt-remote", upstream, func(ctx context.Context, ti *testInstance, projectID, issuerID uuid.UUID, slug string) uuid.UUID {
		server, _ := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstream, slug, "public", issuerID)
		return server.ID
	})
	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "rt-remote", "")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, clientID, authz.AuthClientTypeRemoteSession)
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, fx.endpoint.McpServerID.UUID.String())

	grant(t, ctx, fx, clientID, "")
	expectAutoReconnect(t, fx, upstream)
	expect(t, fx, 0, 1, true)
	grant(t, ctx, fx, clientID, upstream)
	expect(t, fx, 1, 1, false)
}

// A client that recorded resource A's name and links, attached in resource
// B's context, lends B none of them: the card falls back to the issuer's
// own branding until it is rendered for A.
func TestServeConsent_OtherResourceDisplayFallsBackToIssuer(t *testing.T) {
	t.Parallel()
	const upstreamA = "https://res-a.example.com/mcp"
	const upstreamB = "https://res-b.example.com/mcp"
	ctx, fx := standaloneConsent(t, "rt-display", upstreamB, func(ctx context.Context, ti *testInstance, projectID, issuerID uuid.UUID, slug string) uuid.UUID {
		server, _ := createRemoteMcpEndpoint(t, ctx, ti.conn, projectID, upstreamB, slug, "public", issuerID)
		return server.ID
	})
	fx.endpoint.IsPublic = true
	clientID := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "rt-display", "")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, clientID, authz.AuthClientTypeRemoteSession)
	_, err := remotesessions_repo.New(fx.ti.conn).UpdateRemoteSessionClientResourceDisplay(ctx, remotesessions_repo.UpdateRemoteSessionClientResourceDisplayParams{
		ResourceIdentifier:    conv.ToPGText(upstreamA),
		ResourceName:          "Resource A",
		ResourceDocumentation: "",
		ResourcePolicyUri:     "https://res-a.example.com/policy",
		ResourceTosUri:        "",
		ID:                    clientID,
		ProjectID:             fx.projectID,
		OrganizationID:        fx.orgID,
	})
	require.NoError(t, err)
	grant(t, ctx, fx, clientID, upstreamB)

	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.NotContains(t, html, "Resource A")
	require.NotContains(t, html, "https://res-a.example.com/policy")
	require.Contains(t, html, `aria-label="Disconnect rt-display-rsi"`)

	// Rendered for A itself, with a grant A routes, the card is A's.
	fx.endpoint.UpstreamResource = upstreamA
	grant(t, ctx, fx, clientID, upstreamA)
	code, html, _ = render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Contains(t, html, "Resource A")
	require.Contains(t, html, `href="https://res-a.example.com/policy"`)
}

// A tunneled server routes each card's grant by that card's own client, so
// every card is judged against the server's resource identifier on its own.
func TestServeConsent_TunneledServerJudgesEachCardsGrant(t *testing.T) {
	t.Parallel()
	const identifier = "https://mcp.example.test/a%2Fb/"
	var serverID uuid.UUID
	ctx, fx := standaloneConsent(t, "rt-tunnel", identifier, func(ctx context.Context, ti *testInstance, projectID, issuerID uuid.UUID, slug string) uuid.UUID {
		serverID = createTunneledServer(t, ctx, ti, projectID, issuerID, slug, identifier)
		return serverID
	})
	fx.endpoint.IsPublic = true
	own := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "rt-tunnel-own", "")
	stampRemoteSessionIssuer(t, ctx, fx.ti.conn, fx.projectID, serverID, conv.ToNullUUID(clientRemoteIssuerID(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, own)))
	other := createConsentRemoteClient(t, ctx, fx.ti.conn, fx.projectID, fx.orgID, "rt-tunnel-other", "")
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, own, authz.AuthClientTypeRemoteSession)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, fx.endpoint.McpServerID.UUID, other, authz.AuthClientTypeRemoteSession)

	grant(t, ctx, fx, other, "https://unrelated.example.com/mcp")
	grant(t, ctx, fx, own, "")
	expect(t, fx, 1, 2, true)
	grant(t, ctx, fx, other, strings.TrimRight(identifier, "/"))
	expect(t, fx, 2, 2, false)
	expectRechecks(t, fx, 2)
	grant(t, ctx, fx, own, "urn:gram:tunnel:other")
	expect(t, fx, 1, 2, true)
	expectRechecks(t, fx, 1)
	grant(t, ctx, fx, own, strings.TrimRight(identifier, "/"))
	expect(t, fx, 2, 2, false)
	expectRechecks(t, fx, 2)
	grant(t, ctx, fx, own, "https://mcp.example.test/a/b/")
	expect(t, fx, 1, 2, true)
	expectRechecks(t, fx, 1)
}

// A server picked from the gateway's list shows its page, which says what
// connecting does; a connect opened for that one server, as a tool call's
// link opens it, goes straight on to its provider.
func TestServeConsent_GatewayServerLinkGoesStraightToProvider(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "rt-link")
	const upstream = "https://link.example.com/mcp"
	member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, "rt-link-member", upstream, conv.ToNullUUID(issuerID), 0)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, member.mcpServerID, clientID, authz.AuthClientTypeRemoteSession)
	seedUserMCPConnectGrant(t, ctx, fx.ti.conn, fx.orgID, fx.subject.ID, member.mcpServerID.String())

	fx.server = "rt-link-member"
	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Contains(t, html, "Connecting is all rt-link-member needs")

	// Its Connect posts the server, which the provider callback returns to.
	login := postConnectAction(t, fx, clientID)
	require.Equal(t, "rt-link-member", mintedRemoteLoginState(t, ctx, fx, login.Query().Get("state")).ConsentServer)

	linked := firstPartyConsent(t, ctx, fx)
	linked.server = ""
	state, err := linked.ti.authnChallengeCache.Get(ctx, "authnChallenge:"+linked.stateID)
	require.NoError(t, err)
	state.FocusServer = "rt-link-member"
	require.NoError(t, linked.ti.authnChallengeCache.Store(ctx, state))
	expectAutoReconnect(t, linked, upstream)
}

// A gateway with a few servers lists them open; past five the list starts
// collapsed behind its summary.
func TestServeConsent_GatewayListOpensOnlyWhenShort(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, clientID, issuerID := metaConsent(t, "rt-list")
	upstream := newRecordingUpstream(t, "tool")
	grant(t, ctx, fx, clientID, upstream.url)
	for i := range 5 {
		member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, fmt.Sprintf("rt-list-%d", i), upstream.url, conv.ToNullUUID(issuerID), int32(i))
		seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, member.mcpServerID, clientID, authz.AuthClientTypeRemoteSession)
	}
	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Regexp(t, `data-gateway-list data-state="[^"]+" open`, html)

	member := createMetaMember(t, ctx, fx.ti.conn, fx.projectID, metaID, "rt-list-5", upstream.url, conv.ToNullUUID(issuerID), 5)
	seedConsentAuthOffer(t, ctx, fx.ti, fx.orgID, fx.projectID, member.mcpServerID, clientID, authz.AuthClientTypeRemoteSession)
	code, html, _ = render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Regexp(t, `data-gateway-list data-state="[^"]+" >`, html)
}

// Re-consenting to a gateway keeps the discovery mode the subject chose for
// its previous connection instead of falling back to the gateway default.
func TestServeConsent_GatewayPrefillsStoredDiscoveryMode(t *testing.T) {
	t.Parallel()
	ctx, fx, metaID, _, _ := metaConsent(t, "dm-prefill")
	directSelected := regexp.MustCompile(`value="direct"\s+selected`)

	code, html, _ := render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Contains(t, html, `name="discovery_mode"`)
	require.NotRegexp(t, directSelected, html)

	mode := metamcp.DiscoveryModeDirect
	raw, err := json.Marshal(&toolfilter.SessionPolicy{Resource: "meta_mcp_server:" + metaID.String(), Selection: nil, Gateway: &toolfilter.GatewayOptions{DiscoveryMode: &mode}})
	require.NoError(t, err)
	seedSubjectSessionPolicy(t, ctx, fx, raw)

	code, html, _ = render(t, fx)
	require.Equal(t, http.StatusOK, code, html)
	require.Regexp(t, directSelected, html)
}
