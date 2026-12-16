package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/principalcredential"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// connectionRecoveryRoute serves the link a person gets to connect their
	// own account for a turn that acts for them.
	connectionRecoveryRoute = "/mcp/connection_recovery/{token}"
	connectionRecoveryPath  = "/mcp/connection_recovery/"

	// connectionRecoveryDonePath is where the outbound login returns once the
	// connection is stored.
	connectionRecoveryDonePath = "/mcp/connection_recovery_done"
)

// connectionRecovery is one link to connect a person's own account through an
// auth client, bound to that person, the organization and the client. The
// link entry is keyed by its token and used once to start a login; the login
// entry is keyed by the login's parent id and checked again when the login
// completes. Neither changes what the assistant chose.
type connectionRecovery struct {
	ID                  string    `json:"id"`
	OrganizationID      string    `json:"organization_id"`
	UserID              string    `json:"user_id"`
	ProjectID           uuid.UUID `json:"project_id"`
	UserSessionIssuerID uuid.UUID `json:"user_session_issuer_id"`
	McpServerID         uuid.UUID `json:"mcp_server_id"`
	McpSlug             string    `json:"mcp_slug"`
	// UpstreamResource is the server's upstream, which the link's registration
	// uses as its resource for this exact offer.
	UpstreamResource string    `json:"upstream_resource,omitempty"`
	ServerName       string    `json:"server_name"`
	AuthClientID     uuid.UUID `json:"auth_client_id"`
	RegistrationID   uuid.UUID `json:"registration_id"`
	CreatedAt        time.Time `json:"created_at"`
	// BrowserCookieID and BrowserHash bind a login entry to the browser that
	// started it: its callback must carry the host-only cookie they name.
	// BrowserHop records that the cookie was set on another callback host
	// through the remote login browser hop, whose confirm stop the same
	// browser must also have passed.
	BrowserCookieID string `json:"browser_cookie_id,omitempty"`
	BrowserHash     string `json:"browser_hash,omitempty"`
	BrowserHop      bool   `json:"browser_hop,omitempty"`
}

var _ cache.CacheableObject[connectionRecovery] = (*connectionRecovery)(nil)

func (c connectionRecovery) CacheKey() string   { return "connectionRecovery:" + c.ID }
func (c connectionRecovery) TTL() time.Duration { return 15 * time.Minute }

func (c connectionRecovery) expired() bool {
	return c.CreatedAt.IsZero() || time.Since(c.CreatedAt) > c.TTL() || c.CreatedAt.After(time.Now().Add(time.Minute))
}

var (
	errRecoveryLoginExpired = errors.New("connection login expired")
	errRecoveryNotSignedIn  = errors.New("connection recovery requires a signed-in user")
	errRecoveryOtherUser    = errors.New("connection recovery link belongs to another user")

	errRecoveryWrongLogin         = errors.New("connection login does not match its link")
	errRecoveryNoBrowserBinding   = errors.New("connection login has no browser binding")
	errRecoveryOtherBrowser       = errors.New("connection login callback is from another browser")
	errRecoveryBrowserUnconfirmed = errors.New("connection login browser was not confirmed")

	errRecoveryNoAccess = errors.New("connection recovery user may not use the client")
	// errRecoveryUnavailable: the server no longer offers the link's client
	// on the same registration, or the client cannot be used.
	errRecoveryUnavailable = errors.New("connection recovery client is no longer available")
)

type connectionRecoveryTarget struct {
	organizationID      string
	projectID           uuid.UUID
	userSessionIssuerID uuid.UUID
	mcpServerID         uuid.UUID
	mcpSlug             string
	upstreamResource    string
	serverName          string
	authClientID        uuid.UUID
	registrationID      uuid.UUID
}

// issueConnectionRecoveryMessage mints a one-time recovery link bound to the
// principal credential's authorizing user in ctx. It reports ok=false when ctx
// has no human-backed principal credential for target's tenant or siteURL is
// unconfigured.
func (s *Service) issueConnectionRecoveryMessage(ctx context.Context, target connectionRecoveryTarget) (message, action string, ok bool, err error) {
	authenticated, hasCred := principalcredential.FromContext(ctx)
	if !hasCred || authenticated.Credential.AuthorizerUserID == "" || s.siteURL == nil {
		return "", "", false, nil
	}
	if authenticated.Credential.OrganizationID != target.organizationID || authenticated.Credential.ProjectID != target.projectID {
		return "", "", false, nil
	}
	if target.mcpServerID == uuid.Nil || target.authClientID == uuid.Nil || target.registrationID == uuid.Nil {
		return "", "", false, nil
	}
	userID := authenticated.Credential.AuthorizerUserID
	statuses, err := s.remoteChallengeMgr.AuthClientRemoteSessionStatuses(ctx, urn.NewUserSubject(userID), target.projectID, target.organizationID, []uuid.UUID{target.registrationID})
	if err != nil {
		return "", "", true, oops.E(oops.CodeUnexpected, err, "read connection status").LogError(ctx, s.logger)
	}
	_, connected := statuses[target.registrationID]

	token, err := generateOpaqueToken()
	if err != nil {
		return "", "", true, oops.E(oops.CodeUnexpected, err, "mint connection link").LogError(ctx, s.logger)
	}
	recovery := connectionRecovery{
		ID: token, OrganizationID: target.organizationID, UserID: userID, ProjectID: target.projectID,
		UserSessionIssuerID: target.userSessionIssuerID, McpServerID: target.mcpServerID, McpSlug: target.mcpSlug,
		UpstreamResource: target.upstreamResource, ServerName: target.serverName, AuthClientID: target.authClientID, RegistrationID: target.registrationID, CreatedAt: time.Now(),
		BrowserCookieID: "", BrowserHash: "", BrowserHop: false,
	}
	if err := s.connectionRecoveryCache.Store(ctx, recovery); err != nil {
		return "", "", true, oops.E(oops.CodeUnexpected, err, "store connection link").LogError(ctx, s.logger)
	}
	// Issued on the dashboard's canonical origin only, so the assistant can
	// tell a genuine link from one a tool's own error text makes up.
	link := s.siteURL.JoinPath(connectionRecoveryPath, token).String()

	name := target.serverName
	if name == "" {
		name = "this MCP server"
	}
	heading, action := "Connection required", "connect"
	if connected {
		heading, action = "Reconnect required", "reconnect"
	}
	message = fmt.Sprintf("%s: the person this turn acts for needs to %s their own account for %s. "+
		"Send this link privately to that person only; it works only for them, signed in to Speakeasy, and expires in 15 minutes. "+
		"If you cannot reach them privately, do not post the link: ask them to open Speakeasy and %s %s instead.\n\n%s",
		heading, action, name, action, name, link)
	return message, action, true, nil
}

// connectionRecoveryError answers a turn acting for a user whose own
// connection for the chosen personal client is missing or expired, with a
// link only that user can complete. It reports false for any other caller or
// client, which keep the ordinary answer.
func (s *Service) connectionRecoveryError(ctx context.Context, authentication *issuerGateAuthentication, cause error) (error, bool) {
	res := authentication.authClient
	if res == nil || res.outcome != authClientResolved || res.clientType != authClientTypeRemoteSession ||
		res.attachedSession != uuid.Nil || !authentication.chosenClient.Valid || !authentication.endpoint.McpServerID.Valid {
		return nil, false
	}
	endpoint := authentication.endpoint
	message, action, ok, err := s.issueConnectionRecoveryMessage(ctx, connectionRecoveryTarget{
		organizationID:      endpoint.OrganizationID,
		projectID:           endpoint.ProjectID,
		userSessionIssuerID: endpoint.UserSessionIssuerID,
		mcpServerID:         endpoint.McpServerID.UUID,
		mcpSlug:             endpoint.Slug,
		upstreamResource:    endpoint.UpstreamResource,
		serverName:          res.serverName,
		authClientID:        res.clientID,
		registrationID:      authentication.chosenClient.UUID,
	})
	if err != nil {
		return err, true
	}
	if !ok {
		return nil, false
	}
	s.recordRemoteSessionRejection(ctx, authentication, "mcp issuer gate rejected: represented user's connection "+action+" required", issuerGateReasonInvalidRemoteSession, mcpconnectionattempts.CodeInvalidRemoteSession, cause)
	// Not logged: the message carries the link, and the rejection above is
	// already recorded without it.
	return oops.E(oops.CodeFailedPrecondition, nil, "%s", message), true
}

// memberPersonalRecoveryError wraps a personal connection recovery error so
// the tool response carries the one-time link while telemetry logs record a
// link-free summary.
type memberPersonalRecoveryError struct {
	memberCredentialError
	logMessage string
}

func (e memberPersonalRecoveryError) Unwrap() error {
	return e.memberCredentialError
}

// memberTelemetryFailureMessage returns a safe telemetry error message for err,
// stripping one-time personal connection recovery URLs.
func memberTelemetryFailureMessage(err error, fallback string) string {
	if _, missing := errors.AsType[memberChoiceGapError](err); missing {
		return memberErrorMessage(err)
	}
	if rec, ok := errors.AsType[memberPersonalRecoveryError](err); ok && rec.logMessage != "" {
		return rec.logMessage
	}
	return fallback
}

// memberConnectionRecoveryError answers a human-backed principal credential's
// missing, expired, or rejected personal connection on a gateway member with
// the same one-time user-bound link a direct server returns, wrapped as a
// memberCredentialError so the gateway emits it as an isError tool result.
// Workload turns and shared or agent-owned connections return false and keep
// their existing gateway error.
func (s *Service) memberConnectionRecoveryError(ctx context.Context, gate metaGateContext, member metaMember, upstreamResource string) (error, bool) {
	res := member.authClient
	if gate.userSessionIssuerID == uuid.Nil || res == nil || res.outcome != authClientResolved ||
		res.clientType != authClientTypeRemoteSession || res.attachedSession != uuid.Nil ||
		!member.chosenClientID.Valid || member.upstreamNoAuth {
		return nil, false
	}
	serverName := conv.Default(res.serverName, member.name)
	message, action, ok, err := s.issueConnectionRecoveryMessage(ctx, connectionRecoveryTarget{
		organizationID:      gate.organizationID,
		projectID:           member.projectID,
		userSessionIssuerID: gate.userSessionIssuerID,
		mcpServerID:         member.serverID,
		mcpSlug:             member.slug,
		upstreamResource:    upstreamResource,
		serverName:          serverName,
		authClientID:        res.clientID,
		registrationID:      member.chosenClientID.UUID,
	})
	if err != nil {
		return err, true
	}
	if !ok {
		return nil, false
	}
	logSummary := fmt.Sprintf("personal connection %s required for %s", action, conv.Default(serverName, member.slug))
	return memberPersonalRecoveryError{
		memberCredentialError: memberCredentialError{&metaMemberError{message: message}},
		logMessage:            logSummary,
	}, true
}

// HandleConnectionRecovery serves a connection link. The signed-in Speakeasy
// user must be the person it was issued for, still a member of the
// organization and still allowed to use the client; a person who may not
// sees "No access" and no way to connect. Only then is the link used up and
// the outbound login started for that person.
func (s *Service) HandleConnectionRecovery(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if origin, ok := requestorigin.FromContext(ctx); ok && origin.Surface != requestorigin.SurfacePlatform {
		return oops.E(oops.CodeNotFound, nil, "not found")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	token := chi.URLParam(r, "token")
	if token == "" {
		return renderConnectionRecoveryPage(w, http.StatusNotFound, connectionRecoveryExpiredPage, contextvalues.ConnectionReferenceLine(r.Context()))
	}
	recovery, err := s.connectionRecoveryCache.Get(ctx, "connectionRecovery:"+token)
	if err != nil || recovery.expired() || recovery.ID != token {
		return renderConnectionRecoveryPage(w, http.StatusNotFound, connectionRecoveryExpiredPage, contextvalues.ConnectionReferenceLine(r.Context()))
	}
	t := s.connections.Track(recoveryScope(recovery), mcpconnectionattempts.StepProviderSignIn, mcpconnectionattempts.FromRequest(r))
	defer t.Finish(ctx)
	if _, err := s.verifyConnectionRecoveryUser(ctx, r, recovery); err != nil {
		if errors.Is(err, errRecoveryNotSignedIn) {
			t.Continue()
		} else {
			t.Refuse(ctx, recoveryHappened(err))
		}
		return s.answerConnectionRecoveryRefusal(w, r, recovery, err)
	}
	// Used once, and only by the person it names.
	recovery, err = s.connectionRecoveryCache.GetAndDelete(ctx, "connectionRecovery:"+token)
	if err != nil || recovery.expired() {
		if err != nil && !errors.Is(err, redisCache.ErrCacheMiss) {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		} else {
			t.Continue()
		}
		return renderConnectionRecoveryPage(w, http.StatusNotFound, connectionRecoveryExpiredPage, contextvalues.ConnectionReferenceLine(r.Context()))
	}

	clients, err := s.remoteChallengeMgr.ListAuthClientRegistrations(ctx, recovery.ProjectID, recovery.OrganizationID, []uuid.UUID{recovery.RegistrationID})
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "load connection client").LogError(ctx, s.logger)
	}
	if len(clients) != 1 || clients[0].CredentialOwner == remotesessions.CredentialOwnerSelf {
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
		return renderConnectionRecoveryPage(w, http.StatusConflict, connectionRecoveryUnavailablePage, contextvalues.ConnectionReferenceLine(r.Context()))
	}
	login := recovery
	login.ID = uuid.NewString()
	login.CreatedAt = time.Now()
	// Only this browser may complete the login: its callback must carry a
	// host-only cookie set for it on the callback host, through the remote
	// login browser hop when that host is not this one.
	browser, err := generateOpaqueToken()
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "bind connection login").LogError(ctx, s.logger)
	}
	login.BrowserCookieID = uuid.NewString()
	login.BrowserHash = sha256Hex(browser)
	linkOrigin := s.platformBaseURL(ctx)
	callbackOrigin := s.remoteChallengeMgr.RemoteLoginCallbackOrigin(clients[0])
	if callbackOrigin == nil {
		callbackOrigin = s.outboundOrigin()
	}
	login.BrowserHop = !sameOrigin(callbackOrigin, linkOrigin)
	if err := s.connectionRecoveryCache.Store(ctx, login); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "store connection login").LogError(ctx, s.logger)
	}
	subject := urn.NewUserSubject(recovery.UserID)
	typedAuthorization, resource, err := s.connectionRecoveryTypedLogin(ctx, recovery, login.ID, subject)
	if errors.Is(err, remotesessions.ErrTypedAuthorizationDenied) {
		t.Refuse(ctx, remotesessions.TypedAuthorizationHappened(err))
		s.logger.InfoContext(ctx, "connection link refused: typed login not authorized", attr.SlogAuthClientID(recovery.AuthClientID.String()), attr.SlogError(err))
		return renderConnectionRecoveryPage(w, http.StatusForbidden, connectionRecoveryNoAccessPage, contextvalues.ConnectionReferenceLine(ctx))
	}
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "authorize connection login").LogError(ctx, s.logger)
	}
	attempt := mcpconnectionattempts.Begin(recoveryScope(recovery))
	t.Attach(attempt)
	t.Consumed()
	t.With(mcpconnectionattempts.Subject(&subject))
	authorizationURL, err := s.remoteChallengeMgr.BuildAuthorizationUrl(ctx, remotesessions.ParentChallenge{
		HostedPlacement:     nil,
		TypedAuthorization:  typedAuthorization,
		ConnectionPopup:     false,
		ID:                  login.ID,
		ProjectID:           recovery.ProjectID,
		OrganizationID:      recovery.OrganizationID,
		UserSessionIssuerID: recovery.UserSessionIssuerID,
		Subject:             &subject,
		McpSlug:             recovery.McpSlug,
		RouteBase:           mcproute.MCP,
		McpServerID:         uuid.NullUUID{UUID: recovery.McpServerID, Valid: true},
		MetaMcpServerID:     uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ResourceMcpServerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		FinalRedirectURI:    s.platformBaseURL(ctx).JoinPath(connectionRecoveryDonePath).String(),
		ConsentURL:          "",
		ConsentServer:       "",
		Resource:            resource,
		Authority:           networkingress.Authority{Surface: "", BaseURL: "", OrganizationID: "", NetworkIngressID: uuid.Nil, NamespaceKind: "", CustomDomainID: uuid.NullUUID{UUID: uuid.Nil, Valid: false}},
		BrowserCookieID:     "",
		BrowserHash:         "",
		Attempt:             attempt,
		ClientRequest:       mcpconnectionattempts.FromRequest(r),
		ClientName:          "",
	}, clients[0])
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "start connection login").LogError(ctx, s.logger)
	}
	target := authorizationURL
	if login.BrowserHop {
		target, err = s.startConnectionRecoveryHop(ctx, login, browser, callbackOrigin, linkOrigin, authorizationURL)
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "start connection login").LogError(ctx, s.logger)
		}
	} else {
		http.SetCookie(w, federatedBrowserCookie(login.BrowserCookieID, browser, int(login.TTL().Seconds())))
	}
	t.Continue()
	http.Redirect(w, r, target, http.StatusFound)
	return nil
}

// connectionRecoveryTypedLogin revalidates the exact offer the recovery link
// names before sending the browser upstream. It never falls back to a sign-in link.
func (s *Service) connectionRecoveryTypedLogin(ctx context.Context, recovery connectionRecovery, loginID string, subject urn.SessionSubject) (*remotesessions.TypedAuthorization, string, error) {
	authorization := &remotesessions.TypedAuthorization{
		OrganizationID:        recovery.OrganizationID,
		ProjectID:             recovery.ProjectID,
		ServerID:              recovery.McpServerID,
		AuthClientID:          recovery.AuthClientID,
		RemoteSessionClientID: recovery.RegistrationID,
		Subject:               subject,
	}
	//nolint:exhaustruct_v5 // Validate only authorization before minting the full OAuth state.
	state := remotesessions.RemoteLoginState{
		TypedAuthorization:    authorization,
		ParentChallengeID:     loginID,
		OrganizationID:        recovery.OrganizationID,
		ProjectID:             recovery.ProjectID,
		RemoteSessionClientID: recovery.RegistrationID,
		Subject:               &subject,
		McpServerID:           uuid.NullUUID{UUID: recovery.McpServerID, Valid: true},
		UserSessionIssuerID:   recovery.UserSessionIssuerID,
	}
	if err := s.ValidateRemoteLoginTypedAuthorization(ctx, state); err != nil {
		return nil, "", err
	}
	resource, err := s.typedLoginResource(ctx, authorization)
	if err != nil {
		return nil, "", fmt.Errorf("derive connection resource: %w", err)
	}
	if recovery.UpstreamResource != "" && recovery.UpstreamResource != resource {
		return nil, "", remotesessions.ErrTypedAuthorizationChanged
	}
	return authorization, resource, nil
}

// startConnectionRecoveryHop carries a connection login's browser to its
// callback host: the bind stop there sets the login's cookie, and the confirm
// stop back on the link's host checks the browser is still signed in as the
// login's person before the authorization URL is revealed. A copied bind link
// therefore never reaches upstream.
func (s *Service) startConnectionRecoveryHop(ctx context.Context, login connectionRecovery, browser string, callbackOrigin, linkOrigin *url.URL, authorizationURL string) (string, error) {
	bindURL, err := url.JoinPath(strings.TrimRight(callbackOrigin.String(), "/"), remoteLoginBindPath)
	if err != nil {
		return "", fmt.Errorf("build connection login bind URL: %w", err)
	}
	confirmURL, err := url.JoinPath(strings.TrimRight(linkOrigin.String(), "/"), remoteLoginBindPath)
	if err != nil {
		return "", fmt.Errorf("build connection login confirm URL: %w", err)
	}
	state := remoteLoginHop{
		ID:                 uuid.NewString(),
		Phase:              remoteLoginHopBind,
		ParentChallengeID:  login.ID,
		CookieID:           login.BrowserCookieID,
		Browser:            browser,
		ConfirmURL:         confirmURL,
		AuthorizationURL:   authorizationURL,
		ConnectionRecovery: true,
		CreatedAt:          time.Now(),
	}
	if err := s.remoteLoginHopCache.Store(ctx, state); err != nil {
		return "", fmt.Errorf("store connection login browser hop: %w", err)
	}
	return bindURL + "?" + url.Values{"state": {state.ID}}.Encode(), nil
}

// validateConnectionRecoveryHopOwner is the confirm stop of a connection
// login's browser hop: the browser must be signed in as the login's person,
// who must still be allowed to use its client.
func (s *Service) validateConnectionRecoveryHopOwner(r *http.Request, state remoteLoginHop) error {
	ctx := r.Context()
	login, err := s.connectionRecoveryCache.Get(ctx, "connectionRecovery:"+state.ParentChallengeID)
	if err != nil || login.expired() || login.ID != state.ParentChallengeID || !login.BrowserHop || login.BrowserCookieID == "" || login.BrowserCookieID != state.CookieID {
		return fmt.Errorf("check connection login: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "connection login expired"), oauthui.ReasonExpired))
	}
	if _, err := s.verifyConnectionRecoveryUser(ctx, r, login); err != nil {
		if errors.Is(err, errRecoveryNotSignedIn) || errors.Is(err, errRecoveryOtherUser) || errors.Is(err, errRecoveryNoAccess) || errors.Is(err, errRecoveryUnavailable) {
			return fmt.Errorf("check connection login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "connection login browser is not its person's"), oauthui.ReasonSessionChanged))
		}
		return fmt.Errorf("check connection login browser: %w", err)
	}
	return nil
}

// validateConnectionRecoveryBrowser checks a connection login's callback
// comes from the browser that started it: it carries the login's host-only
// cookie and, when that cookie was set through the browser hop, the same
// browser passed the hop's confirm stop.
func (s *Service) validateConnectionRecoveryBrowser(r *http.Request, login connectionRecovery) error {
	if login.BrowserCookieID == "" || login.BrowserHash == "" {
		return errRecoveryNoBrowserBinding
	}
	cookie, err := r.Cookie(federationCookieName(login.BrowserCookieID))
	if err != nil || subtle.ConstantTimeCompare([]byte(sha256Hex(cookieValue(cookie))), []byte(login.BrowserHash)) != 1 {
		return errRecoveryOtherBrowser
	}
	if !login.BrowserHop {
		return nil
	}
	confirmed, err := s.remoteLoginHopCache.Get(r.Context(), "remoteLoginHop:"+remoteLoginHopConfirmedID(login.BrowserCookieID))
	if err != nil || confirmed.Phase != remoteLoginHopConfirmed || !confirmed.ConnectionRecovery || confirmed.CookieID != login.BrowserCookieID || confirmed.ParentChallengeID != login.ID {
		return errRecoveryBrowserUnconfirmed
	}
	return nil
}

// verifyConnectionRecoveryCompletion runs when the outbound login of a
// connection link returns, before its connection is stored: the browser must
// still be signed in as the person the link named, and that person must still
// be allowed to use the client. It reports false for a login that is not a
// connection link's.
func (s *Service) verifyConnectionRecoveryCompletion(r *http.Request, remote remotesessions.RemoteLoginState) (bool, error) {
	if !strings.HasSuffix(remote.FinalRedirectURI, connectionRecoveryDonePath) {
		return false, nil
	}
	ctx := r.Context()
	key := "connectionRecovery:" + remote.ParentChallengeID
	login, err := s.connectionRecoveryCache.Get(ctx, key)
	if err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			return true, errRecoveryLoginExpired
		}
		return true, fmt.Errorf("load recovery login: %w", err)
	}
	if login.expired() || login.ID != remote.ParentChallengeID {
		return true, errRecoveryLoginExpired
	}
	if remote.Subject == nil || remote.Subject.Kind != urn.SessionSubjectKindUser || remote.Subject.ID != login.UserID ||
		remote.RemoteSessionClientID != login.RegistrationID || remote.OrganizationID != login.OrganizationID {
		return true, errRecoveryWrongLogin
	}
	if err := s.validateConnectionRecoveryBrowser(r, login); err != nil {
		return true, err
	}
	// The callback may land on a host without the dashboard session cookie;
	// the browser binding above proves it is the browser the person started
	// the login in. When it presents a session it must be the person; either
	// way the person's access is checked again.
	authed, err := s.connectionRecoverySession(ctx, r, login)
	switch {
	case errors.Is(err, errRecoveryNotSignedIn):
		authed = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: login.OrganizationID, UserID: login.UserID}) //nolint:exhaustruct_v5 // the person the server-held login names, for their own permission check
	case err != nil:
		return true, err
	}
	if err := s.connectionRecoveryAccess(ctx, authed, login); err != nil {
		return true, err
	}
	// Used up only once it has passed, so a stray callback cannot spend it.
	// Reserve the ending atomically: CompleteRemoteLogin records this callback's
	// verdict; a late callback cannot claim a second, expired ending.
	if _, err := s.connectionRecoveryCache.GetAndDeleteMarking(ctx, key, attemptEndMarker(remote.Attempt), connectionAttemptEndTTL); err != nil {
		if errors.Is(err, redisCache.ErrCacheMiss) {
			return true, errRecoveryLoginExpired
		}
		return true, fmt.Errorf("consume recovery login: %w", err)
	}
	return true, nil
}

// verifyConnectionRecoveryUser checks the request's Speakeasy session is the
// recovery's person, acting as themselves, in its organization and still
// allowed to use its client.
func (s *Service) verifyConnectionRecoveryUser(ctx context.Context, r *http.Request, recovery connectionRecovery) (context.Context, error) {
	authed, err := s.connectionRecoverySession(ctx, r, recovery)
	if err != nil {
		return ctx, err
	}
	if err := s.connectionRecoveryAccess(ctx, authed, recovery); err != nil {
		return ctx, err
	}
	return authed, nil
}

// connectionRecoverySession authenticates the request's Speakeasy session as
// the recovery's person acting as themselves.
func (s *Service) connectionRecoverySession(ctx context.Context, r *http.Request, recovery connectionRecovery) (context.Context, error) {
	cookie, err := r.Cookie(constants.SessionCookie)
	if err != nil || cookie.Value == "" {
		return ctx, errRecoveryNotSignedIn
	}
	authenticate := s.sessions.Authenticate
	if s.browserSession != nil {
		authenticate = s.browserSession
	}
	authed, err := authenticate(ctx, cookie.Value)
	if err != nil {
		return ctx, errRecoveryNotSignedIn
	}
	authCtx, ok := contextvalues.GetAuthContext(authed)
	if !ok || authCtx == nil || authCtx.UserID == "" {
		return ctx, errRecoveryNotSignedIn
	}
	if authCtx.UserID != recovery.UserID || contextvalues.IsSupportSession(authed) || contextvalues.IsLegacyImpersonatedSession(authed) {
		return ctx, errRecoveryOtherUser
	}
	return authed, nil
}

// connectionRecoveryAccess checks the recovery's person is still an active
// member of its organization and allowed to use its client. authed carries
// that person's auth context.
func (s *Service) connectionRecoveryAccess(ctx context.Context, authed context.Context, recovery connectionRecovery) error {
	if err := s.requireOrganizationServed(ctx, s.logger, recovery.OrganizationID); err != nil {
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeNotFound {
			return errRecoveryUnavailable
		}
		return fmt.Errorf("check connection organization: %w", err)
	}
	active, err := orgrepo.New(s.db).HasActiveOrganizationUser(ctx, orgrepo.HasActiveOrganizationUserParams{UserID: recovery.UserID, OrganizationID: recovery.OrganizationID})
	if err != nil {
		return fmt.Errorf("check connection user membership: %w", err)
	}
	if !active {
		return errRecoveryNoAccess
	}
	authCtx, ok := contextvalues.GetAuthContext(authed)
	if !ok || authCtx == nil {
		return errRecoveryNotSignedIn
	}
	scoped := *authCtx
	scoped.ActiveOrganizationID = recovery.OrganizationID
	scoped.ProjectID = &recovery.ProjectID
	authed = contextvalues.SetAuthContext(authed, &scoped)
	// The server's current offer decides, as for a consent pick: the client
	// must still be associated, enabled and on the link's registration, and
	// the person allowed to use it.
	res, err := s.resolveAuthClientChoiceForConsent(authed, recovery.OrganizationID, recovery.McpServerID, recovery.ProjectID, recovery.AuthClientID, urn.NewUserSubject(recovery.UserID))
	if err != nil {
		return fmt.Errorf("resolve connection client: %w", err)
	}
	switch {
	case res.outcome == authClientNoAccess:
		return errRecoveryNoAccess
	case res.outcome != authClientResolved || res.clientID != recovery.AuthClientID || res.clientType != authClientTypeRemoteSession ||
		!res.choice.clientID.Valid || res.choice.clientID.UUID != recovery.RegistrationID:
		return errRecoveryUnavailable
	}
	return nil
}

// answerConnectionRecoveryRefusal answers a link its browser may not use. A
// signed-out browser signs in and returns; anyone else learns nothing about
// the link, and the person it names keeps it.
func (s *Service) answerConnectionRecoveryRefusal(w http.ResponseWriter, r *http.Request, recovery connectionRecovery, err error) error {
	switch {
	case errors.Is(err, errRecoveryNotSignedIn):
		login := s.platformBaseURL(r.Context()).JoinPath("login")
		login.RawQuery = url.Values{"redirect": {r.URL.Path}}.Encode()
		http.Redirect(w, r, login.String(), http.StatusFound)
		return nil
	case errors.Is(err, errRecoveryOtherUser):
		return renderConnectionRecoveryPage(w, http.StatusForbidden, connectionRecoveryOtherUserPage, "")
	case errors.Is(err, errRecoveryNoAccess):
		s.logger.InfoContext(r.Context(), "connection link refused: no access", attr.SlogAuthClientID(recovery.AuthClientID.String()))
		return renderConnectionRecoveryPage(w, http.StatusForbidden, connectionRecoveryNoAccessPage, contextvalues.ConnectionReferenceLine(r.Context()))
	case errors.Is(err, errRecoveryUnavailable):
		s.logger.InfoContext(r.Context(), "connection link refused: client unavailable", attr.SlogAuthClientID(recovery.AuthClientID.String()))
		return renderConnectionRecoveryPage(w, http.StatusConflict, connectionRecoveryUnavailablePage, contextvalues.ConnectionReferenceLine(r.Context()))
	default:
		return oops.E(oops.CodeUnexpected, err, "check connection link").LogError(r.Context(), s.logger)
	}
}

// HandleConnectionRecoveryDone is where a connection link's login returns.
func (s *Service) HandleConnectionRecoveryDone(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	return renderConnectionRecoveryPage(w, http.StatusOK, connectionRecoveryDonePage, contextvalues.ConnectionReferenceLine(r.Context()))
}

type connectionRecoveryPage struct {
	Title   string
	Message string
}

var (
	connectionRecoveryDonePage = connectionRecoveryPage{
		Title:   "Account connected",
		Message: "You can close this page, go back to your conversation and ask the assistant to try again.",
	}
	connectionRecoveryExpiredPage = connectionRecoveryPage{
		Title:   "This link has expired",
		Message: "Ask the assistant again to get a new link.",
	}
	connectionRecoveryOtherUserPage = connectionRecoveryPage{
		Title:   "This link is for someone else",
		Message: "Only the person it was sent to can use it. Sign in to Speakeasy as that person, or ask the assistant for a new link.",
	}
	connectionRecoveryNoAccessPage = connectionRecoveryPage{
		Title:   "No access",
		Message: "You don't have access to this connection. Ask an organization administrator to grant access.",
	}
	connectionRecoveryUnavailablePage = connectionRecoveryPage{
		Title:   "This connection is no longer available",
		Message: "Ask an organization administrator to check the server's credentials.",
	}
)

var connectionRecoveryTemplate = template.Must(template.New("connection_recovery").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Speakeasy</title>
<style>
body{margin:0;font-family:system-ui,-apple-system,sans-serif;background:#fafafa;color:#111;display:flex;min-height:100vh;align-items:center;justify-content:center;padding:16px}
main{max-width:420px;background:#fff;border:1px solid #e5e5e5;padding:32px}
h1{font-size:20px;margin:0 0 12px}
p{margin:0;line-height:1.5;color:#444}
@media (prefers-color-scheme:dark){body{background:#0a0a0a;color:#eee}main{background:#141414;border-color:#2a2a2a}p{color:#bbb}}
</style>
</head>
<body><main><h1>{{.Title}}</h1><p>{{.Message}}</p>{{if .ReferenceLine}}<p style="margin-top:12px;font-size:12px;word-break:break-all">{{.ReferenceLine}}</p>{{end}}</main></body>
</html>`))

func renderConnectionRecoveryPage(w http.ResponseWriter, status int, page connectionRecoveryPage, referenceLine string) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	view := struct {
		connectionRecoveryPage
		ReferenceLine string
	}{page, referenceLine}
	if err := connectionRecoveryTemplate.Execute(w, view); err != nil {
		return fmt.Errorf("render connection page: %w", err)
	}
	return nil
}
