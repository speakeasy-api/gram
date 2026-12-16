// The gateway's connection_status tool and the MCP Apps view that renders it.

package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

// handleMetaConnectionStatusCall reports stored consent outcomes for cached
// connections, otherwise the credentials currently available for each member.
// It does not attempt identity chaining or probe upstream servers.
func (s *Service) handleMetaConnectionStatusCall(
	ctx context.Context,
	logger *slog.Logger,
	gate *metaGateContext,
	members []metaMember,
	req *rawRequest,
) (json.RawMessage, error) {
	servers := make([]metamcp.ConnectionStatusServer, 0, len(members)+len(gate.unapprovedMembers)+len(gate.hiddenMembers))
	requiresAuth := s.memberAuthRequirements(gate.organizationID, members)
	canReview := s.memberReviewableAuthChoices(gate, members)
	for _, member := range members {
		memberCtx := contextvalues.WithConnectionReferenceSlot(ctx)
		row := s.memberSignInStatus(memberCtx, logger, gate, member, requiresAuth, canReview)
		row.Slug, row.Name = member.slug, member.name
		withStatusReference(memberCtx, &row)
		servers = append(servers, row)
	}
	// A connection with a stored approval reports members it did not
	// approve, whether left out at consent or added since, in either catalog
	// mode, so the person knows renewed consent would add them.
	if gate.catalog != nil {
		for _, member := range gate.unapprovedMembers {
			servers = append(servers, metamcp.ConnectionStatusServer{
				Slug:       member.slug,
				Name:       member.name,
				Status:     metamcp.SignInNeedsConsent,
				Detail:     gate.catalog.notApprovedMessage(member.serverID),
				ConnectURL: "",
				Reconnect:  false,
				Outage:     nil,
			})
		}
	}

	// A hidden member outside the approval also says why showing it again
	// will not make it usable.
	for _, member := range gate.hiddenMembers {
		detail := ""
		if gate.catalog != nil {
			if _, unapproved := gate.catalog.approvedMembers([]metaMember{member}); len(unapproved) > 0 {
				detail = gate.catalog.notApprovedMessage(member.serverID)
			}
		}
		servers = append(servers, metamcp.ConnectionStatusServer{
			Slug:       member.slug,
			Name:       member.name,
			Status:     metamcp.SignInHidden,
			Detail:     detail,
			ConnectURL: "",
			Reconnect:  false,
			Outage:     nil,
		})
	}

	payload := metamcp.ConnectionStatusResult{ConnectURL: gate.connectURL, Audience: metamcp.ConnectionStatusAudienceCaller, Servers: servers}
	if gate.agentFix != nil {
		payload.Audience = metamcp.ConnectionStatusAudienceAgentEditors
		payload.ConnectURL = agentConnectURL(*gate, members, servers)
	}
	structured, err := json.Marshal(payload)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize connection_status result").LogError(ctx, logger)
	}

	chunk, err := json.Marshal(contentChunk[string, json.RawMessage]{
		Type:     "text",
		MimeType: nil,
		Text:     payload.Text(),
		Data:     nil,
		Meta:     nil,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "serialize connection_status content").LogError(ctx, logger)
	}
	bs, err := json.Marshal(&result[toolCallResult]{
		ID: req.ID,
		Result: toolCallResult{
			Content:           []json.RawMessage{chunk},
			StructuredContent: structured,
			IsError:           false,
		},
		serverIdentity: serverInfoMetaServer,
		cacheHints:     nil,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize tools/call response").LogError(ctx, logger)
	}
	return bs, nil
}

// withStatusReference adds the reference of a row this check stored to a member reporting a
// problem. Most problems here are read from stored state and store no row, so show none.
func withStatusReference(ctx context.Context, row *metamcp.ConnectionStatusServer) {
	line := contextvalues.ConnectionReferenceLine(ctx)
	if line == "" || row.Status == metamcp.SignInConnected || row.Status == metamcp.SignInNotRequired {
		return
	}
	row.Detail = withReferenceSentence(row.Detail, line)
	if row.Outage != nil {
		row.Outage.Message = withReferenceSentence(row.Outage.Message, line)
	}
}

// withReferenceSentence ends a status text with the reference, as one more sentence.
func withReferenceSentence(text, line string) string {
	if text == "" {
		return line
	}
	return strings.TrimSuffix(text, ".") + ". " + line
}

// agentConnectURL is the agent's sign-in step for the first row it fixes, or
// empty when no row needs it or the page could not be built.
func agentConnectURL(gate metaGateContext, members []metaMember, servers []metamcp.ConnectionStatusServer) string {
	for i, member := range members {
		if servers[i].Reconnect {
			return gate.memberFix(member).url
		}
	}
	return ""
}

// agentDetailNeedsReauth is the row detail of an agent's member whose
// connection is missing or unusable. The status hint carries who reconnects
// it and where, so the row does not repeat them.
const agentDetailNeedsReauth = "needs re-authentication"

// signInRow is a member's connection_status row, named by the caller.
func signInRow(status, detail string, outage *metamcp.ConnectionStatusOutage) metamcp.ConnectionStatusServer {
	return metamcp.ConnectionStatusServer{Slug: "", Name: "", Status: status, Detail: detail, ConnectURL: "", Reconnect: false, Outage: outage}
}

// agentDetailConfiguredOnServer is the row detail of an agent's member that
// needs a credential configured on the server, which the agent's sign-in
// step does not set (serverCredentialMissing).
const agentDetailConfiguredOnServer = "needs a credential configured for it in Speakeasy; ask an admin of the server's project"

// notConnectedRow is a member the caller holds no credential for. On an
// agent gateway, the agent's sign-in step connects one with an OAuth sign-in;
// any other is the server's to fix, which the row says.
func notConnectedRow(gate *metaGateContext, oauthSignIn bool) metamcp.ConnectionStatusServer {
	row := signInRow(metamcp.SignInNotConnected, "", nil)
	if gate.agentFix == nil {
		return row
	}
	row.Reconnect = oauthSignIn
	if !oauthSignIn {
		row.Detail = agentDetailConfiguredOnServer
	}
	return row
}

// memberSignInStatus classifies one member by its own routing rule. A member
// that receives no credential and is bound to no sign-in provider (no derived
// remote_session_issuer) needs no sign-in. A remote member can still receive
// a grant routed by its upstream resource without a derived issuer, so
// routing runs before that shortcut.
func (s *Service) memberSignInStatus(ctx context.Context, logger *slog.Logger, gate *metaGateContext, member metaMember, requiresAuth func(context.Context, metaMember) (bool, error), canReview func(context.Context, uuid.UUID) bool) metamcp.ConnectionStatusServer {
	if gate.catalog != nil {
		// Live discovery checks the approval too, so a refused call never reads as ready.
		approval := s.checkCatalogApproval(ctx, logger, gate, member)
		if approval.changed {
			if approval.remedy == staleChoiceAskAdmin {
				return signInRow(metamcp.SignInActionRequired, approval.message, nil)
			}
			return signInRow(metamcp.SignInNeedsConsent, approval.message, nil)
		}
		if row, ok := s.memberChoiceStatus(ctx, gate, member, approval.err); ok {
			return row
		}
		if gate.catalogRef.Mode == toolfilter.CatalogModeCached {
			if approval.err != nil {
				if _, stale := errors.AsType[memberStaleChoiceError](approval.err); stale {
					return s.staleMemberStatus(ctx, logger, gate, member)
				}
				return signInRow(metamcp.SignInNeedsConsent, memberErrorMessage(approval.err), nil)
			}
			for _, outcome := range gate.catalog.MemberOutcomes {
				if outcome.Slug == member.slug {
					return signInRow(metamcp.SignInVerifiedAtConsent, outcome.Label+". Tool calls check current authorization.", nil)
				}
			}
			return signInRow(metamcp.SignInNeedsConsent, "No recorded consent outcome.", nil)
		}
	}
	if member.backend == metaMemberBackendPlatform {
		return signInRow(metamcp.SignInNotRequired, "", nil)
	}
	if member.backend == metaMemberBackendHosted {
		// The admitted snapshot already has the exact assignment. Token
		// resolution still rechecks it live, so a changed assignment cannot
		// report the newly selected sibling's credential as connected.
		if member.associatedClients == nil || len(member.associatedClients) > 1 {
			return signInRow(metamcp.SignInError, "could not check this server's sign-in", nil)
		}
		if len(member.associatedClients) == 0 {
			id, err := s.hostedRegistration(ctx, gate.organizationID, member.projectID, member.serverID)
			if err != nil {
				logger.WarnContext(ctx, "check live hosted no-upstream state", attr.SlogError(err))
				return signInRow(metamcp.SignInError, "could not check this server's sign-in", nil)
			}
			if id != uuid.Nil {
				return notConnectedRow(gate, true)
			}
			return signInRow(metamcp.SignInNotRequired, "", nil)
		}
		var registrationID uuid.UUID
		for id := range member.associatedClients {
			registrationID = id
		}
		tokens, err := s.resolveMemberTokens(ctx, gate, member)
		if err != nil {
			if row, ok := s.memberChoiceStatus(ctx, gate, member, err); ok {
				return row
			}
			switch {
			case errors.Is(err, remotesessions.ErrClientCredentialMisconfigured), errors.Is(err, remotesessions.ErrClientCredentialUnavailable),
				errors.Is(err, remotesessions.ErrStoredSignInUnreadable), errors.Is(err, remotesessions.ErrRemoteSessionUnavailable):
				return memberFailureSignIn(ctx, *gate, member, metaMemberClientCredentialError(member, err))
			case errors.Is(err, remotesessions.ErrChosenClientUnbound), errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured):
				return signInRow(metamcp.SignInActionRequired, "Ask an administrator to check this server's Client.", nil)
			case errors.Is(err, remotesessions.ErrNoValidToken):
				return notConnectedRow(gate, true)
			default:
				return memberFailureSignIn(ctx, *gate, member, err)
			}
		}
		entry, ok := assignedHostedToken(tokens, registrationID)
		if ok && entry.ClientCredentialErr != nil {
			err := metaMemberClientCredentialError(member, entry.ClientCredentialErr)
			return memberFailureSignIn(ctx, *gate, member, withMemberConnectLink(err, member, gate.memberCallerURL(member)))
		}
		if !ok || entry.Token == "" {
			return notConnectedRow(gate, true)
		}
		return signInRow(metamcp.SignInConnected, "", nil)
	}

	probe := *gate
	probe.chainUpstream = nil
	dial, _, err := s.routeMetaMember(ctx, logger, probe, member, "", false)
	if err != nil {
		if _, stale := errors.AsType[memberStaleChoiceError](err); stale {
			return s.staleMemberStatus(ctx, logger, gate, member)
		}
		if row, ok := s.memberChoiceStatus(ctx, gate, member, err); ok {
			return row
		}
		if gate.caller.kind == gatewayCallerPerson && gate.connectURL != "" && member.authClient != nil && member.authClient.outcome == authClientGap {
			switch member.authClient.reason {
			case authClientReasonAmbiguous, authClientReasonUnmapped, authClientReasonClientGone, authClientReasonClientDeleted, authClientReasonClientDisabled, authClientReasonUnassociated, authClientReasonRegistration, authClientReasonDetached:
				if canReview != nil && canReview(ctx, member.serverID) {
					return signInRow(metamcp.SignInNeedsConsent, "Choose a current connection for this server when you sign in to the gateway.", nil)
				}
			}
		}
		return memberFailureSignIn(ctx, *gate, member, err)
	}
	if !dial.anonymous {
		return signInRow(metamcp.SignInConnected, "", nil)
	}
	if member.remoteSessionIssuerID.Valid {
		return notConnectedRow(gate, dial.oauthSignIn)
	}
	if member.upstreamNoAuth {
		return signInRow(metamcp.SignInNotRequired, "", nil)
	}
	// A member with no derived provider can still require a credential
	// through an enabled auth client, such as a static credential. A call
	// that sends none is refused upstream, so it is not ready.
	required, err := requiresAuth(ctx, member)
	if err != nil {
		logger.ErrorContext(ctx, "check member outbound authentication", attr.SlogError(err))
		return signInRow(metamcp.SignInError, "could not check this server", nil)
	}
	if required {
		return notConnectedRow(gate, dial.oauthSignIn)
	}
	return signInRow(metamcp.SignInNotRequired, "", nil)
}

// memberChoiceStatus offers only a flow that can update this gateway connection.
func (s *Service) memberChoiceStatus(ctx context.Context, gate *metaGateContext, member metaMember, err error) (metamcp.ConnectionStatusServer, bool) {
	if _, missing := errors.AsType[memberChoiceGapError](err); !missing || gate.caller.kind != gatewayCallerPerson {
		var row metamcp.ConnectionStatusServer
		return row, false
	}
	row := signInRow(metamcp.SignInNeedsConsent, memberChoiceReauthorize, nil)
	if link := s.memberChoiceRecoveryURL(ctx, gate, member); link != "" {
		row.ConnectURL = link
		row.Detail = "Connect and approve this server for this gateway session."
	} else if link, needsSetup := s.memberChoiceInitialSignIn(ctx, gate, member); link != "" {
		row.Status = metamcp.SignInNeedsProvider
		row.ConnectURL = link
		row.Detail = memberChoiceProviderInstructions
		if needsSetup {
			row.Detail += " " + memberChoiceNeedsSetup
		}
	} else if needsSetup {
		row.Status = metamcp.SignInActionRequired
		row.Detail = memberChoiceNeedsSetup
	}
	return row, true
}

// assignedHostedToken cannot select an issuer sibling or a resource-qualified
// grant. The registration can appear at most once in an exact resolver result.
func assignedHostedToken(tokens map[uuid.UUID]remotesessions.UpstreamToken, registrationID uuid.UUID) (remotesessions.UpstreamToken, bool) {
	var entry remotesessions.UpstreamToken
	found := false
	if registrationID == uuid.Nil {
		return entry, false
	}
	for _, token := range tokens {
		if token.RemoteSessionClientID != registrationID || token.Resource != "" {
			continue
		}
		if found {
			// A registration belongs to one outbound issuer, the map key used
			// by the resolver. Refuse inconsistent results rather than using
			// either credential.
			var none remotesessions.UpstreamToken
			return none, false
		}
		entry, found = token, true
	}
	return entry, found
}

// memberReviewableAuthChoices loads the consent options lazily for all retryable
// gaps together. Status does not need the picker’s remembered selection.
func (s *Service) memberReviewableAuthChoices(gate *metaGateContext, members []metaMember) func(context.Context, uuid.UUID) bool {
	var reviewable map[uuid.UUID]bool
	return func(ctx context.Context, id uuid.UUID) bool {
		if reviewable != nil {
			return reviewable[id]
		}
		reviewable = make(map[uuid.UUID]bool)
		if gate.authentication == nil || gate.caller.kind != gatewayCallerPerson {
			return false
		}
		var candidates []metaMember
		var ids []uuid.UUID
		for _, member := range members {
			if member.backend != metaMemberBackendProxied || member.authClient == nil || member.authClient.outcome != authClientGap {
				continue
			}
			switch member.authClient.reason {
			case authClientReasonAmbiguous, authClientReasonUnmapped, authClientReasonClientGone, authClientReasonClientDeleted, authClientReasonClientDisabled, authClientReasonUnassociated, authClientReasonRegistration, authClientReasonDetached:
				candidates = append(candidates, member)
				ids = append(ids, member.serverID)
			}
		}
		offers, err := s.configuredAuthOffers(ctx, gate.organizationID, ids)
		if err != nil {
			return false
		}
		for _, member := range candidates {
			for _, offer := range offers[member.serverID].clients {
				// A failed check leaves this option unavailable without
				// suppressing a valid option on this or another server.
				res, err := s.resolveAuthClientChoiceForConsent(ctx, gate.organizationID, member.serverID, member.projectID, offer.AuthClientID.UUID, gate.authentication.subject)
				if err == nil && (res.outcome == authClientResolved || res.outcome == authClientLegacy) {
					reviewable[member.serverID] = true
					break
				}
			}
		}
		return reviewable[id]
	}
}

// memberAuthRequirements reports whether a proxied member offers an enabled
// auth client, so a call carrying no credential cannot succeed. The first
// lookup reads every proxied member in one query; later lookups reuse it.
func (s *Service) memberAuthRequirements(organizationID string, members []metaMember) func(context.Context, metaMember) (bool, error) {
	var required map[uuid.UUID]bool
	var loadErr error
	loaded := false
	return func(ctx context.Context, member metaMember) (bool, error) {
		if member.backend != metaMemberBackendProxied {
			return false, nil
		}
		if !loaded {
			loaded = true
			ids := make([]uuid.UUID, 0, len(members))
			for _, m := range members {
				if m.backend == metaMemberBackendProxied {
					ids = append(ids, m.serverID)
				}
			}
			rows, err := upstreamclientsrepo.New(s.db).ListServerConsentAuthClients(ctx, upstreamclientsrepo.ListServerConsentAuthClientsParams{OrganizationID: organizationID, McpServerIds: ids})
			if err != nil {
				loadErr = fmt.Errorf("list member auth clients: %w", err)
			} else {
				required = make(map[uuid.UUID]bool, len(ids))
				for _, row := range rows {
					required[row.McpServerID] = required[row.McpServerID] || row.RequiresUpstreamAuth
				}
			}
		}
		if loadErr != nil {
			return false, loadErr
		}
		return required[member.serverID], nil
	}
}

type memberNotConnectedError struct{ memberCredentialError }

func (e memberNotConnectedError) Unwrap() error { return e.memberCredentialError }

// memberFailureSignIn keeps an outage from reading as a broken sign-in. On an
// agent gateway, a missing or unusable connection is a row the agent's
// sign-in step fixes.
func memberFailureSignIn(ctx context.Context, gate metaGateContext, member metaMember, err error) metamcp.ConnectionStatusServer {
	if _, notConnected := errors.AsType[memberNotConnectedError](err); notConnected {
		return signInRow(metamcp.SignInNotConnected, "", nil)
	}
	if failure, ok := errors.AsType[memberConnectionError](err); ok && failure.code == mcpconnectionattempts.CodeStoredSignInUnreadable {
		if gate.agentFix != nil {
			row := signInRow(metamcp.SignInError, agentDetailNeedsReauth, nil)
			row.Reconnect = true
			return row
		}
		return signInRow(metamcp.SignInNotConnected, memberErrorMessage(err), nil)
	}
	unavailable, ok := errors.AsType[memberUnavailableError](err)
	if refreshProvenance(err) || (ok && refreshProvenance(unavailable.session)) {
		contextvalues.ClaimRefreshConnectionReference(ctx)
	}
	if !ok {
		if _, reconnect := errors.AsType[agentCredentialError](err); reconnect && gate.agentFix != nil {
			row := signInRow(metamcp.SignInError, agentDetailNeedsReauth, nil)
			row.Reconnect = true
			return row
		}
		return signInRow(metamcp.SignInError, memberErrorMessage(err), nil)
	}
	name := cmp.Or(member.name, member.slug)
	if unavailable.address != guardian.AddressFine {
		return signInRow(metamcp.SignInUnavailable, memberErrorMessage(err), &metamcp.ConnectionStatusOutage{Message: unavailable.address.EndUserMessage(name, guardian.SignInAddress), ReconnectURL: "", NeedsAdmin: true})
	}
	if unavailable.session == nil {
		return signInRow(metamcp.SignInUnavailable, memberErrorMessage(err), &metamcp.ConnectionStatusOutage{Message: name + " isn't available right now. Try again shortly.", ReconnectURL: "", NeedsAdmin: false})
	}
	kind := remotesessions.OutageKindOf(unavailable.session)
	reconnectURL := ""
	if kind == remotesessions.RefreshOutageProvider {
		reconnectURL = gate.memberCallerURL(member)
	}
	return signInRow(metamcp.SignInUnavailable, memberErrorMessage(err), &metamcp.ConnectionStatusOutage{Message: connectionOutageMessage(name, kind, remotesessions.RetryAfter(unavailable.session)), ReconnectURL: reconnectURL, NeedsAdmin: false})
}

// refreshProvenance reports an error known to come from a refresh that wrote its own failed row.
func refreshProvenance(err error) bool {
	return remotesessions.RefreshFailureRecorded(err) || remotesessions.RefreshStepRecorded(err)
}

// connectionOutageMessage says what's down and when to retry, in words for a person.
func connectionOutageMessage(name string, kind remotesessions.RefreshOutageKind, wait time.Duration) string {
	retry := "Try again " + outageWaitWords(wait) + "."
	switch kind {
	case remotesessions.RefreshOutageProvider:
		possessive := name + "'s"
		if strings.HasSuffix(strings.ToLower(name), "s") {
			possessive = name + "'"
		}
		return possessive + " provider isn't available right now. " + retry
	case remotesessions.RefreshOutageTunnel:
		return name + " can't renew its sign-in right now. " + retry + " If it keeps happening, ask your administrator to check that the server and its sign-in provider are running."
	case remotesessions.RefreshOutageNone:
	}
	return name + " can't renew its sign-in right now. " + retry
}

// staleMemberStatus gives a stale choice the call's remedy; the connect page can't fix it.
func (s *Service) staleMemberStatus(ctx context.Context, logger *slog.Logger, gate *metaGateContext, member metaMember) metamcp.ConnectionStatusServer {
	message, remedy := s.staleChoiceMessage(ctx, logger, gate, member)
	if remedy == staleChoiceReconnect || remedy == staleChoiceReconnectThenAdmin {
		return signInRow(metamcp.SignInNeedsConsent, message, nil)
	}
	return signInRow(metamcp.SignInActionRequired, message, nil)
}

func memberErrorMessage(err error) string {
	if memberErr, ok := errors.AsType[*metaMemberError](err); ok {
		return memberErr.message
	}
	return "could not check this server"
}

// handleMetaResourcesList lists the gateway's single UI resource.
func handleMetaResourcesList(ctx context.Context, logger *slog.Logger, req *rawRequest) (json.RawMessage, error) {
	bs, err := json.Marshal(&result[resourcesListResult]{
		ID: req.ID,
		Result: resourcesListResult{Resources: []*resourceListEntry{{
			URI:         metamcp.ConnectionStatusResourceURI,
			Name:        "Gateway sign-in status",
			Description: conv.PtrEmpty("Which member servers you are signed in to."),
			MimeType:    conv.PtrEmpty(metamcp.MCPAppMimeType),
			Meta:        nil,
		}}},
		serverIdentity: serverInfoMetaServer,
		cacheHints:     cacheHintsCallerUniform,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize resources/list response").LogError(ctx, logger)
	}
	return bs, nil
}

// handleMetaResourcesRead serves the static connection_status view. The page
// carries no data; the host delivers the tool result to it.
func handleMetaResourcesRead(ctx context.Context, logger *slog.Logger, req *rawRequest) (json.RawMessage, error) {
	var params resourceReadParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "failed to parse resources/read request").LogError(ctx, logger)
	}
	if !metamcp.IsConnectionStatusResourceURI(params.URI) {
		return nil, oops.E(oops.CodeNotFound, nil, "unknown resource %q", params.URI).LogWarn(ctx, logger)
	}
	bs, err := json.Marshal(&result[resourceReadResult]{
		ID: req.ID,
		Result: resourceReadResult{Contents: []resourceContent{{
			URI:      params.URI,
			Name:     nil,
			MimeType: conv.PtrEmpty(metamcp.MCPAppMimeType),
			Text:     metamcp.ConnectionStatusHTML,
			Blob:     "",
			Meta:     map[string]any{"ui": map[string]any{"prefersBorder": true}},
		}}},
		serverIdentity: serverInfoMetaServer,
		cacheHints:     cacheHintsCallerUniform,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to serialize resources/read response").LogError(ctx, logger)
	}
	return bs, nil
}
