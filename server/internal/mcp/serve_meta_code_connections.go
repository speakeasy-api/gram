package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/codemode"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpidentity"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"golang.org/x/sync/errgroup"
)

var _ codemode.ConnectionBackend = (*metaCodeBackend)(nil)

// Recovery uses the current visible member set, including members not yet
// approved at consent, but never turns that visibility into tool authority.
func (b *metaCodeBackend) connectionMembers(ctx context.Context) (context.Context, *metaGateContext, []metaMember, error) {
	return b.currentState(ctx, false, true)
}

// DiscoveryServers exposes only admission-bound visible members. It reads known
// consent metadata, never resolves/refreshes outbound credentials or lists tools.
func (b *metaCodeBackend) DiscoveryServers(ctx context.Context) ([]codemode.Server, error) {
	ctx, gate, members, err := b.connectionMembers(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]codemode.Server, 0, len(members))
	for _, member := range members {
		state := b.knownConnectionState(ctx, gate, member, nil)
		result = append(result, codemode.Server{Slug: member.slug, Name: member.name, Connection: state})
	}
	return result, nil
}

// knownConnectionState reuses approval when the caller already checked it; nil checks here.
func (b *metaCodeBackend) knownConnectionState(ctx context.Context, gate *metaGateContext, member metaMember, approval *catalogApproval) *codemode.ConnectionState {
	state := &codemode.ConnectionState{Consent: "not_required", Authentication: "unknown", Instructions: "", CheckedAt: nil}
	if (member.backend == metaMemberBackendHosted && !member.remoteSessionIssuerID.Valid) || member.backend == metaMemberBackendPlatform {
		state.Authentication = "not_required"
	}
	if gate.catalog != nil {
		state.Consent = "approved"
		if approval == nil {
			approval = new(b.service.checkCatalogApproval(ctx, b.service.logger, gate, member))
		}
		if approval.err != nil {
			state.Consent = "unknown"
			if approval.changed {
				if approval.remedy == staleChoiceAskAdmin {
					state.Instructions = approval.message
					return state
				}
				state.Consent = "required"
			}
		} else {
			for _, outcome := range gate.catalog.MemberOutcomes {
				if outcome.Slug == member.slug {
					state.Authentication = "verified_at_consent"
					break
				}
			}
		}
	}
	if _, stale := errors.AsType[memberStaleChoiceError](member.upstreamUnavailable); stale {
		if message, remedy := b.service.staleChoiceMessage(ctx, b.service.logger, gate, member); remedy != staleChoiceReconnect {
			state.Consent = "unknown"
			state.Instructions = message
			return state
		}
		state.Consent = "required"
	}
	if gate.catalogRecoveryOnly || (member.authClient != nil && member.authClient.outcome == authClientGap) {
		state.Consent = "required"
	}
	if state.Consent == "required" {
		state.Instructions = "Call tools.connect(server=...) and follow its URL and instructions to approve this server for the connection."
	}
	return state
}

func (b *metaCodeBackend) Connect(ctx context.Context, server string) (*codemode.ConnectionAction, error) {
	// Refresh authorization even when reusing a link from this execution.
	ctx, gate, members, err := b.connectionMembers(ctx)
	if err != nil {
		return nil, err
	}
	member, ok := b.service.findNamedMember(ctx, gate, members, server)
	if !ok {
		return nil, codemode.ErrToolUnavailable
	}
	approval, err := b.connectRefusal(ctx, gate, member)
	if err != nil {
		return nil, err
	}
	if !codeConnectAvailable(gate) {
		return nil, codemode.ErrToolUnavailable
	}
	needsConsent := b.knownConnectionState(ctx, gate, member, approval).Consent == "required"
	b.connections.mu.Lock()
	defer b.connections.mu.Unlock()
	if previous := b.connections.actions[server]; previous != nil && previous.ExpiresAt != nil && time.Now().Before(*previous.ExpiresAt) {
		return previous, nil
	}
	ticket, err := b.service.newMemberReconnect(ctx, gate, member)
	if err != nil {
		return nil, err
	}
	if canBindReconnectCatalog(gate, member) {
		if err := b.service.bindReconnectCatalog(ctx, gate, member, &ticket); err != nil {
			b.service.logger.WarnContext(ctx, "catalogue reconnect unavailable; using full gateway reconnect", attr.SlogError(err))
			needsConsent = true
		}
	}
	link, err := b.service.storeMemberReconnect(ctx, gate.connectRoot, ticket)
	if err != nil {
		return nil, err
	}
	binding := ticket.CodeReconnect
	instructions := "Open authorization_url and complete sign-in in your browser. Then tell the assistant to start a fresh execution and check access. No tool operation has been retried."
	reason := "upstream_sign_in"
	if binding.CatalogID != uuid.Nil {
		if needsConsent {
			reason = "consent_required"
		}
		instructions = "Open authorization_url to connect this service, then review and approve the refreshed gateway tools. Then start a fresh execution and check access; do not replay an earlier program."
	} else if needsConsent {
		reason = "consent_required"
		instructions = "Open authorization_url to connect the resource behind this MCP server. Then reconnect this gateway in your AI app and approve this server. Browser sign-in alone does not renew the client's catalogue consent. Start a fresh execution after reconnecting; do not replay an earlier program."
	}
	action := &codemode.ConnectionAction{Server: server, Status: "authorization_required", Reason: reason, AuthorizationURL: link, ExpiresAt: &binding.ExpiresAt, ClientReconnectRequired: needsConsent && binding.CatalogID == uuid.Nil, Instructions: instructions}
	if b.connections.actions == nil {
		b.connections.actions = make(map[string]*codemode.ConnectionAction)
	}
	b.connections.actions[server] = action
	return action, nil
}

// memberChoiceRecoveryURL only offers a browser flow that can update the
// originating gateway grant. Other clients must reauthorize in their app.
func (s *Service) memberChoiceRecoveryURL(ctx context.Context, gate *metaGateContext, member metaMember) string {
	if !codeConnectAvailable(gate) || !canBindReconnectCatalog(gate, member) {
		return ""
	}
	ticket, err := s.newMemberReconnect(ctx, gate, member)
	if err == nil {
		err = s.bindMemberChoiceRecovery(ctx, gate, member, &ticket)
	}
	if err != nil {
		s.logger.WarnContext(ctx, "bind gateway recovery link", attr.SlogError(err))
		return ""
	}
	binding := ticket.CodeReconnect
	if binding.CatalogID == uuid.Nil || binding.CredentialID == uuid.Nil || binding.ClientID == "" {
		return ""
	}
	id, err := uuid.NewV7()
	if err != nil {
		s.logger.WarnContext(ctx, "generate gateway recovery link ID", attr.SlogError(err))
		return ""
	}
	ticket.ID = id.String()
	link, err := s.storeMemberReconnect(ctx, gate.connectRoot, ticket)
	if err != nil {
		s.logger.WarnContext(ctx, "store gateway recovery link", attr.SlogError(err))
		return ""
	}
	return link
}

// memberRecoveryClients checks the exact admitted member; loading the gateway's
// entire consent inventory for each missing choice is unnecessary.
func (s *Service) memberRecoveryClients(ctx context.Context, gate *metaGateContext, member metaMember, ticket AuthnChallengeState) ([]remotesessions.Client, error) {
	offered, err := s.typedOfferedRegistrations(ctx, gate.organizationID, []uuid.UUID{member.serverID})
	if err != nil || len(offered[member.serverID]) == 0 {
		return nil, err
	}
	clients, err := s.remoteChallengeMgr.ListAuthClientRegistrations(ctx, member.projectID, gate.organizationID, offered[member.serverID])
	if err != nil {
		return nil, fmt.Errorf("load gateway member registrations: %w", err)
	}
	ticket.Subject = &gate.authentication.subject
	target := chosenMetaMember{serverID: uuid.NullUUID{UUID: member.serverID, Valid: true}, projectID: member.projectID}
	var eligible []remotesessions.Client
	for _, client := range subjectConnectedClients(clients) {
		authorization, err := s.remoteLoginTypedAuthorization(ctx, gate.authentication.endpoint, ticket, client, target)
		if errors.Is(err, remotesessions.ErrTypedAuthorizationDenied) || errors.Is(err, remotesessions.ErrTypedAuthorizationChanged) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if authorization == nil {
			continue
		}
		// The browser picks its sign-in target itself, with the member as its
		// focus. A link it can't place on this member never reaches approval,
		// such as a registration shared by members at different resources.
		if !s.recoverySignsInToMember(ctx, gate, member, ticket, client) {
			continue
		}
		eligible = append(eligible, client)
	}
	return eligible, nil
}

// recoverySignsInToMember reports whether the browser sign-in for client,
// focused on member, targets exactly that member.
func (s *Service) recoverySignsInToMember(ctx context.Context, gate *metaGateContext, member metaMember, ticket AuthnChallengeState, client remotesessions.Client) bool {
	target, _, err := s.selectConnectSignIn(ctx, quietLogger, gate.authentication.endpoint, ticket, client, member.slug)
	if err != nil {
		return false
	}
	switch {
	case target.hostedPlacement != nil:
		return target.hostedPlacement.ServerID == member.serverID
	case target.claimed:
		// A claim the login can't pin to one member leaves the login state
		// without a server, as with a registration shared across resources.
		return target.member.serverID.Valid && target.member.serverID.UUID == member.serverID
	default:
		return target.typed != nil && target.typed.ServerID == member.serverID
	}
}

func (s *Service) bindMemberChoiceRecovery(ctx context.Context, gate *metaGateContext, member metaMember, ticket *AuthnChallengeState) error {
	selector, err := s.upstreamSelectorFor(ctx, gate.authentication.endpoint)
	if err != nil || selector == nil {
		return err
	}
	clients, err := s.memberRecoveryClients(ctx, gate, member, *ticket)
	if err != nil {
		return err
	}
	for _, client := range clients {
		if client.CanStartSignIn() && client.TokenEndpoint != "" {
			ticket.CodeReconnect.CatalogID = gate.catalog.ID
			ticket.CodeReconnect.ClientID = gate.catalog.ClientID
			ticket.CodeReconnect.CredentialID = selector.credentialID
			break
		}
	}
	return nil
}

// memberChoiceInitialSignIn is only a prerequisite for a fresh exchange.
// A standalone sign-in cannot add a choice to the current grant.
func (s *Service) memberChoiceInitialSignIn(ctx context.Context, gate *metaGateContext, member metaMember) (link string, needsSetup bool) {
	if !codeConnectAvailable(gate) || gate.catalog != nil || gate.authentication.refreshableUserSession || member.backend != metaMemberBackendProxied {
		return "", false
	}
	choices, err := s.consentAuthChoices(ctx, gate.organizationID, gate.authentication.subject, []consentAuthServer{{id: member.serverID, projectID: member.projectID}}, nil, nil, true)
	if err != nil {
		return "", false
	}
	// EMA credentials do not need a browser session for a fresh exchange.
	personal := make(map[uuid.UUID]struct{})
	if options := choices[member.serverID]; options != nil {
		needsSetup = options.Status == consentAuthSetupIncomplete
		for _, option := range options.Options {
			needsSetup = needsSetup || option.State == consentClientSetup
			if option.Type == authz.AuthClientTypeRemoteSession && option.State == consentClientConnect && option.registrationID.Valid {
				personal[option.registrationID.UUID] = struct{}{}
			}
		}
	}
	if len(personal) == 0 {
		return "", needsSetup
	}
	link = gate.memberConnectURL(member)
	if link == "" {
		return "", needsSetup
	}
	ticket, err := s.newMemberReconnect(ctx, gate, member)
	if err != nil {
		return "", needsSetup
	}
	clients, err := s.memberRecoveryClients(ctx, gate, member, ticket)
	if err != nil || len(clients) == 0 {
		return "", needsSetup
	}
	ids := make([]uuid.UUID, 0, len(clients))
	for _, client := range clients {
		if _, ok := personal[client.ID]; ok {
			ids = append(ids, client.ID)
		}
	}
	if len(ids) == 0 {
		return "", needsSetup
	}
	states, err := s.remoteChallengeMgr.AuthClientRemoteSessionStatuses(ctx, gate.authentication.subject, member.projectID, gate.organizationID, ids)
	if err != nil {
		return "", needsSetup
	}
	var providerLink string
	for _, client := range clients {
		if _, ok := personal[client.ID]; !ok {
			continue
		}
		state := states[client.ID]
		if state.Status == remotesessions.RemoteSessionActive || state.CanRefresh {
			continue
		}
		if client.CanStartSignIn() && client.TokenEndpoint != "" {
			providerLink = link
		} else {
			needsSetup = true
		}
	}
	return providerLink, needsSetup
}

func canBindReconnectCatalog(gate *metaGateContext, member metaMember) bool {
	return gate.catalog != nil && gate.catalogRef != nil && gate.catalogRef.Mode == toolfilter.CatalogModeCached && member.backend == metaMemberBackendProxied
}

func (s *Service) newMemberReconnect(ctx context.Context, gate *metaGateContext, member metaMember) (AuthnChallengeState, error) {
	endpoint := gate.authentication.endpoint
	root, err := url.Parse(gate.connectRoot)
	if err != nil {
		return AuthnChallengeState{}, fmt.Errorf("resolve connection URL: %w", err)
	}
	origin := root.Scheme + "://" + root.Host
	ref, err := endpoint.EndpointRef(ctx, s.db, origin)
	if err != nil {
		return AuthnChallengeState{}, fmt.Errorf("resolve connection endpoint: %w", err)
	}
	now := time.Now()
	expires := now.Add(10 * time.Minute)
	ticket := AuthnChallengeState{ //nolint:exhaustruct_v5 // The entry ticket carries only routing and identity binding; browser login supplies consent state.
		ID: uuid.NewString(), UserSessionIssuerID: gate.userSessionIssuerID,
		Endpoint: ref, CreatedAt: now, FirstParty: true,
		CodeReconnect: &CodeReconnectBinding{UserID: gate.authentication.subject.ID, Server: member.slug, ServerID: member.serverID, ExpiresAt: expires, Ticket: true, CatalogID: uuid.Nil, CredentialID: uuid.Nil, ClientID: "", CatalogComplete: false, CatalogCanceled: false, ReviewReady: false},
	}
	return ticket, nil
}

func (s *Service) storeMemberReconnect(ctx context.Context, connectRoot string, ticket AuthnChallengeState) (string, error) {
	root, err := url.Parse(connectRoot)
	if err != nil {
		return "", fmt.Errorf("resolve connection URL: %w", err)
	}
	if err := s.authnChallengeCache.Store(ctx, ticket); err != nil {
		return "", fmt.Errorf("store connection request: %w", err)
	}
	link := root.JoinPath("connect", "first-party")
	link.RawQuery = url.Values{"code_reconnect": {ticket.ID}}.Encode()
	return link.String(), nil
}

// connectRefusal stops a sign-in link for a stale choice or changed approval that consent can't fix.
// It returns the approval when it checked one.
func (b *metaCodeBackend) connectRefusal(ctx context.Context, gate *metaGateContext, member metaMember) (*catalogApproval, error) {
	if _, stale := errors.AsType[memberStaleChoiceError](member.upstreamUnavailable); stale {
		message, remedy := b.service.staleChoiceMessage(ctx, b.service.logger, gate, member)
		if remedy == staleChoiceReconnect {
			return nil, nil
		}
		return nil, &codemode.MemberRefusalError{Message: message, ConsentRequired: false}
	}
	approval := b.service.checkCatalogApproval(ctx, b.service.logger, gate, member)
	if approval.changed && approval.remedy == staleChoiceAskAdmin {
		return nil, &codemode.MemberRefusalError{Message: approval.message, ConsentRequired: false}
	}
	return &approval, nil
}

// codeConnectAvailable reports whether Connect can mint a link bound to the
// signed-in user for this gateway.
func codeConnectAvailable(gate *metaGateContext) bool {
	return gate.authentication != nil && gate.authentication.subject.Kind == urn.SessionSubjectKindUser &&
		gate.authentication.subject.ID != "" && gate.connectRoot != ""
}

// Per-execution reuse prevents concurrent helpers from issuing duplicate tickets.
type codeConnections struct {
	mu      sync.Mutex
	actions map[string]*codemode.ConnectionAction
}

// VerifyConnections refreshes authorization once for the page. It uses the
// consent page's live MCP probe without changing the frozen tool catalogue.
func (b *metaCodeBackend) VerifyConnections(ctx context.Context, servers []string) ([]*codemode.ConnectionState, error) {
	if len(servers) == 0 {
		return []*codemode.ConnectionState{}, nil
	}
	ctx, gate, members, err := b.currentState(ctx, true, true)
	if err != nil {
		return nil, err
	}
	states := make([]*codemode.ConnectionState, len(servers))
	var group errgroup.Group
	group.SetLimit(4)
	for i, server := range servers {
		group.Go(func() error {
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			states[i] = b.verifyConnection(probeCtx, gate, members, server)
			return nil
		})
	}
	_ = group.Wait() // Per-member failures are represented in states.
	return states, nil
}

// connectionRouteFailure names the state of a member that could not be routed.
func connectionRouteFailure(err error, canConnect bool) (authentication, instructions string) {
	if outage, unavailable := errors.AsType[memberUnavailableError](err); unavailable {
		if outage.address != guardian.AddressFine {
			return "unreachable", outage.address.EndUserMessage("This server", guardian.SignInAddress)
		}
		if outage.session == nil {
			return "unreachable", "This server can't get its connection details right now. Retry shortly. If it keeps happening, ask your administrator to check its sign-in provider, then contact Speakeasy support."
		}
		retry := "Retry " + outageWaitWords(remotesessions.RetryAfter(outage.session)) + "."
		switch remotesessions.OutageKindOf(outage.session) {
		case remotesessions.RefreshOutageTunnel:
			return "unreachable", "This server can't renew its sign-in right now. " + retry + " If it keeps happening, ask your administrator to check that the server and its sign-in provider are running."
		case remotesessions.RefreshOutageProvider:
			if canConnect {
				return "unreachable", "This server's provider isn't available right now. " + retry + " If it keeps happening, call tools.connect(server=...) to reconnect."
			}
			return "unreachable", "This server's provider isn't available right now. " + retry + " If it keeps happening, ask your administrator."
		case remotesessions.RefreshOutageNone:
		}
		return "unreachable", "This server can't renew its sign-in right now. " + retry + " If it keeps happening, ask your administrator to contact Speakeasy support."
	}
	_, needsSignIn := errors.AsType[memberCredentialError](err)
	if needsSignIn || (errors.Is(err, remotesessions.ErrNoValidToken) && !errors.Is(err, remotesessions.ErrRemoteSessionUnavailable) && !errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured)) {
		if !canConnect {
			return "reauth_required", "This server needs a sign-in, which can't be started from here. Ask your administrator."
		}
		return "reauth_required", "Call tools.connect(server=...) to reconnect, then verify again in a fresh execution."
	}
	return "unknown", "Connection verification could not complete; try again later."
}

func (b *metaCodeBackend) verifyConnection(ctx context.Context, gate *metaGateContext, members []metaMember, server string) *codemode.ConnectionState {
	member, ok := findMetaMember(members, server)
	if !ok {
		return &codemode.ConnectionState{Consent: "unknown", Authentication: "unknown", Instructions: "This server is no longer available; list servers again.", CheckedAt: nil}
	}
	state := b.knownConnectionState(ctx, gate, member, nil)
	if ctx.Err() != nil {
		state.Authentication = "unknown"
		state.Instructions = "Verification time budget exhausted; verify this server separately."
		return state
	}
	if b.service.validationLimiter != nil {
		allowed, err := b.service.validationLimiter.Allow(ctx, "code:"+gate.userID+":"+member.serverID.String())
		switch {
		case err != nil:
			b.service.logger.WarnContext(ctx, "code connection validation limiter unavailable; allowing", attr.SlogError(err))
		case !allowed.Allowed:
			state.Authentication = "unknown"
			state.Instructions = "Connection verification is rate limited; try again later."
			return state
		}
	}
	// Resolve credentials afresh instead of treating consent-time verification as current.
	probeGate := *gate
	if gate.authentication != nil && gate.authentication.subject.Kind == urn.SessionSubjectKindUser {
		probeGate.chainUpstream = b.service.gatewayMemberChainer(gate, mcpidentity.KindUserSession, uuid.Nil)
	}
	dial, _, err := b.service.routeMetaMember(ctx, b.service.logger, probeGate, member, codeCallerIdentity(ctx, gate), false)
	now := time.Now().UTC()
	state.CheckedAt = &now
	if err != nil {
		if needsNewConsent(err) {
			state.Authentication = "unknown"
			if state.Consent == "required" {
				state.Authentication = "reauth_required"
			}
			return state
		}
		state.Authentication, state.Instructions = connectionRouteFailure(err, codeConnectAvailable(gate))
		return state
	}
	verdict, _, failure := b.service.probeUpstream(ctx, b.service.logger, probeProxyBuilder(dial.build), dial.tunneled, member.name)
	now = time.Now().UTC()
	state.CheckedAt = &now
	switch verdict {
	case remotesessions.ValidationOutcomeValid:
		state.Authentication = "connected"
	case remotesessions.ValidationOutcomeRejectedByMember, remotesessions.ValidationOutcomeInactive:
		state.Authentication = "reauth_required"
		state.Instructions = "Call tools.connect(server=...) to reconnect, then verify again in a fresh execution."
	default:
		state.Authentication = "unreachable"
		state.Instructions = "The resource behind this MCP server could not be verified; try again later."
		if address := guardian.AddressFailureOf(failure.err, dial.tunneled); address != guardian.AddressFine {
			state.Instructions = address.EndUserMessage("This server", guardian.OwnAddress)
		}
	}
	return state
}

func (s *Service) bindReconnectCatalog(ctx context.Context, gate *metaGateContext, member metaMember, ticket *AuthnChallengeState) error {
	endpoint := gate.authentication.endpoint
	selector, err := s.upstreamSelectorFor(ctx, endpoint)
	if err != nil {
		return fmt.Errorf("bind reconnect to session: %w", err)
	}
	consent := *ticket
	consent.Subject = &gate.authentication.subject
	consent.FocusServer = member.slug
	clients, err := s.listEndpointClients(ctx, endpoint, consent)
	if err != nil {
		return fmt.Errorf("resolve reconnect clients: %w", err)
	}
	// Non-OAuth members still use full gateway consent: there is no provider
	// approval callback in which to update their catalogue.
	if selector != nil && len(subjectConnectedClients(clients)) > 0 {
		ticket.CodeReconnect.CatalogID = gate.catalog.ID
		ticket.CodeReconnect.ClientID = gate.catalog.ClientID
		ticket.CodeReconnect.CredentialID = selector.credentialID
	}
	return nil
}
