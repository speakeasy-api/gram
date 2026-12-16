// Per-card consent actions do not consume challenges. Delegation retry and
// account switch consume and rotate the challenge; approve/deny remain the
// only grant-minting actions.

package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/hiddenmcpservers"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpaccess"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// consentActionFormMaxBytes caps a consent card action's form body. The form
// carries a handful of short fields; 16 KiB leaves room without letting one
// request hold a large buffer.
const consentActionFormMaxBytes = 16 << 10 // 16 KiB

// consentActionFormErrorKey retains the first parse failure when the route
// wrapper reads the action to choose a response format. ParseForm caches values
// but does not repeat its error on subsequent calls.
type consentActionFormErrorKey struct{}

func parseConsentActionForm(w http.ResponseWriter, r *http.Request) error {
	if err, ok := r.Context().Value(consentActionFormErrorKey{}).(error); ok {
		return err
	}
	r.Body = http.MaxBytesReader(w, r.Body, consentActionFormMaxBytes)
	if err := r.ParseForm(); err != nil {
		return fmt.Errorf("parse consent action form: %w", err)
	}
	return nil
}

// HandleConsentAction serves `POST /mcp/{mcpSlug}/connect/remote-session`.
func (s *Service) HandleConsentAction(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	mcpSlug := chi.URLParam(r, "mcpSlug")
	if mcpSlug == "" {
		return oops.E(oops.CodeBadRequest, nil, "an mcp slug must be provided").LogError(ctx, s.logger)
	}
	logger := s.logger.With(attr.SlogToolsetMCPSlug(mcpSlug))
	endpoint, err := s.LoadResolvedMcpEndpointBySlug(ctx, logger, mcpSlug, mcproute.MCP)
	if err != nil {
		return err
	}
	return s.ServeConsentAction(w, r, endpoint)
}

// ServeConsentAction is the post-resolution handler.
func (s *Service) ServeConsentAction(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) (retErr error) {
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger)

	if r.Method != http.MethodPost {
		return oops.E(oops.CodeBadRequest, nil, "method not allowed").LogError(ctx, logger)
	}
	if err := parseConsentActionForm(w, r); err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to parse form").LogError(ctx, logger)
	}

	stateID := r.PostForm.Get("state")
	if stateID == "" {
		return fmt.Errorf("validate consent request: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "state is required").LogError(ctx, logger), oauthui.ReasonInvalidLink))
	}

	// Plain Get: card actions must not consume the state the approve POST needs;
	// the ones that do take it themselves.
	challengeState, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			if switched := s.switchedConsentError(ctx, logger, endpoint, stateID); switched != nil {
				return switched
			}
		}
		return consentChallengeCacheError(ctx, logger, err)
	}
	if challengeState.FirstParty {
		defer func() { retErr = s.firstPartyBrowserError(retErr, challengeState.connectionPopup()) }()
	}
	if err := validateChallengeBrowser(r, challengeState, false); err != nil {
		return s.consentBrowserError(r, endpoint, challengeState, err)
	}
	logger = logger.With(attr.SlogOAuthFlowID(challengeState.FlowID))
	if err := endpoint.ValidateChallenge(ctx, challengeState.Endpoint, challengeState.UserSessionIssuerID); err != nil {
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug, mcpmetrics.OAuthFlowStageConsent)
		}
		return oauthAuthorityError(err).LogError(ctx, logger)
	}
	if challengeState.CSRFToken == "" || subtle.ConstantTimeCompare([]byte(r.PostForm.Get("csrf_token")), []byte(challengeState.CSRFToken)) != 1 {
		return oops.E(oops.CodeBadRequest, nil, "invalid consent csrf token").LogWarn(ctx, logger)
	}
	if challengeState.Subject == nil || challengeState.Subject.IsZero() {
		return oops.E(oops.CodeBadRequest, nil, "authn challenge subject is not resolved").LogWarn(ctx, logger)
	}
	// Revalidate private authority before retry consumes state or card actions
	// read or mutate credentials; the resolved endpoint can already be stale.
	if err := endpoint.ValidateLiveChallenge(ctx, s.db, challengeState.Endpoint); err != nil {
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug, mcpmetrics.OAuthFlowStageConsent)
		}
		return oauthAuthorityError(err).LogError(ctx, logger)
	}
	action := r.PostForm.Get("action")
	switchAccount := action == consentActionSwitchAccount
	if endpoint.MetaMcpServerID.Valid && (action == "identity_chaining_check" || action == "validate" || switchAccount) {
		lockedDown, err := s.endpointCustomDomainLockdown(ctx, logger, endpoint)
		if err != nil {
			return err
		}
		if lockedDown {
			return oops.E(oops.CodeForbidden, nil, "Start authorization from this gateway's custom domain to approve access.").LogWarn(ctx, logger)
		}
	}
	subject := *challengeState.Subject
	if switchAccount {
		return s.switchSignInAccount(w, r, endpoint, challengeState)
	}

	switch r.PostForm.Get("action") {
	case "agent_connections", "agent_attach", "agent_detach":
		return s.serveConsentAgentConnections(w, r, endpoint, challengeState)
	case "retry_delegation":
		return s.retryFederatedDelegation(w, r, endpoint, challengeState)
	case "identity_chaining_check":
		return s.serveIdentityChainingCheck(w, r, endpoint, challengeState)
	case "hide_server", "show_server":
		return s.serveConsentHideServer(w, r, endpoint, challengeState, stateID)
	}

	// A card on a gateway server's connect page posts that server, so every
	// action returns the user to the page they acted on.
	focusServer := r.PostForm.Get("server")
	if len(focusServer) > maxFocusServerLength {
		return oops.E(oops.CodeBadRequest, nil, "server is too long").LogError(ctx, logger)
	}
	backURL := endpoint.consentPath() + "?state=" + url.QueryEscape(stateID)
	if focusServer != "" {
		backURL += "&server=" + url.QueryEscape(focusServer)
	}
	// A connect from a page rendered before access was removed returns to the
	// page, which now says why.
	var access consentAccessDecision
	if action == "connect" {
		access = s.decideConsentAccess(ctx, logger, endpoint, challengeState, consentApproves(challengeState, focusServer))
		if access.deniesPersonalConnect() {
			http.Redirect(w, r, backURL, http.StatusSeeOther)
			return nil
		}
	}

	// offered maps each registration the endpoint offers through a typed auth
	// client to the project it is served in. Actions on those run from that
	// offer, which authorizes them whether or not the sign-in links the
	// registration; hosted sign-in uses the exact server association.
	bound, offered, err := s.listEndpointClientsAndRegistrations(ctx, endpoint, challengeState)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list Clients").LogError(ctx, logger)
	}
	clients := subjectConnectedClients(bound)

	// The posted client_id is only a lookup key; the acted-on client is
	// re-resolved through the endpoint's current bindings so a crafted form
	// cannot reach a client this MCP server is not bound to.
	resolveClient := func() (*remotesessions.Client, error) {
		clientID, perr := uuid.Parse(r.PostForm.Get("client_id"))
		if perr != nil {
			return nil, oops.E(oops.CodeBadRequest, perr, "invalid client_id").LogError(ctx, logger)
		}
		if client := findConsentClient(clients, clientID); client != nil {
			return client, nil
		}
		return nil, oops.E(oops.CodeBadRequest, nil, "unknown Client for this MCP server").LogError(ctx, logger)
	}

	switch r.PostForm.Get("action") {
	case "connect":
		client, cerr := resolveClient()
		if cerr != nil {
			return cerr
		}
		// A click from a page rendered before the state changed returns to the
		// page, which now shows why it can't connect.
		row := r.PostForm.Get("row")
		if len(row) > maxFocusServerLength {
			return oops.E(oops.CodeBadRequest, nil, "row is too long").LogError(ctx, logger)
		}
		blocked, err := s.connectBlockedNow(ctx, logger, endpoint, challengeState, access, client.ID, focusServer, row)
		if err != nil {
			return err
		}
		if blocked {
			http.Redirect(w, r, backURL, http.StatusSeeOther)
			return nil
		}
		challengeURL, hop, berr := s.buildRemoteConnectURL(r, logger, endpoint, challengeState, *client, bound, focusServer)
		if berr != nil {
			return berr
		}
		if hop {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		http.Redirect(w, r, challengeURL, http.StatusSeeOther)
		return nil

	case "disconnect":
		client, cerr := resolveClient()
		if cerr != nil {
			return cerr
		}
		// No matching grant is an idempotent no-op. Only a typed offer can
		// authorize disconnecting this subject’s grant across issuers.
		var derr error
		if projectID, ok := offered[client.ID]; ok {
			_, derr = s.remoteChallengeMgr.DisconnectAuthClientRemoteSession(ctx, subject, projectID, endpoint.OrganizationID, client.ID)
		} else {
			_, derr = s.remoteChallengeMgr.DisconnectRemoteSession(ctx, subject, endpoint.clientProjectID(*client), endpoint.OrganizationID, endpoint.UserSessionIssuerID, client.ID)
		}
		if derr != nil {
			return oops.E(oops.CodeUnexpected, derr, "disconnect Authorization Server session").LogError(ctx, logger)
		}
		// Latch auto-connect off. Without this the redirect back to the consent
		// page would see a single disconnected card and immediately bounce the
		// user into the provider again, making disconnect impossible to
		// complete.
		//
		// CompareAndSwap, not Store: this handler read the challenge with a
		// plain Get, so the approve POST may have consumed it since. A Store
		// would put the consumed challenge back and let a replayed approval
		// mint a second grant against it. A lost swap means the challenge
		// moved on, which is not a reason to fail the disconnect that already
		// succeeded.
		if !challengeState.AutoConnectDone {
			latched := challengeState
			latched.AutoConnectDone = true
			if _, err := s.authnChallengeCache.CompareAndSwap(ctx, challengeState, latched); err != nil {
				logger.WarnContext(ctx, "latch auto-connect off after disconnect", attr.SlogError(err))
			}
		}
		http.Redirect(w, r, backURL, http.StatusSeeOther)
		return nil

	case "refresh":
		client, cerr := resolveClient()
		if cerr != nil {
			return cerr
		}
		var result remotesessions.RefreshResult
		var refreshErr error
		if projectID, ok := offered[client.ID]; ok {
			result, refreshErr = s.remoteChallengeMgr.RefreshAuthClientRemoteSession(ctx, consentRefreshAttribution(s.aiCatalog.SnapshotFor(ctx), r, endpoint, challengeState), subject, projectID, endpoint.OrganizationID, client.ID)
		} else {
			result, refreshErr = s.remoteChallengeMgr.RefreshRemoteSession(
				ctx,
				consentRefreshAttribution(s.aiCatalog.SnapshotFor(ctx), r, endpoint, challengeState),
				subject,
				endpoint.clientProjectID(*client),
				endpoint.OrganizationID,
				endpoint.UserSessionIssuerID,
				client.ID,
			)
		}
		if refreshErr != nil {
			switch {
			case errors.Is(refreshErr, remotesessions.ErrRemoteSessionUnavailable):
				logger.WarnContext(ctx, "manual refresh did not finish", attr.SlogError(refreshErr))
				http.Redirect(w, r, backURL+"&refresh_unavailable="+url.QueryEscape(client.ID.String()), http.StatusSeeOther)
				return nil
			case remotesessions.StoredTokenUnreadable(refreshErr):
				logger.WarnContext(ctx, "manual refresh found an unreadable stored sign-in", attr.SlogError(refreshErr))
				http.Redirect(w, r, backURL+"&refresh_reconnect="+url.QueryEscape(client.ID.String()), http.StatusSeeOther)
				return nil
			case remotesessions.RefreshFoundDeadGrant(refreshErr):
				logger.WarnContext(ctx, "manual refresh found a dead sign-in", attr.SlogError(refreshErr))
				// Saved consent's short page has no cards to show the notice on.
				http.Redirect(w, r, backURL+"&consent=required&refresh_reconnect="+url.QueryEscape(client.ID.String()), http.StatusSeeOther)
				return nil
			case errors.Is(refreshErr, remotesessions.ErrRemoteSessionNotRefreshable):
				return oops.E(oops.CodeBadRequest, refreshErr, "Reconnect this service before refreshing it.").LogWarn(ctx, logger)
			default:
				if tokenRefreshErr, ok := errors.AsType[*remotesessions.TokenRefreshError](refreshErr); ok {
					return oops.E(oops.CodeBadRequest, refreshErr, "Unable to refresh: %s", tokenRefreshErr.Reason).LogWarn(ctx, logger)
				}
				return oops.E(oops.CodeUnexpected, refreshErr, "refresh Authorization Server session").LogError(ctx, logger)
			}
		}
		if result.Outcome == remotesessionmetrics.RefreshOutcomeSessionInactive {
			return oops.E(oops.CodeBadRequest, nil, "Reconnect this service before refreshing it.").LogWarn(ctx, logger)
		}
		http.Redirect(w, r, backURL, http.StatusSeeOther)
		return nil

	case "validate":
		client, cerr := resolveClient()
		if cerr != nil {
			return cerr
		}
		err := s.validateRemoteSession(ctx, r, logger, endpoint, challengeState, *client, offered)
		// A notice lives on the cards, which saved consent's short page doesn't show.
		noticeURL := backURL + "&consent=required"
		switch {
		case errors.Is(err, errValidationRateLimited):
			http.Redirect(w, r, noticeURL+"&validate_limited="+url.QueryEscape(client.ID.String()), http.StatusSeeOther)
			return nil
		case errors.Is(err, errRemoteSessionNoUsableCredential):
			notice := ""
			if kind := noUsableCredentialNotice(ctx, err); kind != verifyNoticeSignIn {
				notice = "&validate_notice=" + url.QueryEscape(string(kind))
			}
			http.Redirect(w, r, noticeURL+"&validate_failed="+url.QueryEscape(client.ID.String())+notice, http.StatusSeeOther)
			return nil
		case errors.Is(err, errValidationUnfinished):
			http.Redirect(w, r, backURL+"&validate_unfinished="+url.QueryEscape(client.ID.String()), http.StatusSeeOther)
			return nil
		case err != nil:
			switch {
			case errors.Is(err, errAuthClientNoAccess):
				logger.WarnContext(ctx, "verify refused: no access to this connection", attr.SlogError(err))
			case mcpaccess.IsServerPermissionDenied(err):
				logger.WarnContext(ctx, "verify refused: no access to this server", attr.SlogError(err))
			}
			return checkFailureBrowserError(ctx, err)
		}
		http.Redirect(w, r, backURL, http.StatusSeeOther)
		return nil

	case "set_auto_refresh":
		// Posted only by pages rendered before auto refresh became always on.
		http.Redirect(w, r, backURL, http.StatusSeeOther)
		return nil

	default:
		return oops.E(oops.CodeBadRequest, nil, `action must be "connect", "refresh", "validate", "disconnect", "retry_delegation", or "identity_chaining_check"`).LogError(ctx, logger)
	}
}

// connectBlockedNow decides again, on fresh state, whether connecting
// clientID can work for this person, as the page decided its button. row is
// the gateway row whose Connect was clicked, judged like its server's page.
func (s *Service) connectBlockedNow(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, access consentAccessDecision, clientID uuid.UUID, focusServer, row string) (bool, error) {
	// Unknown state blocks nothing; starting the sign-in checks it again.
	cards, err := s.buildRemoteSessionCards(ctx, endpoint, challengeState, false, nil)
	cardsRead := err == nil
	if err != nil {
		logger.WarnContext(ctx, "read cards to check connect", attr.SlogError(err))
		cards = nil
	}
	var auth *consentServerAuth
	targeted := false
	if endpoint.MetaMcpServerID.Valid {
		target := focusServer
		if target == "" {
			target = row
		}
		view, focused, err := s.gatewayConsent(ctx, endpoint, challengeState, cards, target, access.members, focusServer)
		switch {
		case err != nil && focusServer != "":
			return false, oops.E(oops.CodeUnavailable, err, "read hosted member setup").LogError(ctx, logger)
		case err != nil:
			logger.WarnContext(ctx, "read gateway servers to check connect", attr.SlogError(err))
			return false, nil
		}
		switch {
		case target != "" && view.Focus == nil:
			// The server the click was for is gone from this person's list.
			return true, nil
		case view.Focus != nil && !view.Focus.Hidden && view.Focus.HostedSetupNotice() != "":
			return true, nil
		case view.Focus != nil:
			cards, auth, targeted = focused, view.focusAuth, cardsRead
		case target == "":
			// The gateway's own page connects from its rows: blocked only when every row offering it is.
			offered := false
			for _, server := range view.Servers {
				if server.ConnectClientID != clientID.String() {
					continue
				}
				if !view.blocks[server.Slug].Blocked() {
					return false, nil
				}
				offered = true
			}
			if offered {
				return true, nil
			}
		}
	} else if auth, err = s.directConsentAuthChoice(ctx, endpoint, challengeState, cards, uuid.Nil); err != nil {
		logger.WarnContext(ctx, "read credential choices", attr.SlogError(err))
		auth = nil
	}
	for _, card := range cards {
		if card.ClientID == clientID.String() {
			return connectBlock(card, auth, access).Blocked(), nil
		}
	}
	// A server that no longer signs in through this service can't connect it.
	return targeted, nil
}

// hostedLoginPlacement selects an admitted hosted server, not an issuer-wide
// registration. A gateway shared registration must identify one live member.
func (s *Service) hostedLoginPlacement(ctx context.Context, endpoint *ResolvedMcpEndpoint, challenge AuthnChallengeState, client remotesessions.Client, focusServer string) (*remotesessions.HostedPlacement, error) {
	if endpoint.ToolsetID.Valid {
		if !endpoint.McpServerID.Valid {
			return nil, remotesessions.ErrTypedAuthorizationChanged
		}
		id, err := s.hostedRegistration(ctx, endpoint.OrganizationID, endpoint.ProjectID, endpoint.McpServerID.UUID)
		if errors.Is(err, remotesessions.ErrRemoteSessionMisconfigured) || errors.Is(err, pgx.ErrNoRows) || (err == nil && id != client.ID) {
			return nil, remotesessions.ErrTypedAuthorizationChanged
		}
		if err != nil {
			return nil, err
		}
		return &remotesessions.HostedPlacement{AssociationID: uuid.Nil, OrganizationID: endpoint.OrganizationID, ProjectID: endpoint.ProjectID, ServerID: endpoint.McpServerID.UUID, RemoteSessionClientID: client.ID, GatewayProjectID: uuid.Nil, OAuthClientID: challenge.ClientID}, nil
	}
	if !endpoint.isGateway() {
		return nil, nil
	}
	members, err := s.consentSubjectMembers(ctx, endpoint, challenge)
	if err != nil {
		return nil, err
	}
	var placement *remotesessions.HostedPlacement
	for _, member := range members {
		if member.backend != metaMemberBackendHosted || (focusServer != "" && member.slug != focusServer) {
			continue
		}
		if len(member.associatedClients) != 1 || !member.associatedClients[client.ID] {
			if focusServer != "" {
				return nil, remotesessions.ErrTypedAuthorizationChanged
			}
			continue
		}
		if placement != nil {
			return nil, remotesessions.ErrTypedAuthorizationConfiguration
		}
		placement = &remotesessions.HostedPlacement{AssociationID: uuid.Nil, OrganizationID: endpoint.OrganizationID, ProjectID: member.projectID, ServerID: member.serverID, RemoteSessionClientID: client.ID, GatewayProjectID: endpoint.ProjectID, OAuthClientID: challenge.ClientID}
	}
	return placement, nil
}

// connectSignIn is what a connect of a client signs in to.
type connectSignIn struct {
	hostedPlacement *remotesessions.HostedPlacement
	resource        string
	member          chosenMetaMember
	claimed         bool
	typed           *remotesessions.TypedAuthorization
}

// signInStage is the step of selectConnectSignIn that failed.
type signInStage int

const (
	signInStageSubject signInStage = iota
	signInStageServer
	signInStageTyped
)

// selectConnectSignIn picks the server a connect of client signs in to, as the login does. focusServer is
// the server the connect form posts. The consent page asks it too, so its Connect and the login agree.
func (s *Service) selectConnectSignIn(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, client remotesessions.Client, focusServer string) (connectSignIn, signInStage, error) {
	out := connectSignIn{hostedPlacement: nil, resource: "", member: chosenMetaMember{serverID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}, projectID: uuid.Nil}, claimed: false, typed: nil}
	// Resolve a stored gateway's proxied resource before falling back to a
	// hosted member, unless consent explicitly identifies that hosted member.
	var err error
	if focusServer != "" || endpoint.ToolsetID.Valid {
		out.hostedPlacement, err = s.hostedLoginPlacement(ctx, endpoint, challengeState, client, focusServer)
	}
	if err == nil && out.hostedPlacement == nil && endpoint.MetaMcpServerID.Valid {
		// Member visibility is judged against the consent subject, as the runtime
		// request the minted session will make will be.
		memberCtx, cerr := s.contextForSessionSubject(ctx, endpoint, *challengeState.Subject, "consent:"+challengeState.ID, challengeState.ClientID)
		if cerr != nil {
			return out, signInStageSubject, cerr
		}
		out.resource, out.member, out.claimed, err = s.resolveMetaMemberResource(memberCtx, logger, endpoint, client)
	}
	// An ambiguous proxied claim must not fall through to another server.
	if err == nil && out.hostedPlacement == nil && !out.claimed && focusServer == "" && endpoint.MetaMcpServerID.Valid {
		out.hostedPlacement, err = s.hostedLoginPlacement(ctx, endpoint, challengeState, client, "")
	}
	if err != nil {
		return out, signInStageServer, err
	}
	// A hosted toolset uses its server's placed registration, just like the
	// hosted runtime. Only a proxied login is authorized by a typed offer.
	if out.hostedPlacement == nil {
		out.typed, err = s.remoteLoginTypedAuthorization(ctx, endpoint, challengeState, client, out.member)
		if errors.Is(err, errTypedLoginNotOffered) && endpoint.IsOrganizationGateway() && focusServer == "" {
			out.hostedPlacement, err = s.hostedLoginPlacement(ctx, endpoint, challengeState, client, "")
			if err == nil && out.hostedPlacement == nil {
				err = errTypedLoginNotOffered
			}
		}
	}
	if err != nil {
		return out, signInStageTyped, err
	}
	return out, signInStageTyped, nil
}

// buildRemoteConnectURL builds the upstream authorization URL for one outbound
// session client. Shared by the page's explicit Connect action and by the
// consent page's auto-connect, so both legs resolve the upstream resource
// identically — an auto-connect that qualified the credential differently from
// a manual one would mint a session the runtime then rejects. hop reports a
// URL to the remote login browser hop rather than the outbound provider.
// bound is every client bound to the endpoint, self clients included, since
// each one's upstream decides what client may claim.
func (s *Service) buildRemoteConnectURL(
	r *http.Request,
	logger *slog.Logger,
	endpoint *ResolvedMcpEndpoint,
	challengeState AuthnChallengeState,
	client remotesessions.Client,
	bound []remotesessions.Client,
	focusServer string,
) (string, bool, error) {
	ctx := r.Context()
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(s.aiCatalog.SnapshotFor(ctx), challengeState.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepProviderSignIn,
		mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Provider(client.IssuerURL), mcpconnectionattempts.RemoteSessionClient(client.ID), mcpconnectionattempts.Subject(challengeState.Subject))
	t.Attach(challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint))
	defer t.Finish(ctx)
	// The upstream callback returns to the consent page.
	consentURL, err := s.remoteLoginConsentURL(endpoint, challengeState)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return "", false, oops.E(oops.CodeUnexpected, err, "build consent URL").LogError(ctx, logger)
	}
	target, stage, err := s.selectConnectSignIn(ctx, logger, endpoint, challengeState, client, focusServer)
	switch {
	case err == nil:
	case stage == signInStageSubject:
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return "", false, oops.E(oops.CodeUnexpected, err, "stamp consent subject context").LogError(ctx, logger)
	// ErrTypedAuthorizationChanged wraps ErrTypedAuthorizationDenied, so a
	// stale selection must be matched first.
	case stage == signInStageServer && errors.Is(err, remotesessions.ErrTypedAuthorizationChanged):
		t.Refuse(ctx, remotesessions.TypedAuthorizationHappened(err))
		return "", false, oops.E(oops.CodeConflict, err, "server Authorization Server configuration changed; refresh and try again").LogWarn(ctx, logger)
	case stage == signInStageServer && errors.Is(err, remotesessions.ErrTypedAuthorizationDenied):
		t.Refuse(ctx, remotesessions.TypedAuthorizationHappened(err))
		return "", false, fmt.Errorf("start remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, err, "connection is not authorized for this server").LogWarn(ctx, logger), remotesessions.TypedAuthorizationReason(err)))
	case stage == signInStageServer:
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return "", false, oops.E(oops.CodeUnexpected, err, "select Authorization Server for sign-in").LogError(ctx, logger)
	case errors.Is(err, remotesessions.ErrTypedAuthorizationDenied):
		t.Refuse(ctx, remotesessions.TypedAuthorizationHappened(err))
		return "", false, fmt.Errorf("start remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, err, "connection is not authorized").LogWarn(ctx, logger), typedLoginReason(err)))
	default:
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return "", false, oops.E(oops.CodeUnexpected, err, "resolve typed connection authorization").LogError(ctx, logger)
	}
	hostedPlacement, clientResource, resourceMember, claimedByMember, typedAuthorization := target.hostedPlacement, target.resource, target.member, target.claimed, target.typed
	// The login runs in the client's own project. An organization-level client
	// on an organization gateway belongs to none, so it runs in the project of
	// the member it was qualified to, whose resource the login reads.
	loginProjectID := endpoint.clientProjectID(client)
	if loginProjectID == uuid.Nil && resourceMember.serverID.Valid {
		loginProjectID = resourceMember.projectID
	}
	if hostedPlacement != nil {
		loginProjectID = hostedPlacement.ProjectID
		resourceMember = chosenMetaMember{serverID: uuid.NullUUID{UUID: hostedPlacement.ServerID, Valid: true}, projectID: loginProjectID}
		// The hosted toolset has no upstream MCP resource. Do not derive a
		// destination from other servers or registrations on the same issuer.
		clientResource = ""
	} else if typedAuthorization != nil {
		loginProjectID = typedAuthorization.ProjectID
		if !claimedByMember {
			clientResource, err = s.typedLoginResource(ctx, typedAuthorization)
			if err == nil && !endpoint.McpServerID.Valid {
				resourceMember = chosenMetaMember{serverID: uuid.NullUUID{UUID: typedAuthorization.ServerID, Valid: true}, projectID: loginProjectID}
			}
		}
	} else if !claimedByMember {
		// Non-server sign-ins keep their existing resource policy.
		boundIDs := make([]uuid.UUID, 0, len(bound))
		for i := range bound {
			boundIDs = append(boundIDs, bound[i].ID)
		}
		clientResource, err = s.remoteChallengeMgr.ResourceForClientAtUpstream(ctx, endpoint.OrganizationID, client.ID, boundIDs, endpoint.UpstreamResource)
	}
	if err != nil {
		if errors.Is(err, remotesessions.ErrTypedAuthorizationChanged) {
			// Authorization passed above; the posted choice no longer names a
			// live upstream resource. Treat it as stale input, not denied access.
			t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
			return "", false, oops.E(oops.CodeBadRequest, err, "connection changed; reload the consent page").LogWarn(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return "", false, oops.E(oops.CodeUnexpected, err, "derive client resource for the Authorization Server").LogError(ctx, logger)
	}

	consentServer := focusServer
	if challengeState.CodeReconnect.catalogPending() {
		// Provider callbacks must return to the full catalog review, not a
		// focused connect page. This does not change the selected server.
		consentServer = ""
	}
	parent := remotesessions.ParentChallenge{
		TypedAuthorization:  typedAuthorization,
		HostedPlacement:     hostedPlacement,
		ConnectionPopup:     challengeState.connectionPopup(),
		ID:                  challengeState.ID,
		ProjectID:           loginProjectID,
		OrganizationID:      endpoint.OrganizationID,
		UserSessionIssuerID: endpoint.UserSessionIssuerID,
		Subject:             challengeState.Subject,
		McpSlug:             endpoint.Slug,
		RouteBase:           endpoint.RouteBase,
		McpServerID:         endpoint.McpServerID,
		MetaMcpServerID:     endpoint.MetaMcpServerID,
		ResourceMcpServerID: resourceMember.serverID,
		FinalRedirectURI:    "",
		ConsentURL:          consentURL,
		ConsentServer:       consentServer,
		Resource:            clientResource,
		Authority:           challengeState.Endpoint.Authority,
		BrowserCookieID:     "",
		BrowserHash:         "",
		Attempt:             challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint),
		ClientRequest:       mcpconnectionattempts.FromRequest(r),
		ClientName:          s.forwardedClientName(ctx, logger, endpoint, challengeState, client),
	}
	confirmConsentURL := ""
	if challengeState.remoteLoginConfirmOnConsent() {
		confirmConsentURL, err = s.challengeConsentURL(endpoint, challengeState)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return "", false, oops.E(oops.CodeUnexpected, err, "build remote login confirmation URL").LogError(ctx, logger)
		}
	}
	challengeURL, hop, berr := s.startRemoteLogin(ctx, challengeState, s.remoteChallengeMgr.RemoteLoginCallbackOrigin(client), confirmConsentURL, parent, func(parent remotesessions.ParentChallenge) (string, error) {
		return s.remoteChallengeMgr.BuildAuthorizationUrl(ctx, parent, client)
	})
	if errors.Is(berr, remotesessions.ErrIssuerNoAuthorizationEndpoint) {
		t.Refuse(ctx, mcpconnectionattempts.CodeUpstreamSignInNotSetUp)
		return "", false, oops.E(oops.CodeBadRequest, berr, "This service doesn't support signing in from Speakeasy.").LogWarn(ctx, logger)
	}
	if errors.Is(berr, remotesessions.ErrTypedAuthorizationDenied) {
		t.Refuse(ctx, remotesessions.TypedAuthorizationHappened(berr))
		return "", false, fmt.Errorf("start remote login: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, berr, "connection changed; reload the consent page").LogWarn(ctx, logger), remotesessions.TypedAuthorizationReason(berr)))
	}
	if berr != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return "", false, oops.E(oops.CodeUnexpected, berr, "build authorization url").LogError(ctx, logger)
	}
	t.Continue()
	return challengeURL, hop, nil
}

// findConsentClient picks the endpoint's client with the given id, or nil.
func findConsentClient(clients []remotesessions.Client, id uuid.UUID) *remotesessions.Client {
	for i := range clients {
		if clients[i].ID == id {
			return &clients[i]
		}
	}
	return nil
}

// serveConsentHideServer hides or shows a gateway server the subject is admitted to.
func (s *Service) serveConsentHideServer(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, stateID string) error {
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger).With(attr.SlogOAuthFlowID(challengeState.FlowID))
	if !endpoint.MetaMcpServerID.Valid {
		return oops.E(oops.CodeBadRequest, nil, "only gateway servers can be hidden").LogWarn(ctx, logger)
	}
	subject := *challengeState.Subject
	if subject.Kind != urn.SessionSubjectKindUser {
		return oops.E(oops.CodeBadRequest, nil, "only a signed-in person can hide servers").LogWarn(ctx, logger)
	}
	serverID, err := uuid.Parse(r.PostForm.Get("server_id"))
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid server_id").LogWarn(ctx, logger)
	}
	members, err := s.consentSubjectMembers(ctx, endpoint, challengeState)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "resolve gateway members").LogError(ctx, logger)
	}
	if !slices.ContainsFunc(members, func(member metaMember) bool { return member.serverID == serverID }) {
		return oops.E(oops.CodeBadRequest, nil, "unknown server for this gateway").LogWarn(ctx, logger)
	}
	if r.PostForm.Get("action") == "hide_server" {
		err = hiddenmcpservers.Hide(ctx, s.db, endpoint.OrganizationID, subject.ID, serverID)
	} else {
		err = hiddenmcpservers.Unhide(ctx, s.db, endpoint.OrganizationID, subject.ID, serverID)
	}
	switch {
	case errors.Is(err, hiddenmcpservers.ErrServerNotFound):
		return oops.E(oops.CodeBadRequest, err, "unknown server for this gateway").LogWarn(ctx, logger)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "update hidden server").LogError(ctx, logger)
	}
	// The page script updates the list in place; a plain form post returns
	// to the page.
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	http.Redirect(w, r, endpoint.consentPath()+"?state="+url.QueryEscape(stateID), http.StatusSeeOther)
	return nil
}

// forwardedClientName is empty except for anonymous sign-ins, the only ones with a grant per client.
func (s *Service) forwardedClientName(ctx context.Context, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, client remotesessions.Client) string {
	if !client.ForwardClientName || challengeState.ClientID == "" ||
		challengeState.Subject == nil || challengeState.Subject.Kind != urn.SessionSubjectKindAnonymous {
		return ""
	}
	row, err := s.resolveUserSessionClient(ctx, logger, endpoint, s.aiCatalog.SnapshotFor(ctx), challengeState.ClientID, lookupClientOnly)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "mcp client to forward the name of not found", attr.SlogError(err))
		return ""
	case err != nil:
		logger.WarnContext(ctx, "resolve mcp client name to forward", attr.SlogError(err))
		return ""
	}
	return row.ClientName
}

// typedLoginReason keeps a connection the server doesn't offer off the no-access page.
func typedLoginReason(err error) oauthui.Reason {
	if errors.Is(err, errTypedLoginNotOffered) {
		return oauthui.ReasonConnectionNotAllowed
	}
	return remotesessions.TypedAuthorizationReason(err)
}
