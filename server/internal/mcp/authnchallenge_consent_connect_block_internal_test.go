package mcp

import (
	"bytes"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
)

func blockOption(registration uuid.UUID, state consentAuthClientState, gapReason string) consentAuthClientOption {
	return consentAuthClientOption{ID: uuid.New(), Name: "Client", Type: authz.AuthClientTypeRemoteSession, State: state, ConnectClientID: "", Selected: false, registrationID: uuid.NullUUID{UUID: registration, Valid: true}, unavailable: false, gapReason: gapReason}
}

func TestConnectBlock(t *testing.T) {
	t.Parallel()

	adminBlock := connectBlocked{blocked: true, Why: connectBlockAdmin, Status: "Can't connect", Reason: "This service's sign-in isn't set up yet."}

	registration := uuid.New()
	other := uuid.New()
	notConnected := remoteSessionCard{ClientID: registration.String(), IssuerDisplay: "Service"}
	expired := remoteSessionCard{ClientID: registration.String(), IssuerDisplay: "Service", Expired: true}
	refused := openConsentAccess
	refused.access = consentAccessRefused
	denied := &consentServerAuth{ServerID: uuid.New(), Status: consentAuthNoAccess, Options: nil, deniedRegistrations: map[uuid.UUID]bool{registration: true}}
	choose := func(options ...consentAuthClientOption) *consentServerAuth {
		return &consentServerAuth{ServerID: uuid.New(), Status: consentAuthChoose, Options: options, deniedRegistrations: nil}
	}

	for _, tc := range []struct {
		name   string
		card   remoteSessionCard
		auth   *consentServerAuth
		access consentAccessDecision
		want   connectBlocked
	}{
		{name: "D1 refused", card: notConnected, access: refused, want: connectBlocked{blocked: true, Why: connectBlockNoAccess}},
		{name: "D1 blocked", card: notConnected, access: consentAccessDecision{access: consentAccessBlocked}, want: connectBlocked{blocked: true, Why: connectBlockNoAccess}},
		// Approving for an agent stays open; the person's own sign-in would be refused.
		{name: "D1 agent only", card: notConnected, access: consentAccessDecision{access: consentAccessAgentOnly}, want: connectBlocked{blocked: true, Why: connectBlockNoAccess}},
		{name: "D1 agents unknown", card: notConnected, access: consentAccessDecision{access: consentAccessAgentsUnknown}, want: connectBlocked{blocked: true, Why: connectBlockNoAccess}},
		{name: "D2 only denied offers", card: notConnected, auth: denied, access: openConsentAccess, want: connectBlocked{blocked: true, Why: connectBlockNoAccess}},
		{name: "D3 sign-in address", card: remoteSessionCard{ClientID: registration.String(), Connected: true, Rejected: true, SignInAddress: true, signInAddressFailure: guardian.AddressNotAllowed}, access: openConsentAccess, want: connectBlocked{blocked: true}},
		{name: "D5 admin gap", card: notConnected, auth: choose(blockOption(registration, consentClientSetup, authClientReasonClientDisabled)), access: openConsentAccess, want: adminBlock},
		{name: "D5 setup incomplete", card: notConnected, auth: &consentServerAuth{Status: consentAuthSetupIncomplete}, access: openConsentAccess, want: adminBlock},
		{name: "D6 no browser sign-in", card: remoteSessionCard{ClientID: registration.String(), cannotStartSignIn: true}, access: openConsentAccess, want: adminBlock},
		{name: "D6 gateway servers at two resources share the service", card: remoteSessionCard{ClientID: registration.String(), signsInToTwoResources: true}, access: openConsentAccess, want: adminBlock},
		{name: "D1 wins over later conditions", card: remoteSessionCard{ClientID: registration.String(), cannotStartSignIn: true}, access: refused, want: connectBlocked{blocked: true, Why: connectBlockNoAccess}},

		// Nobody who can connect today is blocked.
		{name: "open", card: notConnected, access: openConsentAccess},
		{name: "expired", card: expired, access: openConsentAccess},

		{name: "access unknown", card: notConnected, access: consentAccessDecision{access: consentAccessUnknown}},

		{name: "provider outage", card: remoteSessionCard{ClientID: registration.String(), Connected: true, Unavailable: true}, access: openConsentAccess},
		{name: "refused by the service", card: remoteSessionCard{ClientID: registration.String(), Connected: true, Rejected: true}, access: openConsentAccess},
		{name: "denied with another usable offer", card: notConnected, auth: &consentServerAuth{Status: consentAuthChoose, Options: []consentAuthClientOption{blockOption(registration, consentClientConnect, "")}, deniedRegistrations: map[uuid.UUID]bool{registration: true}}, access: openConsentAccess},
		{name: "denied offer for another registration", card: notConnected, auth: &consentServerAuth{Status: consentAuthNoAccess, deniedRegistrations: map[uuid.UUID]bool{other: true}}, access: openConsentAccess},
		{name: "admin gap with another usable offer", card: notConnected, auth: choose(blockOption(registration, consentClientSetup, authClientReasonClientDisabled), blockOption(registration, consentClientConnect, "")), access: openConsentAccess},
		{name: "ambiguous choice", card: notConnected, auth: choose(blockOption(registration, consentClientSetup, authClientReasonAmbiguous)), access: openConsentAccess},
		{name: "missing choice", card: notConnected, auth: choose(blockOption(registration, consentClientSetup, authClientReasonMissingChoice)), access: openConsentAccess},
		{name: "unmapped choice", card: notConnected, auth: choose(blockOption(registration, consentClientSetup, authClientReasonUnmapped)), access: openConsentAccess},
		{name: "stale no-auth choice", card: notConnected, auth: choose(blockOption(registration, consentClientSetup, authClientReasonNoAuthStale)), access: openConsentAccess},
		{name: "no offer for this registration", card: notConnected, auth: choose(blockOption(other, consentClientSetup, authClientReasonClientDisabled)), access: openConsentAccess},
		{name: "no auth needed", card: notConnected, auth: &consentServerAuth{Status: consentAuthNoAuth}, access: openConsentAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, connectBlock(tc.card, tc.auth, tc.access))
		})
	}
}

// Only a card offering Connect gets a block, so a connected card shows no reason line.
func TestSetConnectBlocksOnlyWhereConnectIsOffered(t *testing.T) {
	t.Parallel()
	cards := []remoteSessionCard{
		{ClientID: uuid.NewString(), Connected: true, cannotStartSignIn: true},
		{ClientID: uuid.NewString(), cannotStartSignIn: true},
	}
	setConnectBlocks(cards, nil, openConsentAccess)
	require.False(t, cards[0].ConnectBlock.Blocked())
	require.True(t, cards[1].ConnectBlock.Blocked())
}

func renderConsentCards(t *testing.T, cards ...remoteSessionCard) string {
	t.Helper()
	var page bytes.Buffer
	require.NoError(t, consentTemplate.Execute(&page, consentTemplateData{
		ClientName: "Client", MCPSlug: "example", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf",
		RemoteSessionCards: cards,
	}))
	return normalizeWhitespace(strings.ReplaceAll(page.String(), "&#39;", "'"))
}

func TestConsentTemplateDisablesBlockedConnectWithAVisibleReason(t *testing.T) {
	t.Parallel()
	card := remoteSessionCard{ClientID: "client", IssuerDisplay: "Service", Expired: true}
	card.ConnectBlock = connectBlock(card, nil, consentAccessDecision{access: consentAccessRefused})

	html := renderConsentCards(t, card)

	require.Contains(t, html, `data-connect-link disabled aria-describedby="connect-block-client"`)
	require.Contains(t, html, `<span id="connect-block-client" class="text-xs text-muted-foreground" data-connect-block >You don't have access to this server.</span >`)
	require.Contains(t, html, "Reconnect")
}

func TestConsentTemplateAdminBlock(t *testing.T) {
	t.Parallel()
	card := remoteSessionCard{ClientID: "client", IssuerDisplay: "Service", Expired: true, cannotStartSignIn: true}
	card.ConnectBlock = connectBlock(card, nil, openConsentAccess)

	html := renderConsentCards(t, card)

	require.Contains(t, html, `disabled aria-describedby="connect-block-client"`)
	// The expired connection's history stays; the setup that stops a new one follows.
	require.Contains(t, html, `<span class="text-xs text-default-warning">Expired</span>`)
	require.NotContains(t, html, "data-connect-block-status")
	require.Contains(t, html, "This service's sign-in isn't set up yet.")
	require.Contains(t, html, "Ask your administrator.")
}

// A blocked chained card disables its own-account fallback, not the company sign-in, which the block doesn't stop.
func TestConsentTemplateBlockedChainedCardKeepsCompanySignIn(t *testing.T) {
	t.Parallel()
	card := remoteSessionCard{ClientID: "client", IssuerDisplay: "Service", Chained: true, ChainCheck: chainCheckRejected}
	card.ConnectBlock = connectBlock(card, nil, consentAccessDecision{access: consentAccessRefused})

	html := renderConsentCards(t, card)

	require.Equal(t, 1, strings.Count(html, `disabled aria-describedby="connect-block-client"`))
	require.Contains(t, html, `data-connect-fallback disabled aria-describedby="connect-block-client"`)
	require.Regexp(t, `value="switch_account" class="[^"]*" data-switch-account hidden >`, html)
}

// A broken sign-in address already says on its status line that an administrator must fix it.
func TestConsentTemplateSignInAddressShowsNoConnect(t *testing.T) {
	t.Parallel()
	card := remoteSessionCard{ClientID: "client", IssuerDisplay: "Service", Connected: true, Rejected: true, SignInAddress: true, signInAddressFailure: guardian.AddressNotAllowed}
	require.True(t, card.OffersConnect())
	card.ConnectBlock = connectBlock(card, nil, openConsentAccess)

	html := renderConsentCards(t, card)

	require.NotContains(t, html, `value="connect"`)
	require.NotContains(t, html, "data-connect-block")
}

func TestConsentTemplateKeepsConnectEnabledWhenItCanWork(t *testing.T) {
	t.Parallel()
	for name, card := range map[string]remoteSessionCard{
		"not connected":   {ClientID: "client", IssuerDisplay: "Service"},
		"expired":         {ClientID: "client", IssuerDisplay: "Service", Expired: true},
		"provider outage": {ClientID: "client", IssuerDisplay: "Service", Connected: true, Unavailable: true},
		"refused":         {ClientID: "client", IssuerDisplay: "Service", Connected: true, Rejected: true, ValidationReason: "Refused"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cards := []remoteSessionCard{card}
			setConnectBlocks(cards, nil, openConsentAccess)

			html := renderConsentCards(t, cards...)

			require.Contains(t, html, `value="connect"`)
			require.NotContains(t, html, "disabled aria-describedby")
			require.NotContains(t, html, "data-connect-block")
		})
	}
}

func TestConsentTemplateOutageKeepsReconnectEnabled(t *testing.T) {
	t.Parallel()
	cards := []remoteSessionCard{{ClientID: "client", IssuerDisplay: "Service", Connected: true, Unavailable: true}}
	setConnectBlocks(cards, nil, openConsentAccess)

	html := renderConsentCards(t, cards...)

	require.Contains(t, html, "Unavailable · try again shortly")
	require.Contains(t, html, `data-connect-link > Reconnect`)
}

func renderGatewayRows(t *testing.T, view *gatewayConsentView) string {
	t.Helper()
	var page bytes.Buffer
	require.NoError(t, consentTemplate.Execute(&page, consentTemplateData{
		ClientName: "Client", MCPSlug: "gateway", MCPRouteBase: mcproute.MCP, State: "state", CSRFToken: "csrf", FirstParty: true,
		Gateway: view,
	}))
	return normalizeWhitespace(strings.ReplaceAll(page.String(), "&#39;", "'"))
}

func TestGatewayRowsDisableOnlyTheRowsThatCantConnect(t *testing.T) {
	t.Parallel()
	allowedID, deniedID := uuid.New(), uuid.New()
	allowed := metaMember{slug: "allowed", name: "Allowed", serverID: uuid.New(), backend: metaMemberBackendProxied}
	refused := metaMember{slug: "refused", name: "Refused", serverID: uuid.New(), backend: metaMemberBackendProxied}
	view := &gatewayConsentView{
		Servers: []gatewayServer{
			{Slug: "allowed", Name: "Allowed", Status: gatewayServerNotConnected, ConnectClientID: allowedID.String(), cardIDs: []string{allowedID.String()}},
			{Slug: "refused", Name: "Refused", Status: gatewayServerNotConnected, ConnectClientID: deniedID.String(), cardIDs: []string{deniedID.String()}},
		},
		members:  []metaMember{allowed, refused},
		cards:    []remoteSessionCard{{ClientID: allowedID.String()}, {ClientID: deniedID.String()}},
		ListOpen: true,
	}
	view.setConnectBlocks(map[uuid.UUID]*consentServerAuth{
		allowed.serverID: {Status: consentAuthChoose, Options: []consentAuthClientOption{blockOption(allowedID, consentClientConnect, "")}},
		refused.serverID: {Status: consentAuthNoAccess, deniedRegistrations: map[uuid.UUID]bool{deniedID: true}},
	})

	html := renderGatewayRows(t, view)

	require.Contains(t, html, `<span id="connect-block-refused" class="text-xs text-muted-foreground" data-connect-block >You don't have access to this server.</span>`)
	require.Contains(t, html, `data-connect-link disabled aria-describedby="connect-block-refused"`)
	require.Equal(t, 1, strings.Count(html, "disabled aria-describedby"), "the allowed row keeps its Connect")
	require.Equal(t, 2, strings.Count(html, `value="connect"`))
}

func TestGatewayAmbiguousChoiceAsksToChoose(t *testing.T) {
	t.Parallel()
	registration := uuid.New()
	member := metaMember{slug: "pick", name: "Pick", serverID: uuid.New(), backend: metaMemberBackendProxied}
	for _, tc := range []struct {
		name   string
		state  consentAuthClientState
		choose bool
	}{
		{name: "two usable offers", state: consentClientReady, choose: true},
		// Offers that need connecting first can't be picked; the row keeps its Connect.
		{name: "two offers to connect first", state: consentClientConnect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			view := &gatewayConsentView{
				Servers: []gatewayServer{{Slug: "pick", Name: "Pick", Status: gatewayServerNotConnected, cardIDs: []string{registration.String()}}},
				members: []metaMember{member},
				cards:   []remoteSessionCard{{ClientID: registration.String()}},
				auth:    map[uuid.UUID]*consentServerAuth{member.serverID: {Status: consentAuthChoose, Options: []consentAuthClientOption{blockOption(registration, tc.state, ""), blockOption(registration, tc.state, "")}}},
			}
			view.applyOutcomes([]consentMemberOutcome{{Slug: "pick", Status: gatewayServerNotConnected}})

			html := renderGatewayRows(t, view)

			if tc.choose {
				require.Contains(t, html, ">Choose how to sign in</span")
				require.NotContains(t, html, `value="connect"`, "the row's picker is the action")
				return
			}
			require.NotContains(t, html, "Choose how to sign in")
			require.Contains(t, html, `value="connect"`)
		})
	}
}

// Only a service two rows sign in through can be ambiguous at login, so a page where each service
// serves one row reads nothing more.
func TestSharedConnectCardsNeedTwoRows(t *testing.T) {
	t.Parallel()
	view := &gatewayConsentView{
		Servers: []gatewayServer{{Slug: "a", cardIDs: []string{"one", "both"}}, {Slug: "b", cardIDs: []string{"both", "connected"}}, {Slug: "c", cardIDs: []string{"connected"}}},
		cards:   []remoteSessionCard{{ClientID: "one"}, {ClientID: "both"}, {ClientID: "connected", Connected: true}},
	}
	require.Equal(t, []int{1}, view.sharedConnectCards(), "only the not-connected service two rows share")

	view.Servers = view.Servers[:1]
	require.Empty(t, view.sharedConnectCards(), "a single row never pays for the check")
}
