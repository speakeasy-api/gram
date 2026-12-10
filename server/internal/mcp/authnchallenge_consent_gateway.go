// Gateway consent: a gateway signs a person in to every server it fronts, so
// its consent page approves the gateway alone and lists the servers behind a
// disclosure. Each server has its own connect page, reached from that list or
// from a tool call that needed the person's sign-in, where they sign in to the
// services that one server uses. Connecting is all a server needs: there is
// nothing to approve on its page.

package mcp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/hiddenmcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// gatewayListOpenLimit is the most servers a gateway's page lists open by
// default; a longer list starts collapsed behind its summary.
const gatewayListOpenLimit = 5

// maxFocusServerLength bounds a gateway server named in a connect URL or
// card form. Server slugs, qualified by their project on an organization
// gateway, are far shorter.
const maxFocusServerLength = 256

// gatewayServerStatus is one server's readiness on the gateway consent page.
type gatewayServerStatus string

const (
	// gatewayServerUnavailable is a server that did not complete discovery.
	gatewayServerUnavailable gatewayServerStatus = "unavailable"
	// gatewayServerNoAccess is a server the subject cannot access.
	gatewayServerNoAccess gatewayServerStatus = "no_access"
	// gatewayServerNoSignIn is a server whose upstream needs no per-person
	// sign-in, so it works as soon as the gateway is authorized.
	gatewayServerNoSignIn gatewayServerStatus = "no_sign_in"
	// gatewayServerConnected is a server with a usable connection.
	gatewayServerConnected gatewayServerStatus = "connected"
	// gatewayServerChained is a server the person's identity provider signs
	// them in to, without a sign-in of their own, once that exchange is
	// known to work.
	gatewayServerChained gatewayServerStatus = "chained"
	// gatewayServerChainPending is a server the identity provider is set up
	// to sign the person in to, before the exchange is known to work.
	gatewayServerChainPending gatewayServerStatus = "chain_pending"
	// gatewayServerReconnect is a server whose connection must be redone.
	gatewayServerReconnect gatewayServerStatus = "reconnect"
	// gatewayServerNotConnected is a server the person has not connected.
	gatewayServerNotConnected gatewayServerStatus = "not_connected"
	// gatewayServerNotSetUp is a server whose upstream signs people in, but
	// through no service linked to this gateway's sign-in, so nobody can
	// connect it until an administrator links one.
	gatewayServerNotSetUp gatewayServerStatus = "not_set_up"
)

// gatewayServer is one server listed on a gateway's consent page.
type gatewayServer struct {
	// Slug addresses the server's connect page and is what tool calls name.
	Slug string
	// Name is the server's display name, falling back to its slug.
	Name   string
	Status gatewayServerStatus
	// ConnectClientID is the one service the gateway's list connects in
	// place, set when the server signs in through exactly one service and
	// needs connecting. A server with several services connects on its own
	// page instead, where each is named.
	ConnectClientID string
	// ServerID is the member's mcp_servers id, which Hide and Show post.
	ServerID string
	// Hidden marks a server the person hid: listed last and left out of
	// their tools.
	Hidden bool
	// cardIDs are the services the server signs in through.
	cardIDs []string
	// card is the one service's card when the server signs in through exactly one.
	card *remoteSessionCard

	// providerOutage marks a service of this server a provider outage stopped, which reconnecting may repair.
	providerOutage bool

	// connectionDown marks a service of this server any recorded outage stopped.
	connectionDown bool

	// address is an address Speakeasy did not dial that stopped this server.
	address guardian.AddressFailure

	// signInAddress says that address is its sign-in provider's, not the server's own.
	signInAddress bool

	// cause is the listing failure's code; upstreamHost names the upstream only when it failed.
	cause        mcpconnectionattempts.Code
	upstreamHost string

	// Auth is the server's outbound credential choice, where typed auth
	// client resolution is enforced.
	Auth *consentServerAuth
}

// Ready reports whether the server works without any further action.
func (g gatewayServer) Ready() bool {
	switch g.Status {
	case gatewayServerNoSignIn, gatewayServerConnected, gatewayServerChained:
		return true
	case gatewayServerChainPending, gatewayServerReconnect, gatewayServerNotConnected, gatewayServerNotSetUp, gatewayServerUnavailable, gatewayServerNoAccess:
		return false
	}
	return false
}

// StatusLabel is the server's status line.
func (g gatewayServer) StatusLabel() string {
	switch g.Status {
	case gatewayServerUnavailable:
		if g.address == guardian.AddressFine {
			return unavailableLabel(g.cause)
		}
		return g.address.CardStatus(g.addressOwner())
	case gatewayServerNoAccess:
		return "No access"
	case gatewayServerNoSignIn:
		return "Ready · no sign-in needed"
	case gatewayServerConnected:
		return "Connected"
	case gatewayServerChained:
		return "Connected through your identity provider"
	case gatewayServerChainPending:
		return "Managed by your identity provider"
	case gatewayServerReconnect:
		label, _ := g.reconnectState()
		return label
	case gatewayServerNotConnected:
		return "Not connected"
	case gatewayServerNotSetUp:
		return "Sign-in not set up"
	}
	return ""
}

// statusCard is the row's one card when that card set the row's status, nil otherwise.
func (g gatewayServer) statusCard() *remoteSessionCard {
	if g.card == nil || cardStatus(*g.card) != g.Status {
		return nil
	}
	return g.card
}

// Reason is the sentence under the status of a row that signs in through one
// service: its card's reason. A row with several services links to its page,
// which names each.
func (g gatewayServer) Reason() string {
	switch g.Status {
	case gatewayServerReconnect:
		_, reason := g.reconnectState()
		return reason
	case gatewayServerNotConnected:
		if card := g.statusCard(); card != nil {
			return card.Reason
		}
	case gatewayServerUnavailable, gatewayServerNoAccess, gatewayServerNoSignIn, gatewayServerConnected, gatewayServerChained, gatewayServerChainPending, gatewayServerNotSetUp:
	}
	return ""
}

// reconnectState is a reconnect row's status word and sentence, decided
// together so the sentence always explains the word.
func (g gatewayServer) reconnectState() (string, string) {
	const none = ""
	card := g.statusCard()
	switch {
	case card == nil:
		return "Needs reconnecting", none
	case card.Expired:
		return "Expired", card.Reason
	case card.Unroutable:
		return "Needs reconnecting", card.Reason
	case card.Rejected:
		// Which server the probe asked is not recorded, so no server is named.
		return "Refused", none
	case card.Inactive:
		return "Needs reconnecting", card.IssuerDisplay + " says this connection is no longer active."
	}
	return "Needs reconnecting", none
}

// unavailableGenericLabel is the card for a cause it does not name.
const unavailableGenericLabel = "Unavailable · try again shortly, or ask your administrator"

// unavailableCard is what a card says is wrong with a server, then what to do.
type unavailableCard struct {
	problem string
	action  string
}

// waitAction is what to do when the cause is the service's and waiting helps.
const waitAction = "Try again shortly."

// adminAction is what to do when an administrator must fix the cause.
const adminAction = "Ask your administrator."

// unavailableCauses is each named cause's card; who fixes it picks the status word.
var unavailableCauses = map[mcpconnectionattempts.Code]unavailableCard{
	mcpconnectionattempts.CodeProviderRateLimited:      {problem: "The server is busy.", action: waitAction},
	mcpconnectionattempts.CodeProviderServerError:      {problem: "The server had an error.", action: waitAction},
	mcpconnectionattempts.CodeProviderUnreachable:      {problem: "The server isn't responding.", action: waitAction},
	mcpconnectionattempts.CodeRemoteSessionUnavailable: {problem: "Its sign-in service isn't working right now.", action: waitAction},
	mcpconnectionattempts.CodeSharedCredentialRejected: {problem: "Its saved sign-in was rejected.", action: adminAction},
	mcpconnectionattempts.CodeStaticKeyRejected:        {problem: "Its saved sign-in was rejected.", action: adminAction},
	mcpconnectionattempts.CodeCredentialMisconfigured:  {problem: "Its sign-in isn't set up correctly.", action: adminAction},
	mcpconnectionattempts.CodeTunnelUnavailable:        {problem: "Its private network tunnel is down.", action: adminAction},
}

// unavailableLabel says why a member did not list its tools and what to do.
func unavailableLabel(cause mcpconnectionattempts.Code) string {
	card, named := unavailableCauses[cause]
	if adminFixesCause(cause) {
		return "Can't connect · " + card.problem + " " + card.action
	}
	if meaning, known := mcpconnectionattempts.MeaningOf(cause.String()); named && known && meaning.WhoFixes == mcpconnectionattempts.WhoProvider {
		return "Unavailable · " + card.problem + " " + card.action
	}
	return unavailableGenericLabel
}

// adminFixesCause reports a named cause whose card asks the administrator.
func adminFixesCause(cause mcpconnectionattempts.Code) bool {
	_, named := unavailableCauses[cause]
	meaning, known := mcpconnectionattempts.MeaningOf(cause.String())
	return named && known && meaning.WhoFixes == mcpconnectionattempts.WhoAdmin
}

// NeedsAttention reports whether the status line should warn.
func (g gatewayServer) NeedsAttention() bool {
	return g.Status == gatewayServerReconnect || g.Status == gatewayServerNotSetUp || g.reconnectsOutage() || g.AddressNotice() != ""
}

// StatusWarns styles the status line as a warning; it changes no controls.
func (g gatewayServer) StatusWarns() bool {
	return g.NeedsAttention() || (g.Status == gatewayServerUnavailable && g.address == guardian.AddressFine && adminFixesCause(g.cause))
}

// addressOwner is whose address stopped this server.
func (g gatewayServer) addressOwner() guardian.AddressOwner {
	if g.signInAddress {
		return guardian.SignInAddress
	}
	return guardian.OwnAddress
}

// AddressNotice says this server's setup stops it and an administrator must fix it, empty otherwise.
func (g gatewayServer) AddressNotice() string {
	if g.Status != gatewayServerUnavailable || g.address == guardian.AddressFine {
		return ""
	}
	return g.address.FooterNotice(g.Name, g.addressOwner())
}

// ConnectionUnavailable reports a server a recorded outage stopped; its page keeps Refresh in reach.
func (g gatewayServer) ConnectionUnavailable() bool {
	return g.Status == gatewayServerUnavailable && g.connectionDown
}

// reconnectsOutage reports an unavailable server whose connection a person can try replacing.
func (g gatewayServer) reconnectsOutage() bool {
	return g.Status == gatewayServerUnavailable && g.providerOutage
}

// NeedsSignIn reports whether the server signs in through a service the
// person can connect.
func (g gatewayServer) NeedsSignIn() bool {
	return len(g.cardIDs) > 0 && (g.Status == gatewayServerNotConnected || g.Status == gatewayServerReconnect || g.Status == gatewayServerConnected || g.Status == gatewayServerChained || g.Status == gatewayServerChainPending)
}

// NotSetUp reports whether no service the person can connect signs in to
// the server.
func (g gatewayServer) NotSetUp() bool {
	return g.Status == gatewayServerNotSetUp
}

// HostedSetupNotice distinguishes a missing hosted placement from a proxied setup issue.
func (g gatewayServer) HostedSetupNotice() string {
	if g.NotSetUp() && g.cause == mcpconnectionattempts.CodeUpstreamSignInNotSetUp {
		return hostedSetupNotice
	}
	return ""
}

// gatewayConsentView is what a gateway's consent page renders in place of
// the flat list of services.
type gatewayConsentView struct {
	members []metaMember
	cards   []remoteSessionCard
	// auth is each proxied member's credential choice, by server, where
	// typed auth client resolution is enforced.
	auth map[uuid.UUID]*consentServerAuth
	// Servers are the servers the person can reach through the gateway,
	// those needing action first.
	Servers    []gatewayServer
	ReadyCount int

	// ListOpen lists the servers open by default: a short list, or a
	// first-party page, which has nothing else on it.
	ListOpen bool

	// Focus is the server whose connect page is rendered, nil on the
	// gateway's own page.
	Focus *gatewayServer

	// FocusUnavailable marks a connect page requested for a server the
	// person cannot reach, which renders the gateway's own page instead.
	FocusUnavailable bool

	// CanHide offers Hide and Show, which only a signed-in person has.
	CanHide bool

	// focusAuth is the focused server's credential choice.
	focusAuth *consentServerAuth
	// blocks are the rows, by slug, whose Connect can't work for this person.
	blocks map[string]connectBlocked
	// chooseSignIn are the rows, by slug, the person fixes by choosing how to sign in.
	chooseSignIn map[string]bool
}

// gatewayServerRow is a server with the page's form fields, shared by both lists.
type gatewayServerRow struct {
	gatewayServer
	ConsentPath string
	State       string
	CSRFToken   string
	CanHide     bool
	// ConnectBlock is why the row's Connect can't work for this person, when it can't.
	ConnectBlock connectBlocked
	// ChooseSignIn is a row the person fixes by choosing how to sign in.
	ChooseSignIn bool
}

// StatusLabel is the row's status line.
func (r gatewayServerRow) StatusLabel() string {
	if r.ChooseSignIn {
		return "Choose how to sign in"
	}
	return r.gatewayServer.StatusLabel()
}

// VisibleGatewayRows are the rows of the servers the person has not hidden.
func (d consentTemplateData) VisibleGatewayRows() []gatewayServerRow {
	return d.gatewayRows(d.Gateway.VisibleServers())
}

// HiddenGatewayRows are the rows of the servers the person hid.
func (d consentTemplateData) HiddenGatewayRows() []gatewayServerRow {
	return d.gatewayRows(d.Gateway.HiddenServers())
}

func (d consentTemplateData) gatewayRows(servers []gatewayServer) []gatewayServerRow {
	rows := make([]gatewayServerRow, 0, len(servers))
	for _, server := range servers {
		rows = append(rows, gatewayServerRow{gatewayServer: server, ConsentPath: d.ConsentPath(), State: d.State, CSRFToken: d.CSRFToken, CanHide: d.Gateway.CanHide, ConnectBlock: d.Gateway.blocks[server.Slug], ChooseSignIn: d.Gateway.chooseSignIn[server.Slug]})
	}
	return rows
}

func (v *gatewayConsentView) onlyIncompleteHostedMembers() bool {
	return len(v.members) == 0 && slices.ContainsFunc(v.Servers, func(server gatewayServer) bool {
		return !server.Hidden && server.HostedSetupNotice() != ""
	})
}

// VisibleServers are the servers the person has not hidden.
func (v *gatewayConsentView) VisibleServers() []gatewayServer {
	return slices.DeleteFunc(slices.Clone(v.Servers), func(g gatewayServer) bool { return g.Hidden })
}

// HiddenServers are the servers the person hid.
func (v *gatewayConsentView) HiddenServers() []gatewayServer {
	return slices.DeleteFunc(slices.Clone(v.Servers), func(g gatewayServer) bool { return !g.Hidden })
}

// markHidden flags the servers the person hid, which sort last.
func (v *gatewayConsentView) markHidden(hidden map[uuid.UUID]bool) {
	if len(hidden) == 0 {
		return
	}
	for i := range v.Servers {
		id, err := uuid.Parse(v.Servers[i].ServerID)
		v.Servers[i].Hidden = err == nil && hidden[id]
	}
	v.recount()
	sortGatewayServers(v.Servers)
}

// recount sets ReadyCount to the ready servers the person has not hidden.
func (v *gatewayConsentView) recount() {
	v.ReadyCount = 0
	for _, server := range v.Servers {
		if server.Ready() && !server.Hidden {
			v.ReadyCount++
		}
	}
}

// AnyReady reports whether any server works, hidden ones included, so hiding
// never blocks approval.
func (v *gatewayConsentView) AnyReady() bool {
	return slices.ContainsFunc(v.Servers, gatewayServer.Ready)
}

func sortGatewayServers(servers []gatewayServer) {
	slices.SortStableFunc(servers, func(a, b gatewayServer) int {
		return cmp.Or(compareBool(a.Hidden, b.Hidden), cmp.Compare(statusOrder(a.Status), statusOrder(b.Status)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Slug, b.Slug))
	})
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// gatewayConsent builds the gateway consent view for the challenge's
// subject. focus names the server whose connect page is requested, empty for
// the gateway's own page. It returns the cards the page renders: those of the
// focused server, or none on the gateway's own page, which lists servers
// instead. members, when set, are the subject's members already resolved. postedServer is the server
// the page's Connect forms post, or the connect being checked posted, which the login selects by.
func (s *Service) gatewayConsent(
	ctx context.Context,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	cards []remoteSessionCard,
	focus string,
	members []metaMember,
	postedServer string,
) (*gatewayConsentView, []remoteSessionCard, error) {
	if members == nil || challengeState.CodeReconnect != nil {
		var err error
		if members, err = s.consentSubjectMembers(context.WithValue(ctx, hostedConsentPresentationKey{}, true), endpoint, challengeState); err != nil {
			return nil, nil, err
		}
	}
	if err := s.markUnreachableHostedConsentPlacements(ctx, endpoint.OrganizationID, members); err != nil {
		return nil, nil, fmt.Errorf("read hosted gateway consent registrations: %w", err)
	}
	cards = slices.Clone(cards)
	view := gatewayServersView(members, cards)
	s.markCardsSigningInToTwoResources(ctx, endpoint, challengeState, view, postedServer)
	// Rendering may name an admitted server with incomplete setup. It must
	// not become a candidate for the tool inventory or an approval.
	view.members = slices.DeleteFunc(slices.Clone(members), func(member metaMember) bool {
		return errors.Is(member.upstreamUnavailable, errHostedConsentSetupIncomplete)
	})
	if challengeState.Subject != nil && challengeState.Subject.Kind == urn.SessionSubjectKindUser {
		view.CanHide = true
		hidden, herr := hiddenmcpservers.HiddenServerIDs(ctx, s.db, endpoint.OrganizationID, challengeState.Subject.ID)
		if herr != nil {
			endpoint.LogWith(s.logger).WarnContext(ctx, "load hidden gateway servers", attr.SlogError(herr))
		}
		view.markHidden(hidden)
	}
	view.ListOpen = challengeState.FirstParty || len(view.VisibleServers()) <= gatewayListOpenLimit
	for i := range view.Servers {
		if focus != "" && view.Servers[i].Slug == focus {
			focused := view.Servers[i]
			view.Focus = &focused
		}
	}
	auth, err := s.gatewayConnectAuth(ctx, endpoint, challengeState, view, cards)
	if err != nil {
		// Unknown choices block nothing; the connect action still checks them.
		endpoint.LogWith(s.logger).WarnContext(ctx, "read gateway credential choices", attr.SlogError(err))
	}
	view.setConnectBlocks(auth)
	if focus == "" {
		return view, nil, nil
	}
	if view.Focus == nil {
		view.FocusUnavailable = true
		return view, nil, nil
	}
	if member, ok := view.member(view.Focus.Slug); ok {
		view.focusAuth = auth[member.serverID]
	}
	return view, focusedCards(view, *view.Focus, cards), nil
}

// sharedConnectCards are the cards offering Connect that two or more rows sign in through. Only these can
// be ambiguous at login, which lists the same members, so a page with no shared card reads nothing more.
func (v *gatewayConsentView) sharedConnectCards() []int {
	var shared []int
	for i, card := range v.cards {
		if !card.OffersConnect() {
			continue
		}
		rows := 0
		for _, server := range v.Servers {
			if slices.Contains(server.cardIDs, card.ClientID) {
				rows++
			}
		}
		if rows > 1 {
			shared = append(shared, i)
		}
	}
	return shared
}

// markCardsSigningInToTwoResources asks the login's own selection, with the server the card's Connect form
// posts, whether each shared card signs in to one server. Only its typed refusal blocks; a fault blocks nothing.
func (s *Service) markCardsSigningInToTwoResources(ctx context.Context, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, view *gatewayConsentView, postedServer string) {
	shared := view.sharedConnectCards()
	if len(shared) == 0 || challengeState.Subject == nil {
		return
	}
	for _, i := range shared {
		card := &view.cards[i]
		clientID, err := uuid.Parse(card.ClientID)
		if err != nil {
			continue
		}
		//nolint:exhaustruct_v5 // Sign-in selection reads only the client's id, project and authorization server.
		client := remotesessions.Client{ID: clientID, ProjectID: card.projectID, RemoteSessionIssuerID: card.remoteSessionIssuerID}
		_, stage, err := s.selectConnectSignIn(ctx, quietLogger, endpoint, challengeState, client, postedServer)
		card.signsInToTwoResources = stage == signInStageTyped && errors.Is(err, remotesessions.ErrTypedAuthorizationConfiguration)
	}
}

// gatewayConnectAuth is the credential choice of each proxied member whose
// Connect the page shows: the focused server's cards, or else the rows' buttons.
func (s *Service) gatewayConnectAuth(ctx context.Context, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, view *gatewayConsentView, cards []remoteSessionCard) (map[uuid.UUID]*consentServerAuth, error) {
	if challengeState.Subject == nil {
		return nil, nil
	}
	var servers []consentAuthServer
	for _, server := range view.Servers {
		member, ok := view.member(server.Slug)
		shown := server.ConnectClientID != ""
		if view.Focus != nil {
			shown = view.Focus.Slug == server.Slug
		}
		if !ok || member.backend != metaMemberBackendProxied || !shown {
			continue
		}
		servers = append(servers, consentAuthServer{id: member.serverID, projectID: member.projectID})
	}
	if len(servers) == 0 {
		return nil, nil
	}
	subjectCtx, err := s.contextForSessionSubject(ctx, endpoint, *challengeState.Subject, "consent:"+challengeState.ID, challengeState.ClientID)
	if err != nil {
		return nil, fmt.Errorf("stamp consent subject context: %w", err)
	}
	auth, err := s.consentAuthChoices(withTypedConsentAuth(withMandatoryAdmission(subjectCtx)), endpoint.OrganizationID, *challengeState.Subject, servers, cards, nil, false)
	if err != nil {
		return nil, fmt.Errorf("read gateway credential choices: %w", err)
	}
	return auth, nil
}

// capturedMembersAdmitted reports whether the person may still use every
// server the capture lists, so a capture made before access was removed
// can't approve it.
func (s *Service) capturedMembersAdmitted(ctx context.Context, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, inventory consentToolInventory) (bool, error) {
	members, err := s.consentSubjectMembers(ctx, endpoint, challengeState)
	if err != nil {
		return false, err
	}
	for _, captured := range inventory.MemberBindings {
		if !slices.ContainsFunc(members, func(member metaMember) bool { return member.serverID == captured.ServerID }) {
			return false, nil
		}
	}
	return true, nil
}

// member is the member listed as slug.
func (v *gatewayConsentView) member(slug string) (metaMember, bool) {
	for _, member := range v.members {
		if member.slug == slug {
			return member, true
		}
	}
	return metaMember{}, false //nolint:exhaustruct_v5 // Not found.
}

// setConnectBlocks decides, per row, whether its Connect can work for this
// person. A person refused the gateway itself never sees its rows.
func (v *gatewayConsentView) setConnectBlocks(auth map[uuid.UUID]*consentServerAuth) {
	v.blocks = map[string]connectBlocked{}
	for _, server := range v.Servers {
		if server.ConnectClientID == "" {
			continue
		}
		var memberAuth *consentServerAuth
		if member, ok := v.member(server.Slug); ok {
			memberAuth = auth[member.serverID]
		}
		for _, card := range v.cards {
			if card.ClientID == server.ConnectClientID {
				v.blocks[server.Slug] = connectBlock(card, memberAuth, openConsentAccess)
			}
		}
	}
}

// gatewayServersView lists members with the status their cards give them.
// A card serves a member when it signs in to the member's authorization
// server, from the member's own project unless no project owns it.
func gatewayServersView(members []metaMember, cards []remoteSessionCard) *gatewayConsentView {
	view := &gatewayConsentView{Servers: make([]gatewayServer, 0, len(members)), ReadyCount: 0, ListOpen: false, Focus: nil, FocusUnavailable: false, CanHide: false, members: members, cards: cards, auth: nil, focusAuth: nil, blocks: nil, chooseSignIn: nil}
	for _, member := range members {
		server := gatewayServer{Slug: member.slug, Name: cmp.Or(member.name, member.slug), Status: gatewayServerNoSignIn, ConnectClientID: "", ServerID: member.serverID.String(), Hidden: false, cardIDs: nil, card: nil, providerOutage: false, connectionDown: false, address: guardian.AddressFine, signInAddress: false, cause: mcpconnectionattempts.Code{}, upstreamHost: "", Auth: nil}
		if errors.Is(member.upstreamUnavailable, errHostedConsentSetupIncomplete) {
			server.Status = gatewayServerNotSetUp
			server.cause = mcpconnectionattempts.CodeUpstreamSignInNotSetUp
			view.Servers = append(view.Servers, server)
			continue
		}
		for i, card := range cards {
			if cardServesMember(card, member) {
				server.card = &cards[i]
				server.cardIDs = append(server.cardIDs, card.ClientID)
				server.Status = strongerStatus(server.Status, cardStatus(card))
				server.providerOutage = server.providerOutage || (card.Unavailable && !card.UnavailableTunnel)
				server.connectionDown = server.connectionDown || card.connectionDown()
				if card.SignInAddress {
					server.address, server.signInAddress = card.signInAddressFailure, true
				}
			}
		}
		if len(server.cardIDs) != 1 {
			server.card = nil
		}
		if memberNeedsSignIn(member) && len(server.cardIDs) == 0 {
			server.Status = gatewayServerNotSetUp
		}
		if len(server.cardIDs) == 1 && (server.Status == gatewayServerNotConnected || server.Status == gatewayServerReconnect || server.reconnectsOutage()) {
			server.ConnectClientID = server.cardIDs[0]
		}
		view.Servers = append(view.Servers, server)
	}
	view.recount()
	sortGatewayServers(view.Servers)
	return view
}

// applyOutcomes makes discovery authoritative for status, ordering and actions.
func (v *gatewayConsentView) applyOutcomes(outcomes []consentMemberOutcome) {
	for i := range v.Servers {
		server := &v.Servers[i]
		if server.HostedSetupNotice() != "" {
			continue
		}
		server.Status = gatewayServerUnavailable
		for _, outcome := range outcomes {
			if outcome.Slug == server.Slug {
				server.Status = outcome.Status
				server.address, server.signInAddress = outcome.address, outcome.signInAddress
				server.cause, server.upstreamHost = outcome.cause, outcome.host
				// Reconnect follows this listing. Manage opens a personal connection's page, and keeps a stored
				// outage only while this listing still found no usable credential.
				server.providerOutage = outcome.outage == remotesessions.RefreshOutageProvider
				server.connectionDown = len(server.cardIDs) > 0 &&
					(outcome.outage != remotesessions.RefreshOutageNone || outcome.signInAddress || (outcome.credentialFailed && server.connectionDown))
				break
			}
		}
		for _, member := range v.members {
			if member.slug == server.Slug {
				server.Auth = v.auth[member.serverID]
				break
			}
		}
		server.ConnectClientID = ""
		if len(server.cardIDs) == 1 && (server.Status == gatewayServerReconnect || server.Status == gatewayServerNotConnected || server.reconnectsOutage()) {
			server.ConnectClientID = server.cardIDs[0]
		}
		// A choice the person can make in the row's picker: one left unset among usable offers, or a stored ambiguous one.
		// Offers that need connecting first keep the row's Connect.
		member, ok := v.member(server.Slug)
		storedAmbiguous := ok && server.Status == gatewayServerNotSetUp && member.authClient != nil && member.authClient.reason == authClientReasonAmbiguous
		unpicked := server.Auth.Selected() == nil && !server.Ready()
		if (storedAmbiguous || unpicked) && server.Auth.canChoose() {
			if v.chooseSignIn == nil {
				v.chooseSignIn = map[string]bool{}
			}
			v.chooseSignIn[server.Slug] = true
		}
	}
	v.setConnectBlocks(v.auth)
	v.recount()
	sortGatewayServers(v.Servers)
	visible := len(v.VisibleServers())
	v.ListOpen = visible <= gatewayListOpenLimit || v.ReadyCount < visible
}

func cardServesMember(card remoteSessionCard, member metaMember) bool {
	clientID := uuid.Nil
	if member.associatedClients != nil {
		parsed, err := uuid.Parse(card.ClientID)
		if err != nil {
			return false
		}
		clientID = parsed
	}
	return memberUsesClient(member, clientID, card.remoteSessionIssuerID, card.projectID)
}

// reconnectsDespiteOutage is a connection that an outage ending would not fix: refused, inactive, or missing openid.
func (c remoteSessionCard) reconnectsDespiteOutage() bool {
	return c.Rejected || c.Inactive || c.IdentityReconnect
}

// cardStatus is the status one service gives the servers it signs in to.
func cardStatus(card remoteSessionCard) gatewayServerStatus {
	if card.connectionDown() {
		return gatewayServerUnavailable
	}
	reconnect := card.Expired || card.Unroutable || card.IdentityReconnect || card.Rejected || card.Inactive
	switch {
	case card.Connected && !reconnect:
		return gatewayServerConnected
	case card.Chained && card.ChainCheck == chainCheckConnected:
		return gatewayServerChained
	case card.Chained && card.ChainCheck != chainCheckRejected:
		return gatewayServerChainPending
	case reconnect:
		return gatewayServerReconnect
	default:
		return gatewayServerNotConnected
	}
}

// strongerStatus combines a server's services: one usable service makes the
// server usable, since its calls route to whichever holds a credential.
func strongerStatus(current, next gatewayServerStatus) gatewayServerStatus {
	if current == gatewayServerNoSignIn {
		return next
	}
	if readiness(next) > readiness(current) {
		return next
	}
	return current
}

// readiness ranks how close a service brings its server to working, with no
// ties, so a server's status does not depend on the order of its services. A
// pending identity-provider sign-in outranks a lapsed connection: with no
// usable token the gateway signs in through the identity provider.
func readiness(status gatewayServerStatus) int {
	switch status {
	case gatewayServerConnected:
		return 5
	case gatewayServerChained:
		return 4
	case gatewayServerChainPending:
		return 3
	case gatewayServerReconnect:
		return 2
	case gatewayServerNotConnected:
		return 1
	case gatewayServerNoSignIn, gatewayServerNotSetUp, gatewayServerUnavailable, gatewayServerNoAccess:
		return 0
	}
	return 0
}

// statusOrder sorts servers needing action before servers that work.
func statusOrder(status gatewayServerStatus) int {
	switch status {
	case gatewayServerReconnect:
		return 0
	case gatewayServerNotConnected:
		return 1
	case gatewayServerNotSetUp, gatewayServerChainPending, gatewayServerUnavailable, gatewayServerNoAccess:
		return 2
	case gatewayServerChained, gatewayServerConnected:
		return 3
	case gatewayServerNoSignIn:
		return 4
	}
	return 5
}

// focusedCards returns the focused server's cards, each noting how many other
// servers on the gateway it also signs in to.
func focusedCards(view *gatewayConsentView, focused gatewayServer, cards []remoteSessionCard) []remoteSessionCard {
	out := make([]remoteSessionCard, 0, len(focused.cardIDs))
	for _, card := range cards {
		if !slices.Contains(focused.cardIDs, card.ClientID) {
			continue
		}
		others := 0
		for _, server := range view.Servers {
			if server.Slug != focused.Slug && slices.Contains(server.cardIDs, card.ClientID) {
				others++
			}
		}
		if others > 0 {
			card.SharedServerNote = fmt.Sprintf("Also connects %d other %s on this gateway", others, pluralize(others, "server"))
		}
		out = append(out, card)
	}
	return out
}

// gatewayServerConnectURL is the URL that signs a person in and opens one
// gateway server's connect page, or empty when the gateway cannot serve it.
func gatewayServerConnectURL(endpointRoot string, serverSlug string) string {
	if endpointRoot == "" || serverSlug == "" {
		return ""
	}
	u, err := url.Parse(endpointRoot)
	if err != nil {
		return ""
	}
	u = u.JoinPath("connect", "first-party")
	u.RawQuery = url.Values{"server": []string{serverSlug}}.Encode()
	return u.String()
}

// memberConnectURL is the URL a person opens to connect member on this
// gateway, or empty when the gateway has no connect pages or the member signs
// in through no service. Where the typed auth client resolver judged the
// member under enforcement, the service is the registration its choice names.
// A choice that cannot serve still links, since consent can offer another,
// unless the server needs no outbound authentication or the choice is a stale
// no-auth one, which only a new consent replaces. The authorization server
// derived for the member decides nothing there.
func (g metaGateContext) memberConnectURL(member metaMember) string {
	signsIn := member.remoteSessionIssuerID.Valid
	if res := member.authClient; g.memberChoices != nil && !g.memberChoices.consentPreview && res != nil {
		signsIn = member.chosenClientID.Valid || (res.outcome == authClientGap && !res.noAuthAllowed && !res.staleNoAuth())
	}
	if g.connectRoot == "" || !signsIn {
		return ""
	}
	return gatewayServerConnectURL(g.connectRoot, member.slug)
}
