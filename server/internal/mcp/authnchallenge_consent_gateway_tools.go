package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpidentity"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessions_repo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// consentMemberOutcome is the discovery result both consent views display.
type consentMemberOutcome struct {
	// Slug identifies the source independently of its display name.
	Slug string `json:"slug"`
	// ServerID identifies the source across slug changes. Empty in captures
	// made before it was recorded.
	ServerID uuid.UUID `json:"server_id,omitzero"`
	// Name is the source's display name.
	Name string `json:"name"`
	// Status distinguishes verified access, sign-in issues, and outages.
	Status gatewayServerStatus `json:"status"`
	// Label is the stored status text, generic for a listing failure; the live server list names the cause.
	Label string `json:"label"`

	// address is an address Speakeasy did not dial that stopped the source.
	address guardian.AddressFailure

	// signInAddress says that address is its sign-in provider's.
	signInAddress bool

	// cause is the listing failure's code; host names the upstream only when it failed.
	cause mcpconnectionattempts.Code
	host  string

	// outage is the recorded refresh outage that stopped the source's connection.
	outage remotesessions.RefreshOutageKind

	// credentialFailed says the listing could not obtain a usable credential; a member refusing one it obtained is not.
	credentialFailed bool
}

// listingFailureStatus is a member's status after its listing failed with lost; configured is what its cards say.
// signInCleared says this listing's renewal was refused and cleared the person's own grants for the member.
func listingFailureStatus(lost error, configured gatewayServer, signInCleared bool) gatewayServerStatus {
	if refusedSignIn(lost) {
		// The service's card explains why company sign-in refused this account.
		return gatewayServerChainPending
	}
	if _, credential := errors.AsType[memberCredentialError](lost); credential {
		switch configured.Status {
		case gatewayServerConnected, gatewayServerReconnect:
			return gatewayServerReconnect
		case gatewayServerNoSignIn, gatewayServerNotSetUp:
			return gatewayServerNotSetUp
		case gatewayServerNotConnected:
			return gatewayServerNotConnected
		case gatewayServerChained, gatewayServerChainPending:
			return gatewayServerChainPending
		case gatewayServerUnavailable:
			// A cleared grant, or a member refusing the credential this listing obtained, is newer than the
			// stored outage: only a new sign-in restores it.
			if (signInCleared || memberRefusedCredential(lost)) && !configured.signInAddress {
				return gatewayServerReconnect
			}
		case gatewayServerNoAccess:
		}
		return gatewayServerUnavailable
	}
	if denied, ok := errors.AsType[*oops.ShareableError](lost); ok && (denied.Code == oops.CodeForbidden || denied.Code == oops.CodeNotFound) {
		return gatewayServerNoAccess
	}
	return gatewayServerUnavailable
}

// captureGatewayConsentInventory captures one complete attempt before rendering
// either the server list or tool picker.
//
// The challenge has one gateway capture, so publication is ordered: each
// capture reserves the slot before discovering and publishes only over its
// own reservation. A capture a later page load replaced while it was still
// discovering fails instead of overwriting the newer one.
func (s *Service) captureGatewayConsentInventory(r *http.Request, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, view *gatewayConsentView) (string, error) {
	ctx := r.Context()
	reservation := consentToolInventory{
		TypedGateway:     true,
		DirectAuthClient: nil,
		CompletedAt:      time.Time{}, BackendHash: "", StateID: state.ID, Attempt: uuid.NewString(), Resource: endpointToolSelectionResource(endpoint), Tools: []consentInventoryTool{}, ExpectedCursor: "", Complete: false, McpSessionID: "", MemberOutcomes: nil, MemberBindings: nil,
	}
	if err := s.consentToolInventoryCache.Store(ctx, reservation); err != nil {
		return "", fmt.Errorf("%w: reserve gateway capture: %w", errConsentInventoryUnavailable, err)
	}
	published := false
	defer func() {
		if published {
			return
		}
		// A failed capture leaves no capture behind; a newer one is kept.
		if _, err := s.consentToolInventoryCache.CompareAndDelete(context.WithoutCancel(ctx), reservation); err != nil {
			s.logger.WarnContext(ctx, "release gateway capture reservation", attr.SlogError(err))
		}
	}()
	tools, members, outcomes, err := s.enumerateGatewayConsentInventory(r, endpoint, state, view)
	if err != nil {
		return "", err
	}
	draft := reservation
	draft.MemberOutcomes = outcomes
	draft.MemberBindings = members
	draft, err = mergeConsentInventoryPage(draft, "", tools, "")
	if err != nil {
		return "", fmt.Errorf("cannot approve this gateway because its tool inventory could not be captured: %w", err)
	}
	published, err = s.consentToolInventoryCache.CompareAndSwap(ctx, reservation, draft)
	if err != nil {
		return "", fmt.Errorf("%w: publish gateway capture: %w", errConsentInventoryUnavailable, err)
	}
	if !published {
		return "", errConsentCaptureSuperseded
	}
	if ended := view.cardsCaptureMayHaveEnded(outcomes); len(ended) > 0 {
		s.rereadEndedCards(ctx, endpoint, state, view, ended)
	}
	view.applyOutcomes(outcomes)
	// Definitions stay server-side; the picker receives only selection evidence.
	pickerTools := make([]consentInventoryTool, len(tools))
	for i, tool := range tools {
		tool.Definition = nil
		tool.DefinitionHash = ""
		pickerTools[i] = tool
	}
	raw, err := json.Marshal(struct {
		Attempt string                 `json:"attempt"`
		Tools   []consentInventoryTool `json:"tools"`
	}{Attempt: draft.Attempt, Tools: pickerTools})
	if err != nil {
		return "", fmt.Errorf("encode gateway picker: %w", err)
	}
	return string(raw), nil
}

// enumerateGatewayConsentInventory resolves the gateway's tools as the
// consenting subject's session will see them: the subject's outbound
// credentials, RBAC, and member visibility all apply, with no tool selection.
// Only members with complete successful discovery become eligible for
// approval; the outcomes explain every excluded member.
func (s *Service) enumerateGatewayConsentInventory(r *http.Request, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, view *gatewayConsentView) ([]consentInventoryTool, map[string]connectionCatalogMember, []consentMemberOutcome, error) {
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger)
	subject := *challengeState.Subject

	private := !endpoint.IsPublic
	if private && subject.Kind == urn.SessionSubjectKindAnonymous {
		return nil, nil, nil, oops.E(oops.CodeUnauthorized, nil, "anonymous subject cannot enumerate a private MCP server").LogWarn(ctx, logger)
	}

	organizationGateway := endpoint.IsOrganizationGateway()
	sessionID := "consent:" + challengeState.ID
	ctx, err := s.contextForSessionSubject(ctx, endpoint, subject, sessionID, challengeState.ClientID)
	if err != nil {
		return nil, nil, nil, oops.E(oops.CodeUnexpected, err, "stamp consent subject context").LogError(ctx, logger)
	}
	if private {
		if _, ok := contextvalues.GetAuthContext(ctx); !ok {
			return nil, nil, nil, oops.E(oops.CodeUnauthorized, nil, "consent subject has no authenticated context").LogWarn(ctx, logger)
		}
	}
	ctx = s.consentDiscoveryContext(ctx, challengeState)

	if s.authz != nil {
		if ctx, err = s.authz.PrepareContext(ctx); err != nil {
			return nil, nil, nil, oops.E(oops.CodeUnexpected, err, "load access grants for consent inventory").LogError(ctx, logger)
		}
	}
	// The organization gateway has no grant of its own: a subject may consent
	// when it reaches at least one member, as its token exchange requires.
	if s.authz != nil && private && !organizationGateway {
		connectResourceID := endpoint.connectResourceID()
		if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(connectResourceID), authz.ProjectIDOf(endpoint.ProjectID)).Connect()); err != nil {
			return nil, nil, nil, fmt.Errorf("authorize consent inventory access: %w", mcpaccess.ServerPermissionDenied(err, s.requestAccessURL(ctx, connectResourceID.String(), endpoint.Slug)))
		}
	}

	gate := &metaGateContext{
		caller:           emptyGatewayCaller(),
		fromRequest:      mcpconnectionattempts.FromRequest(r),
		skippedUpstreams: nil,
		request:          nil,
		projectID:        endpoint.ProjectID,
		metaServerID:     endpoint.MetaMcpServerID.UUID,
		// This consent inventory has no machine caller.
		agentID:             uuid.Nil,
		kind:                endpoint.gatewayKind(),
		organizationID:      endpoint.OrganizationID,
		tokens:              nil,
		projectTokens:       nil,
		memberChoices:       nil,
		userSessionIssuerID: endpoint.UserSessionIssuerID,
		connectRoot:         "",
		chainUpstream:       nil,
		catalog:             nil,
		consentDiagnostics:  nil,
		catalogRecoveryOnly: false,
		catalogRef:          nil,
		authentication:      nil,
		unapprovedMembers:   nil,
		hiddenMembers:       nil,
		deniedMembers:       nil,
		execute:             false,
		discoveryMode:       "",
		authenticated:       subject.Kind != urn.SessionSubjectKindAnonymous,
		sessionID:           sessionID,
		chatID:              "",
		userID:              "",
		externalUserID:      "",
		apiKeyID:            "",
		protocolVersion:     mcpversions.Resolution{Declared: "", InEffect: mcpversions.DefaultInEffect},
		connectURL:          "",
		agentFix:            nil,
		skillsOverMCP:       nil,
		servedCredentials:   nil,
	}
	switch subject.Kind {
	case urn.SessionSubjectKindUser:
		gate.userID = subject.ID
	case urn.SessionSubjectKindAPIKey:
		gate.apiKeyID = subject.ID
	case urn.SessionSubjectKindAgent, urn.SessionSubjectKindAnonymous, urn.SessionSubjectKindWorkload:
		// The agent or workload actor rides on ctx; the gate has no field for it.
	}

	members := view.members
	if organizationGateway && len(members) == 0 {
		return nil, nil, nil, fmt.Errorf("authorize consent inventory access: %w", mcpaccess.ServerPermissionDenied(oops.E(oops.CodeForbidden, authz.ErrDenied, "subject cannot access any gateway members"), ""))
	}
	memberAuth, err := s.gatewayConsentAuthChoices(ctx, r, endpoint, subject, members, view.cards)
	if err != nil {
		return nil, nil, nil, oops.E(oops.CodeUnavailable, err, "read gateway credential choices").LogError(ctx, logger)
	}
	view.auth = memberAuth
	for i := range members {
		member := &members[i]
		if member.backend != metaMemberBackendProxied {
			continue
		}
		res, resolveErr := s.resolveMemberAuthChoice(ctx, endpoint, *member, memberAuth[member.serverID], subject)
		s.applyMemberAuthClient(ctx, endpoint.OrganizationID, member, res, resolveErr)
	}
	gate.memberChoices = &memberChoices{selector: nil, consentPreview: true, subject: subject, profile: false, unchosen: false, metaServerID: endpoint.MetaMcpServerID, onlyChosen: false, readOnly: false, chosen: nil, resolve: func(ctx context.Context, member metaMember) (map[uuid.UUID]remotesessions.UpstreamToken, error) {
		return s.remoteChallengeMgr.ResolveAuthClientAccessTokens(ctx, remotesessions.AuthClientTokenRequest{
			ProjectID: member.projectID, OrganizationID: endpoint.OrganizationID, UserSessionIssuerID: endpoint.UserSessionIssuerID,
			Subject: subject, RegistrationID: member.chosenClientID.UUID, SkipUnusable: true, Attribution: consentRefreshAttribution(s.aiCatalog.SnapshotFor(ctx), r, endpoint, challengeState),
		})
	}, mu: sync.Mutex{}, byServer: map[uuid.UUID]*memberTokens{}}
	var signInID uuid.UUID
	if challengeState.SignInID != nil {
		signInID = *challengeState.SignInID
	}
	gate.chainUpstream = s.gatewayMemberChainer(gate, mcpidentity.KindConsentDiscovery, signInID)
	ids := make([]uuid.UUID, 0, len(members))
	for _, member := range members {
		ids = append(ids, member.serverID)
	}
	backendHashes, _, err := s.catalogMemberConfigurations(ctx, endpoint.OrganizationID, ids)
	if err != nil {
		return nil, nil, nil, err
	}
	captured := map[string]*memberCatalog{}
	// Listing every member's tools for the consent page names none of them,
	// so it records no authorization check for any.
	inventory, unavailableMembers, err := s.collectGatewayTools(authz.WithoutChallenges(ctx), logger, gate, members, true, captured)
	if err != nil {
		return nil, nil, nil, err
	}
	configured := view
	configuredServers := make(map[string]gatewayServer, len(members))
	for _, server := range configured.Servers {
		configuredServers[server.Slug] = server
	}
	outcomes := make([]consentMemberOutcome, 0, len(members))
	failures := make(map[string]error, len(unavailableMembers))
	for _, failed := range unavailableMembers {
		failures[failed.member.slug] = failed.err
	}
	for _, member := range members {
		status := gatewayServerUnavailable
		if captured[member.slug] != nil {
			status = gatewayServerConnected
			if configuredServers[member.slug].Status == gatewayServerNoSignIn {
				status = gatewayServerNoSignIn
			}
			if configuredServers[member.slug].Status == gatewayServerChained || configuredServers[member.slug].Status == gatewayServerChainPending {
				status = gatewayServerChained
			}
		} else if member.authClient != nil && member.authClient.reason == authClientReasonAmbiguous {
			status = gatewayServerNotSetUp
		} else if lost := failures[member.slug]; lost != nil {
			configured := configuredServers[member.slug]
			cleared := false
			if _, credential := errors.AsType[memberCredentialError](lost); credential && configured.Status == gatewayServerUnavailable {
				cleared = s.signInsCleared(ctx, subject, configured.cardIDs)
			}
			status = listingFailureStatus(lost, configured, cleared)
		}
		address, signInAddress := guardian.AddressFine, false
		cause, host := mcpconnectionattempts.Code{}, ""
		outage := remotesessions.RefreshOutageNone
		_, credentialFailed := errors.AsType[memberCredentialError](failures[member.slug])
		credentialFailed = credentialFailed && !memberRefusedCredential(failures[member.slug])
		if lost := failures[member.slug]; status == gatewayServerUnavailable {
			address, signInAddress = memberAddressCause(lost)
			if unavailable, ok := errors.AsType[memberUnavailableError](lost); ok && unavailable.session != nil {
				outage = remotesessions.OutageKindOf(unavailable.session)
			}
			listed, recorded := gate.listingFailureHappened(member, lost)
			if code, rejected := adminCredentialRejected(lost); rejected {
				listed, recorded = code, true
			}
			if lost != nil && recorded {
				cause, host = listed, memberUpstreamHost(lost)
			}
		} else if status == gatewayServerReconnect || status == gatewayServerNotConnected || status == gatewayServerChainPending {
			cause, host = gate.credentialListingCause(member, lost)
		}
		// Stored for later readers, so it names no cause that may have passed.
		label := (gatewayServer{Slug: member.slug, Name: member.name, Status: status, ConnectClientID: "", ServerID: "", Hidden: false, cardIDs: nil, card: nil, providerOutage: false, connectionDown: false, address: address, signInAddress: signInAddress, cause: mcpconnectionattempts.Code{}, upstreamHost: "", Auth: nil}).StatusLabel()
		outcomes = append(outcomes, consentMemberOutcome{Slug: member.slug, ServerID: member.serverID, Name: conv.Default(member.name, member.slug), Status: status, Label: label, address: address, signInAddress: signInAddress, cause: cause, host: host, outage: outage, credentialFailed: credentialFailed})
	}
	tools := make([]consentInventoryTool, 0, len(inventory))
	toolMembers := map[string]connectionCatalogMember{}
	for _, member := range members {
		if captured[member.slug] == nil {
			continue
		}

		var authBinding *connectionCatalogAuth
		if member.backend == metaMemberBackendProxied {
			clientID := uuid.Nil
			if member.authClient != nil {
				clientID = member.authClient.clientID
			}
			authBinding = &connectionCatalogAuth{ClientID: clientID, RegistrationID: member.chosenClientID}
		}
		toolMembers[member.slug] = connectionCatalogMember{ServerID: member.serverID, ProjectID: member.projectID, BackendHash: backendHashes[member.serverID].hash, TypedBackendHash: backendHashes[member.serverID].typedHash, TypedApproval: false, Auth: authBinding}
	}
	for _, tool := range inventory {
		// Local tools are not approved one by one: access to them follows
		// access to the member, so they are never part of what is consented.
		if tool.local {
			continue
		}
		var hints []string
		if a := tool.entry.Annotations; a != nil {
			hints = trueAnnotationValues(&types.ToolAnnotations{Title: nil, ReadOnlyHint: a.ReadOnlyHint, DestructiveHint: a.DestructiveHint, IdempotentHint: a.IdempotentHint, OpenWorldHint: a.OpenWorldHint})
		}
		tools = append(tools, consentInventoryTool{
			Name:           tool.entry.Name,
			Definition:     tool.entry,
			DefinitionHash: consentEvidenceHash(tool.entry),
			Annotations:    hints,
			Source:         conv.Default(tool.member.name, tool.member.slug),
		})
	}
	return tools, toolMembers, outcomes, nil
}

// signInsCleared reports whether every one of the person's grants behind cardIDs
// has lost its refresh token, as a refused renewal leaves it. It reads the rows
// only, so no stored token is opened.
func (s *Service) signInsCleared(ctx context.Context, subject urn.SessionSubject, cardIDs []string) bool {
	if len(cardIDs) == 0 {
		return false
	}
	queries := remotesessions_repo.New(s.db)
	for _, id := range cardIDs {
		clientID, err := uuid.Parse(id)
		if err != nil {
			return false
		}
		sess, err := queries.GetActiveRemoteSession(ctx, remotesessions_repo.GetActiveRemoteSessionParams{SubjectUrn: subject, RemoteSessionClientID: clientID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			s.logger.WarnContext(ctx, "read a gateway member's grant", attr.SlogError(err))
			return false
		case upstreamtokens.Has(upstreamtokens.Stored(sess.RefreshTokenEncrypted, sess.RefreshTokenOrgEncrypted)):
			return false
		}
	}
	return true
}

// memberRefusedCredential reports a listing that obtained a credential the member then refused.
func memberRefusedCredential(err error) bool {
	_, refused := errors.AsType[memberRefusedCredentialError](err)
	return refused
}

// refusedSignIn reports a member whose company sign-in Speakeasy refused to vouch for.
func refusedSignIn(err error) bool {
	failure, ok := errors.AsType[memberConnectionError](err)
	return ok && (failure.code == mcpconnectionattempts.CodeUnmanagedAccount || failure.code == mcpconnectionattempts.CodeIneligibleIdentity)
}

// rereadEndedCards re-reads the cards after a capture whose discovery ended a
// grant, so the row and its card say why on this render. Only a card whose
// grant ended takes the fresh state; discovery decides everything else.
func (s *Service) rereadEndedCards(ctx context.Context, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, view *gatewayConsentView, registrations []uuid.UUID) {
	fresh, err := s.buildRemoteSessionCards(ctx, endpoint, state, true, registrations)
	if err != nil {
		s.logger.WarnContext(ctx, "re-read consent cards after gateway capture", attr.SlogError(err))
		return
	}
	for i := range view.cards {
		card := &view.cards[i]
		for _, now := range fresh {
			if now.ClientID != card.ClientID || card.Expired || !now.Expired {
				continue
			}
			now.ConnectBlock, now.signsInToTwoResources, now.SharedServerNote = card.ConnectBlock, card.signsInToTwoResources, card.SharedServerNote
			*card = now
		}
	}
}

// cardsCaptureMayHaveEnded are the registrations of cards, not yet expired,
// that serve a member discovery says needs reconnecting: only their grants
// can have ended during capture. A card already expired has nothing to re-read.
func (v *gatewayConsentView) cardsCaptureMayHaveEnded(outcomes []consentMemberOutcome) []uuid.UUID {
	var ended []uuid.UUID
	for _, outcome := range outcomes {
		if outcome.Status != gatewayServerReconnect {
			continue
		}
		for _, server := range v.Servers {
			if server.Slug != outcome.Slug {
				continue
			}
			for _, card := range v.cards {
				id, err := uuid.Parse(card.ClientID)
				if err != nil || card.Expired || !slices.Contains(server.cardIDs, card.ClientID) || slices.Contains(ended, id) {
					continue
				}
				ended = append(ended, id)
			}
		}
	}
	return ended
}
