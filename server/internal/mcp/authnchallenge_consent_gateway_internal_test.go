package mcp

import (
	"bytes"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
)

func gatewayTestMember(slug, name string, issuer uuid.UUID, projectID uuid.UUID, registrations ...string) metaMember {
	member := metaMember{
		slug:                  slug,
		name:                  name,
		projectID:             projectID,
		remoteSessionIssuerID: uuid.NullUUID{UUID: issuer, Valid: issuer != uuid.Nil},
	}
	if len(registrations) > 0 {
		member.associatedClients = make(map[uuid.UUID]bool, len(registrations))
		for _, registration := range registrations {
			member.associatedClients[gatewayTestClientID(issuer, registration)] = true
		}
	}
	return member
}

func gatewayTestClientID(issuer uuid.UUID, label string) uuid.UUID {
	return uuid.NewSHA1(issuer, []byte(label))
}

func gatewayTestCard(clientID string, issuer uuid.UUID, projectID uuid.NullUUID) remoteSessionCard {
	return remoteSessionCard{ClientID: gatewayTestClientID(issuer, clientID).String(), IssuerDisplay: clientID, remoteSessionIssuerID: issuer, projectID: projectID}
}

func serverBySlug(t *testing.T, view *gatewayConsentView, slug string) gatewayServer {
	t.Helper()
	for _, server := range view.Servers {
		if server.Slug == slug {
			return server
		}
	}
	t.Fatalf("server %q not listed", slug)
	return gatewayServer{}
}

// Each server takes its status from the services that sign in to it: none
// needed, connected, needing a reconnect, or not connected. Servers needing
// action list first, and only usable ones count as connected.
func TestGatewayServersView_StatusesAndOrder(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	github, linear, notion := uuid.New(), uuid.New(), uuid.New()
	members := []metaMember{
		gatewayTestMember("docs", "Docs", uuid.Nil, project),
		gatewayTestMember("github", "GitHub", github, project, "github-client"),
		gatewayTestMember("linear", "Linear", linear, project, "linear-client"),
		gatewayTestMember("notion", "Notion", notion, project, "notion-client"),
	}
	githubCard := gatewayTestCard("github-client", github, uuid.NullUUID{UUID: project, Valid: true})
	githubCard.Connected = true
	linearCard := gatewayTestCard("linear-client", linear, uuid.NullUUID{UUID: project, Valid: true})
	linearCard.Expired = true
	notionCard := gatewayTestCard("notion-client", notion, uuid.NullUUID{})

	view := gatewayServersView(members, []remoteSessionCard{githubCard, linearCard, notionCard})

	require.Equal(t, gatewayServerNoSignIn, serverBySlug(t, view, "docs").Status)
	require.Equal(t, gatewayServerConnected, serverBySlug(t, view, "github").Status)
	require.Equal(t, gatewayServerReconnect, serverBySlug(t, view, "linear").Status)
	require.Equal(t, gatewayServerNotConnected, serverBySlug(t, view, "notion").Status)
	require.Equal(t, 2, view.ReadyCount)

	order := make([]string, 0, len(view.Servers))
	for _, server := range view.Servers {
		order = append(order, server.Slug)
	}
	require.Equal(t, []string{"linear", "notion", "github", "docs"}, order)
}

// A server's connect page for an upstream no linked service signs in to says
// an administrator must set it up, rather than offering nothing to connect.
func TestConsentTemplate_GatewayServerNotSetUp(t *testing.T) {
	t.Parallel()

	view := gatewayServersView([]metaMember{gatewayTestMember("eng.jira", "Jira", uuid.New(), uuid.New())}, nil)
	require.Equal(t, gatewayServerNotSetUp, view.Servers[0].Status)
	require.Equal(t, 0, view.ReadyCount)
	focus := view.Servers[0]
	view.Focus = &focus

	page := renderGatewayConsent(t, gatewayTemplateData(view, nil))
	require.Contains(t, page, "Ask an administrator to set up sign-in for it")
	require.NotContains(t, page, "Connecting is all")
}

// A project's service signs in only that project's servers; a service no
// project owns signs in any server on its authorization server. A server no
// service signs in to cannot be connected until one is set up.
func TestGatewayServersView_MatchesCardsByProject(t *testing.T) {
	t.Parallel()

	first, second := uuid.New(), uuid.New()
	github := uuid.New()
	members := []metaMember{
		gatewayTestMember("first.github", "GitHub", github, first, "first-client", "org-client"),
		gatewayTestMember("second.github", "GitHub", github, second, "org-client"),
	}
	firstCard := gatewayTestCard("first-client", github, uuid.NullUUID{UUID: first, Valid: true})
	firstCard.Connected = true

	view := gatewayServersView(members, []remoteSessionCard{firstCard})
	require.Equal(t, gatewayServerConnected, serverBySlug(t, view, "first.github").Status)
	require.Equal(t, gatewayServerNotSetUp, serverBySlug(t, view, "second.github").Status)

	orgCard := gatewayTestCard("org-client", github, uuid.NullUUID{})
	view = gatewayServersView(members, []remoteSessionCard{orgCard})
	require.Equal(t, gatewayServerNotConnected, serverBySlug(t, view, "first.github").Status)
	require.Equal(t, gatewayServerNotConnected, serverBySlug(t, view, "second.github").Status)
}

// A service the identity provider signs in to counts once its exchange is
// known to work; before that the server is not counted as connected.
func TestGatewayServersView_ChainedCountsOnceChecked(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	idp := uuid.New()
	members := []metaMember{gatewayTestMember("wiki", "Wiki", idp, project, "wiki-client")}
	card := gatewayTestCard("wiki-client", idp, uuid.NullUUID{})
	card.Chained = true
	card.ChainCheck = chainCheckPending

	view := gatewayServersView(members, []remoteSessionCard{card})
	require.Equal(t, gatewayServerChainPending, view.Servers[0].Status)
	require.Equal(t, 0, view.ReadyCount)

	card.ChainCheck = chainCheckConnected
	view = gatewayServersView(members, []remoteSessionCard{card})
	require.Equal(t, gatewayServerChained, view.Servers[0].Status)
	require.Equal(t, 1, view.ReadyCount)
}

// One usable service is enough: a server routes its calls to whichever of its
// services holds a credential.
func TestGatewayServersView_AnyUsableServiceConnects(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	github := uuid.New()
	members := []metaMember{gatewayTestMember("github", "GitHub", github, project, "project-client", "org-client")}
	stale := gatewayTestCard("project-client", github, uuid.NullUUID{UUID: project, Valid: true})
	stale.Expired = true
	live := gatewayTestCard("org-client", github, uuid.NullUUID{})
	live.Connected = true

	view := gatewayServersView(members, []remoteSessionCard{stale, live})
	require.Equal(t, gatewayServerConnected, serverBySlug(t, view, "github").Status)
	require.Equal(t, 1, view.ReadyCount)
}

// A server's connect page shows only its services, and says how many other
// servers each one also connects.
func TestFocusedCards_NarrowsAndNotesSharedServices(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	github, linear := uuid.New(), uuid.New()
	members := []metaMember{
		gatewayTestMember("github", "GitHub", github, project, "github-client"),
		gatewayTestMember("github-enterprise", "GitHub Enterprise", github, project, "github-client"),
		gatewayTestMember("linear", "Linear", linear, project, "linear-client"),
	}
	cards := []remoteSessionCard{
		gatewayTestCard("github-client", github, uuid.NullUUID{}),
		gatewayTestCard("github-sibling", github, uuid.NullUUID{}),
		gatewayTestCard("linear-client", linear, uuid.NullUUID{}),
	}
	cards[1].Connected = true // The sibling is not assigned to either GitHub server.
	view := gatewayServersView(members, cards)
	require.Equal(t, gatewayServerNotConnected, serverBySlug(t, view, "github").Status)

	focused := focusedCards(view, serverBySlug(t, view, "github"), cards)
	require.Len(t, focused, 1)
	require.Equal(t, gatewayTestClientID(github, "github-client").String(), focused[0].ClientID)
	require.Equal(t, "Also connects 1 other server on this gateway", focused[0].SharedServerNote)

	focused = focusedCards(view, serverBySlug(t, view, "linear"), cards)
	require.Len(t, focused, 1)
	require.Empty(t, focused[0].SharedServerNote)
}

func TestGatewayServerConnectURL(t *testing.T) {
	t.Parallel()

	require.Equal(t,
		"https://app.example.com/mcp/gateway/acme/connect/first-party?server=eng.github",
		gatewayServerConnectURL("https://app.example.com/mcp/gateway/acme", "eng.github"))
	require.Equal(t,
		"https://app.example.com/mcp/tools/connect/first-party?server=a+b%26c",
		gatewayServerConnectURL("https://app.example.com/mcp/tools", "a b&c"))
	require.Empty(t, gatewayServerConnectURL("", "github"))
	require.Empty(t, gatewayServerConnectURL("https://app.example.com/mcp/tools", ""))
}

// Only a member that signs in through a service on a gateway a person signs
// in to has a connect page to point at.
func TestMetaGateMemberConnectURL(t *testing.T) {
	t.Parallel()

	issuer := uuid.New()
	gate := metaGateContext{connectRoot: "https://app.example.com/mcp/tools"}
	require.Equal(t, "https://app.example.com/mcp/tools/connect/first-party?server=github", gate.memberConnectURL(gatewayTestMember("github", "", issuer, uuid.New())))
	require.Empty(t, gate.memberConnectURL(gatewayTestMember("docs", "", uuid.Nil, uuid.New())))
	require.Empty(t, metaGateContext{}.memberConnectURL(gatewayTestMember("github", "", issuer, uuid.New())))
}

// Where the typed auth client resolver judged a member, what it decided sets
// the connect page, never the member's derived authorization server.
func TestMetaGateMemberConnectURL_TypedChoiceDecides(t *testing.T) {
	t.Parallel()

	gate := metaGateContext{connectRoot: "https://app.example.com/mcp/tools", memberChoices: &memberChoices{}}
	link := "https://app.example.com/mcp/tools/connect/first-party?server=github"
	registration := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	for _, tc := range []struct {
		name          string
		derivedIssuer uuid.UUID
		resolution    *authClientResolution
		registration  uuid.NullUUID
		want          string
	}{
		{name: "choice names a registration and no issuer was derived", derivedIssuer: uuid.Nil, resolution: &authClientResolution{outcome: authClientResolved}, registration: registration, want: link},
		{name: "resolved no-auth choice though an issuer was derived", derivedIssuer: uuid.New(), resolution: &authClientResolution{outcome: authClientNoAuth}, want: ""},
		{name: "no recorded choice on a server that needs authentication", derivedIssuer: uuid.Nil, resolution: &authClientResolution{outcome: authClientGap, reason: authClientReasonMissingChoice}, want: link},
		{name: "gap on a server that needs no authentication though an issuer was derived", derivedIssuer: uuid.New(), resolution: &authClientResolution{outcome: authClientGap, noAuthAllowed: true}, want: ""},
		{name: "stale no-auth choice only a new consent replaces", derivedIssuer: uuid.New(), resolution: &authClientResolution{outcome: authClientGap, noAuthChoice: true}, want: ""},
		{name: "member the resolver did not judge keeps its derived issuer", derivedIssuer: uuid.New(), resolution: nil, want: link},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			member := gatewayTestMember("github", "", tc.derivedIssuer, uuid.New())
			member.authClient = tc.resolution
			member.chosenClientID = tc.registration
			require.Equal(t, tc.want, gate.memberConnectURL(member))
		})
	}

	derived := gatewayTestMember("github", "", uuid.New(), uuid.New())
	derived.authClient = &authClientResolution{outcome: authClientGap, noAuthAllowed: true}
	require.Equal(t, link, metaGateContext{connectRoot: "https://app.example.com/mcp/tools", memberChoices: &memberChoices{consentPreview: true}}.memberConnectURL(derived), "a consent preview keeps the derived issuer")
}

// A member with nothing routed, or a rejected credential, names the page that
// connects it when the gateway has one.
func TestMemberAuthFailure_LinksConnectPage(t *testing.T) {
	t.Parallel()

	member := gatewayTestMember("github", "GitHub", uuid.New(), uuid.New())
	connectURL := "https://app.example.com/mcp/tools/connect/first-party?server=github"

	err := memberAuthFailure(member, memberDial{anonymous: true, fix: personFix(connectURL)}, http.StatusUnauthorized, false, true)
	require.ErrorContains(t, err, `server "github" is not connected for this user`)
	require.ErrorContains(t, err, connectURL)

	err = memberAuthFailure(member, memberDial{anonymous: false, fix: personFix(connectURL)}, http.StatusUnauthorized, false, true)
	require.ErrorContains(t, err, "rejected the user's credential")
	require.ErrorContains(t, err, connectURL)

	err = memberAuthFailure(member, memberDial{anonymous: true}, http.StatusUnauthorized, false, true)
	require.ErrorContains(t, err, "Ask your administrator to connect it")
}

func renderGatewayConsent(t *testing.T, data consentTemplateData) string {
	t.Helper()
	var page bytes.Buffer
	require.NoError(t, consentTemplate.Execute(&page, data))
	return normalizeWhitespace(page.String())
}

func gatewayTemplateData(view *gatewayConsentView, cards []remoteSessionCard) consentTemplateData {
	return consentTemplateData{
		ClientName:         "Example Client",
		MCPSlug:            "acme",
		MCPRouteBase:       mcproute.OrganizationGateway,
		State:              "state-id",
		CSRFToken:          "csrf",
		SubjectDisplay:     "user@example.com",
		ScriptURL:          "/mcp/consent-page-test.js",
		RemoteSessionCards: cards,
		ConsentEnabled:     true,
		Gateway:            view,
	}
}

// A gateway's page approves the gateway: it summarizes its servers behind a
// disclosure, links each to its connect page, and lists no services.
func TestConsentTemplate_GatewayListsServers(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	github := uuid.New()
	view := gatewayServersView([]metaMember{
		gatewayTestMember("docs", "Docs", uuid.Nil, project),
		gatewayTestMember("eng.github", "GitHub", github, project, "github-client"),
	}, []remoteSessionCard{gatewayTestCard("github-client", github, uuid.NullUUID{})})

	page := renderGatewayConsent(t, gatewayTemplateData(view, nil))

	require.Contains(t, page, "1 of 2 servers connected")
	require.Contains(t, page, "Show servers")
	// A server signing in through one service connects in place, with no
	// stop on its own page; a server needing no sign-in has nothing to do.
	require.Contains(t, page, `<input type="hidden" name="client_id" value="`+gatewayTestClientID(github, "github-client").String()+`" />`)
	require.Contains(t, page, "data-connect-link > Connect </button>")
	require.NotContains(t, page, "data-gateway-server-page")
	require.Contains(t, page, `id="consent-approve-button"`)
	require.NotContains(t, page, "data-service-connections")
	require.NotContains(t, page, "Connect or reconnect a service above to give access.")
}

// A server's connect page shows its services with no approval: connecting is
// what makes the server usable, and the page says so.
func TestConsentTemplate_GatewayServerPageHasNoApproval(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	github := uuid.New()
	cards := []remoteSessionCard{gatewayTestCard("github-client", github, uuid.NullUUID{})}
	view := gatewayServersView([]metaMember{gatewayTestMember("eng.github", "GitHub", github, project, "github-client")}, cards)
	focus := view.Servers[0]
	view.Focus = &focus

	page := renderGatewayConsent(t, gatewayTemplateData(view, focusedCards(view, focus, cards)))

	require.Contains(t, page, "Connect a server")
	require.Contains(t, page, "Connecting is all GitHub needs")
	require.Contains(t, page, "Go back to all servers to finish giving the client access")
	require.Contains(t, page, `<input type="hidden" name="server" value="eng.github" />`)
	require.Contains(t, page, `/mcp/gateway/acme/connect?state=state-id&server=" class="bg-card`)
	require.Contains(t, page, "data-service-connections")
	require.NotContains(t, page, "consent-approve-button")

	firstParty := gatewayTemplateData(view, focusedCards(view, focus, cards))
	firstParty.FirstParty = true
	page = renderGatewayConsent(t, firstParty)
	require.Contains(t, page, "Go back to your AI client and try again")
	require.NotContains(t, page, "consent-approve-button")

	for _, initialRecovery := range []bool{true, false} {
		firstParty.FirstParty = initialRecovery
		firstParty.CatalogApprovalPending = true
		page = renderGatewayConsent(t, firstParty)
		require.Contains(t, page, "finish reviewing and approving gateway access before retrying")
		require.NotContains(t, page, "nothing else to approve")
		require.NotContains(t, page, "Go back to your AI client and try again")
	}
}

// A server the identity provider is still being checked for is a sign-in
// server: its page must not claim it needs no sign-in beside the pending
// identity-provider card.
func TestConsentTemplate_GatewayChainPendingServerPage(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	idp := uuid.New()
	card := gatewayTestCard("wiki-client", idp, uuid.NullUUID{})
	card.Chained = true
	card.ChainCheck = chainCheckPending
	cards := []remoteSessionCard{card}
	view := gatewayServersView([]metaMember{gatewayTestMember("wiki", "Wiki", idp, project, "wiki-client")}, cards)
	require.Equal(t, gatewayServerChainPending, view.Servers[0].Status)
	require.True(t, view.Servers[0].NeedsSignIn())

	list := renderGatewayConsent(t, gatewayTemplateData(view, nil))
	require.Contains(t, list, `server=wiki" class="text-muted-foreground interact:text-foreground shrink-0 text-xs" data-gateway-server-page >Connect`)

	focus := view.Servers[0]
	view.Focus = &focus
	page := renderGatewayConsent(t, gatewayTemplateData(view, focusedCards(view, focus, cards)))
	require.Contains(t, page, "Connecting is all Wiki needs")
	require.NotContains(t, page, "needs no sign-in")
}

// A server signing in through several services connects on its own page,
// where each is named; one with a usable connection is managed there.
func TestConsentTemplate_GatewayListLinksServerPages(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	github, linear := uuid.New(), uuid.New()
	projectCard := gatewayTestCard("project-client", github, uuid.NullUUID{UUID: project, Valid: true})
	orgCard := gatewayTestCard("org-client", github, uuid.NullUUID{})
	linearCard := gatewayTestCard("linear-client", linear, uuid.NullUUID{})
	linearCard.Connected = true
	view := gatewayServersView([]metaMember{
		gatewayTestMember("eng.github", "GitHub", github, project, "project-client", "org-client"),
		gatewayTestMember("eng.linear", "Linear", linear, project, "linear-client"),
	}, []remoteSessionCard{projectCard, orgCard, linearCard})
	require.Empty(t, serverBySlug(t, view, "eng.github").ConnectClientID)

	page := renderGatewayConsent(t, gatewayTemplateData(view, nil))
	require.Contains(t, page, `/mcp/gateway/acme/connect?state=state-id&server=eng.github" class="text-muted-foreground interact:text-foreground shrink-0 text-xs" data-gateway-server-page >Connect`)
	require.Contains(t, page, `/mcp/gateway/acme/connect?state=state-id&server=eng.linear" class="text-muted-foreground interact:text-foreground shrink-0 text-xs" data-gateway-server-page >Manage`)
	require.NotContains(t, page, "data-connect-link")
}

// The list renders open or collapsed as the view decides.
func TestConsentTemplate_GatewayListOpenState(t *testing.T) {
	t.Parallel()

	view := gatewayServersView([]metaMember{gatewayTestMember("docs", "Docs", uuid.Nil, uuid.New())}, nil)
	view.ListOpen = true
	require.Contains(t, renderGatewayConsent(t, gatewayTemplateData(view, nil)), `data-state="state-id" open`)
	view.ListOpen = false
	require.NotContains(t, renderGatewayConsent(t, gatewayTemplateData(view, nil)), `data-state="state-id" open`)
}

// A server's status does not depend on the order of its services: a pending
// identity-provider sign-in outranks a lapsed connection either way round.
func TestGatewayServersView_StatusIgnoresServiceOrder(t *testing.T) {
	t.Parallel()

	project := uuid.New()
	idp := uuid.New()
	members := []metaMember{gatewayTestMember("wiki", "Wiki", idp, project, "chained-client", "expired-client")}
	pending := gatewayTestCard("chained-client", idp, uuid.NullUUID{})
	pending.Chained = true
	pending.ChainCheck = chainCheckPending
	expired := gatewayTestCard("expired-client", idp, uuid.NullUUID{UUID: project, Valid: true})
	expired.Expired = true

	require.Equal(t, gatewayServerChainPending, gatewayServersView(members, []remoteSessionCard{pending, expired}).Servers[0].Status)
	require.Equal(t, gatewayServerChainPending, gatewayServersView(members, []remoteSessionCard{expired, pending}).Servers[0].Status)
}

// A server whose sign-in is not set up links to its page, which says what an
// administrator must do; one needing no sign-in has nothing to open.
func TestConsentTemplate_GatewayListLinksNotSetUpServer(t *testing.T) {
	t.Parallel()

	view := gatewayServersView([]metaMember{
		gatewayTestMember("eng.jira", "Jira", uuid.New(), uuid.New()),
		gatewayTestMember("docs", "Docs", uuid.Nil, uuid.New()),
	}, nil)
	page := renderGatewayConsent(t, gatewayTemplateData(view, nil))
	require.Contains(t, page, `server=eng.jira" class="text-muted-foreground interact:text-foreground shrink-0 text-xs" data-gateway-server-page >View`)
	require.NotContains(t, page, "server=docs")
}

func TestConsentTemplateGatewayAuthPickerAndVisibility(t *testing.T) {
	t.Parallel()
	member := gatewayTestMember("source", "Source", uuid.Nil, uuid.New())
	member.serverID = uuid.New()
	view := gatewayServersView([]metaMember{member}, nil)
	view.CanHide = true
	view.Servers[0].Auth = &consentServerAuth{Status: consentAuthChoose, Options: []consentAuthClientOption{
		{ID: uuid.New(), Name: "Personal", Type: authClientTypeRemoteSession, State: consentClientReady},
		{ID: uuid.New(), Name: "Shared", Type: authClientTypeStaticCredential, State: consentClientReady},
	}}
	page := renderGatewayConsent(t, gatewayTemplateData(view, nil))
	require.Contains(t, page, `id="gateway-auth-form"`)
	require.Contains(t, page, `name="auth_client.source" form="gateway-auth-form"`)
	require.Contains(t, page, `aria-label="Sign in to Source as"`)
	require.Contains(t, page, `value="hide_server"`)
	require.Contains(t, page, `name="server_id" value="`+member.serverID.String()+`"`)
}

// A card an administrator must fix warns like an address card; a card that waiting fixes stays muted.
func TestConsentTemplate_AdminFixedCardWarns(t *testing.T) {
	t.Parallel()

	view := gatewayServersView([]metaMember{
		gatewayTestMember("tunnel", "Tunnel", uuid.New(), uuid.New()),
		gatewayTestMember("busy", "Busy", uuid.New(), uuid.New()),
	}, nil)
	view.applyOutcomes([]consentMemberOutcome{
		{Slug: "tunnel", Name: "Tunnel", Status: gatewayServerUnavailable, cause: mcpconnectionattempts.CodeTunnelUnavailable},
		{Slug: "busy", Name: "Busy", Status: gatewayServerUnavailable, cause: mcpconnectionattempts.CodeProviderServerError},
	})
	page := renderGatewayConsent(t, gatewayTemplateData(view, nil))

	statusOf := func(slug string) (class, label string) {
		row := regexp.MustCompile(`(?s)data-gateway-server="` + regexp.QuoteMeta(slug) + `".*?<span\s+class="([^"]*)"\s+data-gateway-server-status="[^"]*"\s*>([^<]*)</span`).FindStringSubmatch(page)
		require.NotNil(t, row, slug)
		return row[1], strings.TrimSpace(html.UnescapeString(row[2]))
	}
	class, label := statusOf("tunnel")
	require.Equal(t, "text-xs text-default-warning", class)
	require.Equal(t, "Can't connect · Its private network tunnel is down. Ask your administrator.", label)
	class, label = statusOf("busy")
	require.Equal(t, "text-xs text-muted-foreground", class)
	require.Equal(t, "Unavailable · The server had an error. Try again shortly.", label)
	for _, server := range view.Servers {
		require.False(t, server.NeedsAttention(), "%s: styling changes no controls", server.Slug)
	}
}

// Each service card stacks its buttons under its text on narrow screens and centres them beside it on wider ones.
func TestConsentTemplate_ServiceCardStacksOnNarrowScreens(t *testing.T) {
	t.Parallel()

	cards := []remoteSessionCard{
		{ClientID: "connected", IssuerDisplay: "GitHub", Connected: true, CanRefresh: true},
		{ClientID: "not-connected", IssuerDisplay: "Linear"},
		{ClientID: "refused", IssuerDisplay: "Google", Chained: true, ChainCheck: chainCheckRejected, ChainMessage: "A long refusal that wraps onto several lines of the card."},
	}
	page := renderGatewayConsent(t, gatewayTemplateData(nil, cards))

	for _, card := range cards {
		// Only this card's markup, up to the next card or the end of the list.
		start := strings.Index(page, `data-remote-client="`+card.ClientID+`"`)
		require.GreaterOrEqual(t, start, 0, card.ClientID)
		segment := page[start:]
		if end := strings.Index(segment[1:], "data-remote-client="); end >= 0 {
			segment = segment[:end+1]
		}
		require.Regexp(t, `^data-remote-client="`+card.ClientID+`"[^>]*> <div class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between sm:has-\[details\[open\]\]:items-start" data-card-row>`, segment, card.ClientID)
		require.Regexp(t, `<form method="POST" action="[^"]*/remote-session" class="flex shrink-0 flex-wrap items-center justify-start gap-1.5 sm:justify-end"`, segment, card.ClientID)
		require.Contains(t, segment, `name="client_id" value="`+card.ClientID+`"`, card.ClientID)
	}
}
