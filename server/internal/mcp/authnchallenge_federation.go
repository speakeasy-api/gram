package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	"github.com/speakeasy-api/gram/server/internal/usersessions/assertion/idjag"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// FederatedChallenge is server-side, short-lived state, never an identity or a
// retained credential. The identity provider PKCE verifier is unrelated to the inbound client PKCE.
type FederatedChallenge struct {
	StartPhase     string    `json:"start_phase"`
	OrganizationID string    `json:"organization_id"`
	IssuerID       uuid.UUID `json:"issuer_id"`
	ClientID       uuid.UUID `json:"client_id"`
	Configuration  string    `json:"configuration"`
	CallbackURL    string    `json:"callback_url"`
	Nonce          string    `json:"nonce"`
	Verifier       string    `json:"verifier"`
	BrowserHash    string    `json:"browser_hash,omitempty"`
	// Only set after verified OIDC identity and organization authorization. No
	// credential is stored here: the minimal login handoff precedes this step.
	ExplicitRetry     bool                              `json:"explicit_retry,omitempty"`
	OfflineRequested  bool                              `json:"offline_requested,omitempty"`
	ConfigurationHash string                            `json:"offline_configuration_hash,omitempty"`
	ValidatedUserID   string                            `json:"validated_user_id,omitempty"`
	ValidatedIdentity *remotesessions.FederatedIdentity `json:"validated_identity,omitempty"`
}

// FederatedConsentBinding survives removal of the ephemeral OIDC secrets.
type FederatedConsentBinding struct {
	IssuerID uuid.UUID `json:"issuer_id"`
	ClientID uuid.UUID `json:"client_id"`
	Issuer   string    `json:"issuer"`
	Subject  string    `json:"subject"`
}

func (b *FederatedConsentBinding) matches(issuerID, clientID uuid.UUID, provider *remotesessions.FederatedProvider) bool {
	return b != nil && b.IssuerID != uuid.Nil && b.ClientID != uuid.Nil && b.IssuerID == issuerID && b.ClientID == clientID && b.Issuer != "" && b.Subject != "" && provider.ValidateResponseIssuer(b.Issuer) == nil
}

func (s *Service) federatedProvider(ctx context.Context, endpoint *ResolvedMcpEndpoint) (*remotesessions.FederatedProvider, uuid.UUID, uuid.UUID, string, error) {
	row, err := usersessionsrepo.New(s.db).GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: endpoint.UserSessionIssuerID, ProjectID: endpoint.ProjectID, OrganizationID: endpoint.OrganizationID})
	if err != nil {
		return nil, uuid.Nil, uuid.Nil, "", fmt.Errorf("resolve federated login provider: %w", err)
	}
	if !row.TrustedRemoteSessionClientID.Valid {
		return nil, uuid.Nil, uuid.Nil, "", nil
	}
	if row.ProjectID.Valid || !row.OrganizationID.Valid || row.OrganizationID.String != endpoint.OrganizationID || !row.TrustedRemoteSessionIssuerID.Valid || s.remoteChallengeMgr == nil {
		return nil, uuid.Nil, uuid.Nil, "", errors.New("invalid federated issuer configuration")
	}
	// Reject an unusable per-client callback before discovery or any provider
	// traffic. This is deliberately after the unlinked branch, preserving WorkOS HTTP dev.
	clientID := row.TrustedRemoteSessionClientID.UUID
	checkCallback := func(base pgtype.Text) error {
		callback, err := federatedIDPCallbackURL(s.federatedCallbackOrigin(base), clientID)
		if err != nil {
			return err
		}
		_, err = federatedCallbackURL(callback)
		return err
	}
	provider, err := s.remoteChallengeMgr.LoadFederatedLoginProvider(ctx, endpoint.OrganizationID, row.TrustedRemoteSessionIssuerID.UUID, clientID, checkCallback)
	if err != nil {
		return nil, uuid.Nil, uuid.Nil, "", fmt.Errorf("resolve federated login provider: %w", err)
	}
	version := provider.Fingerprint() + ":" + row.UpdatedAt.Time.UTC().Format(time.RFC3339Nano)
	return provider, row.TrustedRemoteSessionIssuerID.UUID, row.TrustedRemoteSessionClientID.UUID, version, nil
}

// prepareFederatedLogin leaves WorkOS entirely unchanged when no trusted client
// is linked. Bind the initiating origin first; custom domains then prove
// ownership of that binding before starting login on the callback origin.
func (s *Service) prepareFederatedLogin(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, state *AuthnChallengeState) (*url.URL, error) {
	return s.prepareBoundFederatedLogin(w, r, endpoint, state, "")
}

// retryHuman is supplied only by the validated, consumed consent retry action.
func (s *Service) prepareBoundFederatedLogin(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, state *AuthnChallengeState, retryHuman string) (*url.URL, error) {
	ctx := r.Context()
	provider, issuerID, clientID, version, err := s.federatedProvider(ctx, endpoint)
	if err != nil || provider == nil {
		return nil, err
	}
	if retryHuman != "" && !state.FederatedBinding.matches(issuerID, clientID, provider) {
		return nil, remotesessions.ErrFederatedConfiguration
	}
	// The callback shares the trusted client's recorded callback origin, so the
	// customer IdP app allowlists the same host as its remote_login_callback.
	callback, err := federatedIDPCallbackURL(s.federatedCallbackOrigin(provider.CallbackBaseURL()), clientID)
	if err != nil {
		return nil, err
	}
	endpoint.LogWith(s.logger).InfoContext(ctx, "federated login started", attr.SlogOAuthFlowID(state.FlowID), attr.SlogOAuthResponseIssuerAdvertised(provider.AdvertisesResponseIssuer()))
	target, err := federatedCallbackURL(callback)
	if err != nil {
		return nil, err
	}
	nonce, err := generateOpaqueToken()
	if err != nil {
		return nil, err
	}
	verifier, err := generateOpaqueToken()
	if err != nil {
		return nil, err
	}
	// Bind the initiating browser before exposing any transferable state URL.
	// It holds the challenge on the host the flow started on, the authorization
	// server's, whose consent page checks the binding. Its mint origin names
	// the resource instead when that is on another host: for a challenge a
	// shared authorization server minted, or one the authentication host
	// serves.
	origin, err := federatedCallbackURL(s.challengeAuthorizationServerBaseURL(endpoint, *state))
	if err != nil {
		return nil, err
	}
	browser, err := generateOpaqueToken()
	if err != nil {
		return nil, err
	}
	state.Browser = &ChallengeBrowserBinding{CookieID: state.ID, OriginHash: sha256Hex(browser), CallbackHash: "", CallbackOrigin: target.Scheme + "://" + target.Host, ConsentOrigin: "", Handoff: "", BoundAt: time.Time{}}
	phase, callbackHash := "bootstrap", ""
	if origin.Scheme == target.Scheme && origin.Host == target.Host {
		phase, callbackHash = "ready", state.Browser.OriginHash
		state.Browser.CallbackHash = callbackHash
	}
	state.Federation = &FederatedChallenge{OfflineRequested: false, ConfigurationHash: "", ValidatedIdentity: nil, StartPhase: phase, OrganizationID: endpoint.OrganizationID, IssuerID: issuerID, ClientID: clientID, Configuration: version, CallbackURL: callback, Nonce: nonce, Verifier: verifier, BrowserHash: callbackHash, ExplicitRetry: retryHuman != "", ValidatedUserID: retryHuman}
	if retryHuman != "" {
		state.Federation.ValidatedIdentity = &remotesessions.FederatedIdentity{Issuer: state.FederatedBinding.Issuer, Subject: state.FederatedBinding.Subject, ExpiresAt: time.Time{}, Nonce: "", Email: "", EmailVerified: nil}
	}
	if err := s.authnChallengeCache.Store(ctx, *state); err != nil {
		return nil, fmt.Errorf("store federated login challenge: %w", err)
	}
	http.SetCookie(w, federatedBrowserCookie(state.Browser.CookieID, browser, int(state.TTL().Seconds())))
	target.RawQuery = url.Values{"state": {state.ID}, "federated_start": {"1"}}.Encode()
	return target, nil
}

// federatedIDPCallbackURL is the per-client redirect URI every federated login mints (RFC 9700 4.4.2).
func federatedIDPCallbackURL(origin *url.URL, clientID uuid.UUID) (string, error) {
	if clientID == uuid.Nil {
		return "", remotesessions.ErrFederatedConfiguration
	}
	return remotesessions.FederatedIDPCallbackURL(origin, clientID), nil
}

// recordedIDPCallbackOrigin validates the per-client IdP callback a federated
// challenge was minted with and returns its origin. The challenge is the source
// of truth: a replica configured with another outbound origin still completes
// the login, as long as the URL is the client's callback.
func recordedIDPCallbackOrigin(callback string, clientID uuid.UUID) (*url.URL, error) {
	target, err := federatedCallbackURL(callback)
	if err != nil {
		return nil, err
	}
	origin := &url.URL{Scheme: target.Scheme, Host: target.Host}
	if expected, err := federatedIDPCallbackURL(origin, clientID); err != nil || expected != callback {
		return nil, remotesessions.ErrFederatedConfiguration
	}
	return origin, nil
}

// validateFederatedCallbackRoute requires the callback to arrive on exactly the recorded per-client path.
func validateFederatedCallbackRoute(r *http.Request, callback string, clientID uuid.UUID, routeClientID string) error {
	recorded, err := url.Parse(callback)
	if err != nil || recorded.Path == "" || r.URL.Path != recorded.Path || routeClientID != clientID.String() || r.URL.Path != remotesessions.FederatedIDPCallbackPath(clientID) {
		return remotesessions.ErrFederatedConfiguration
	}
	return nil
}

// federatedCallbackMisrouted reports, before state is consumed, a federated challenge arriving off its recorded callback.
func federatedCallbackMisrouted(r *http.Request, federation *FederatedChallenge, routeClientID, requestBaseURL string) string {
	recorded, err := recordedIDPCallbackOrigin(federation.CallbackURL, federation.ClientID)
	if err != nil {
		return "origin_mismatch"
	}
	// The middleware establishes the trusted scheme and hostname, but extra
	// platform origins omit the request port. Recover only that validated
	// authority's port; Host cannot replace the trusted hostname or scheme.
	actual, err := url.Parse(requestBaseURL)
	if err != nil {
		return "origin_mismatch"
	}
	if origin, ok := requestorigin.FromContext(r.Context()); ok && origin.Surface == requestorigin.SurfacePlatform && actual.Port() == "" {
		host, err := requestorigin.CanonicalHost(r.Host)
		if err != nil || !strings.EqualFold(host, actual.Hostname()) {
			return "origin_mismatch"
		}
		authority, err := url.Parse("https://" + r.Host)
		if err != nil {
			return "origin_mismatch"
		}
		actual.Host = authority.Host
	}
	if requestorigin.URLOrigin(recorded.String()) != requestorigin.URLOrigin(actual.String()) {
		return "origin_mismatch"
	}
	if validateFederatedCallbackRoute(r, federation.CallbackURL, federation.ClientID, routeClientID) != nil {
		return "route_mismatch"
	}
	return ""
}

func federationCookieName(id string) string { return "__Host-gram-federation-" + id }

func federatedBrowserCookie(id, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: federationCookieName(id), Value: value, Quoted: false,
		Path: "/", Domain: "", Expires: time.Time{}, RawExpires: "", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Partitioned: false, Raw: "", Unparsed: nil,
	}
}

// startFederatedLogin is entered only after consuming a browser-bound challenge.
// Rotate the URL state, but preserve both host-only browser proofs through consent.
func (s *Service) startFederatedLogin(w http.ResponseWriter, r *http.Request, state *AuthnChallengeState, provider *remotesessions.FederatedProvider) error {
	state.ID = uuid.NewString()
	state.Federation.StartPhase = "login"
	var target *url.URL
	var err error
	if s.federatedLoginConsumer != nil {
		target, err = provider.BuildAuthorizationURLWithOffline(state.Federation.CallbackURL, state.ID, state.Federation.Nonce, state.Federation.Verifier, state.Federation.OfflineRequested)
	} else {
		target, err = provider.BuildAuthorizationURL(state.Federation.CallbackURL, state.ID, state.Federation.Nonce, state.Federation.Verifier)
	}
	if err != nil {
		return fmt.Errorf("build federated authorization URL: %w", err)
	}
	if err := s.authnChallengeCache.Store(r.Context(), *state); err != nil {
		return fmt.Errorf("store bound federated login challenge: %w", err)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target.String(), http.StatusFound)
	return nil
}

func validateFederatedBrowser(r *http.Request, state AuthnChallengeState) error {
	if state.Federation == nil || state.Federation.BrowserHash == "" || state.CreatedAt.IsZero() || time.Since(state.CreatedAt) > state.TTL() || state.CreatedAt.After(time.Now().Add(time.Minute)) {
		return errors.New("invalid federated challenge")
	}
	cookieID := state.ID
	if state.Browser != nil {
		cookieID = state.Browser.CookieID
	}
	cookie, err := r.Cookie(federationCookieName(cookieID))
	if err != nil || subtle.ConstantTimeCompare([]byte(sha256Hex(cookieValue(cookie))), []byte(state.Federation.BrowserHash)) != 1 {
		return errors.New("federated browser binding failed")
	}
	return nil
}

func cookieValue(cookie *http.Cookie) string {
	if cookie == nil {
		return ""
	}
	return cookie.Value
}

func (s *Service) resolveFederatedHuman(ctx context.Context, endpoint *ResolvedMcpEndpoint, identity *remotesessions.FederatedIdentity) (string, error) {
	// The shared directory contract accepts an absent verification claim. An
	// explicit negative OIDC assertion must never be used as an email mapping.
	if strings.TrimSpace(identity.Email) == "" || (identity.EmailVerified != nil && !*identity.EmailVerified) {
		return "", oops.E(oops.CodeForbidden, nil, "Your account is not provisioned for this organization. Contact your administrator")
	}
	store, err := idjag.NewPostgresStore(s.db)
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, nil, "Identity verification is temporarily unavailable")
	}
	userID, err := store.ResolveUser(ctx, endpoint.OrganizationID, strings.TrimSpace(identity.Email))
	if err != nil && !errors.Is(err, idjag.ErrNotProvisioned) {
		return "", oops.E(oops.CodeUnavailable, nil, "Identity verification is temporarily unavailable. Restart login")
	}
	if err != nil || userID == "" {
		return "", oops.E(oops.CodeForbidden, nil, "Your account is not provisioned for this organization. Contact your administrator")
	}
	blocked, err := s.sessions.IsUserBlocked(ctx, userID)
	if err != nil {
		return "", oops.E(oops.CodeUnavailable, err, "Identity verification is temporarily unavailable. Restart login")
	}
	if blocked {
		userblock.LogRefusal(ctx, s.logger, "mcp_federated_login", userID)
		return "", oops.E(oops.CodeForbidden, nil, "Your account is not provisioned for this organization. Contact your administrator")
	}
	return userID, nil
}

// FederatedLoginConsumer is the explicit AIM-69 extension point. It runs only
// after a verified, provisioned human passes the organization membership gate.
// No consumer is installed by default and login never requires a refresh token.
type FederatedLoginConsumer interface {
	ConsumeFederatedLogin(context.Context, AuthorizedFederatedLogin) error
}

// FederatedOfflinePolicy is optional. Lookup is called only after resolving a
// provisioned human and verifying current organization membership. Return false
// for an existing durable grant or refusal under this exact configuration hash.
type FederatedOfflinePolicy interface {
	ShouldRequestFederatedOffline(context.Context, FederatedOfflineRequest) (bool, error)
}

type FederatedOfflineRequest struct {
	// Set only by the CSRF-protected, consumed same-human consent retry action.
	ExplicitRetry     bool
	Provider          *remotesessions.FederatedProvider
	OrganizationID    string
	UserID            string
	TrustedIssuerID   uuid.UUID
	TrustedClientID   uuid.UUID
	ConfigurationHash string
}

// AuthorizedFederatedLogin must not be stored in general user/session state.
// Credentials remain opaque; consumers must deliberately request their handoff.
type AuthorizedFederatedLogin struct {
	Provider            *remotesessions.FederatedProvider
	OrganizationID      string
	UserID              string
	UserSessionIssuerID uuid.UUID
	TrustedIssuerID     uuid.UUID
	TrustedClientID     uuid.UUID
	Identity            *remotesessions.FederatedIdentity
	ConfigurationHash   string
	OfflineRequested    bool
	// OptionalRefused is only an explicit access_denied on a bound optional step.
	// Identity is nil in that case; update suppression without replacing tokens.
	OptionalRefused bool
}

// SetFederatedLoginConsumer installs the optional credential handoff at startup,
// before serving requests. A failed consumer fails login without minting a session.
func (s *Service) SetFederatedLoginConsumer(consumer FederatedLoginConsumer) {
	s.federatedLoginConsumer = consumer
}

// Only the identity provider callback requires HTTPS. Inbound MCP clients retain
// their registered redirect policy, including native loopback redirects.
func federatedCallbackURL(callback string) (*url.URL, error) {
	target, err := url.Parse(callback)
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return nil, remotesessions.ErrFederatedConfiguration
	}
	return target, nil
}

// Never retain arbitrary upstream error strings: they may contain credentials.
func federatedFailure(cause error) (oops.Code, error) {
	if errors.Is(cause, remotesessions.ErrFederatedUnavailable) {
		if errors.Is(cause, remotesessions.ErrFederatedSigning) {
			return oops.CodeUnavailable, errors.Join(remotesessions.ErrFederatedUnavailable, remotesessions.ErrFederatedSigning)
		}
		return oops.CodeUnavailable, remotesessions.ErrFederatedUnavailable
	}
	if errors.Is(cause, remotesessions.ErrFederatedSigning) {
		return oops.CodeUnexpected, remotesessions.ErrFederatedSigning
	}
	if errors.Is(cause, remotesessions.ErrFederatedConfiguration) {
		return oops.CodeFailedPrecondition, remotesessions.ErrFederatedConfiguration
	}
	if errors.Is(cause, remotesessions.ErrFederatedIdentity) {
		return oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity
	}
	return oops.CodeUnavailable, errors.New("federated login dependency unavailable")
}

// Call only for a consumed callback (or a failed preparation whose state was
// removed), so retries and replays cannot inflate terminal flow counters.
func (s *Service) finishFederatedFailure(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState, stage mcpmetrics.OAuthFlowStage, code oops.Code, cause error, message string, declined bool) error {
	ctx := r.Context()
	oauthCode := "server_error"
	if declined || code == oops.CodeForbidden || code == oops.CodeUnauthorized {
		oauthCode = "access_denied"
	}
	if code == oops.CodeUnavailable {
		oauthCode = "temporarily_unavailable"
	}
	var responseErr error
	var redirect string
	if !state.FirstParty {
		issuer, err := s.issuerURL(endpoint, state.mintOriginOr(s.serverURL.String()))
		if err == nil {
			redirect, err = buildClientRedirect(clientRedirectParams{RedirectURI: state.RedirectURI, Issuer: issuer, Code: "", State: state.State, ErrorCode: oauthCode, ErrorDescription: message})
		}
		if err != nil {
			responseErr = oops.E(oops.CodeUnexpected, nil, "Unable to return login error to client")
			declined = false
		}
	}
	if declined {
		s.metrics.RecordOAuthFlowDeclined(ctx, state.oauthFlow(endpoint.Slug), stage)
	} else {
		s.metrics.RecordOAuthFlowFailed(ctx, state.oauthFlow(endpoint.Slug), stage)
	}
	// Keep the OAuth redirect classification above while rendering browser
	// request failures inline as 400 rather than an HTTP authentication challenge.
	inlineCode := code
	if state.FirstParty && inlineCode == oops.CodeUnauthorized {
		inlineCode = oops.CodeBadRequest
	}
	failure := oops.E(inlineCode, cause, "%s", message).LogError(ctx, s.logger)
	if responseErr != nil {
		return responseErr
	}
	if state.FirstParty {
		if declined {
			return fmt.Errorf("complete identity login: %w", s.firstPartyBrowserError(oops.WithBrowserReason(failure, oauthui.ReasonCanceled), state.connectionPopup()))
		}
		return s.firstPartyBrowserError(failure, state.connectionPopup())
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, redirect, http.StatusFound)
	return nil
}

// NewFederatedDelegationConsumer installs the AIM-69 persistence and policy
// adapter. No changes are made to deployments that leave the consumer unset.
func NewFederatedDelegationConsumer(service *remotesessions.DelegationService) FederatedLoginConsumer {
	return &federatedDelegationConsumer{service: service}
}

type federatedDelegationConsumer struct {
	service *remotesessions.DelegationService
}

func (c *federatedDelegationConsumer) ShouldRequestFederatedOffline(ctx context.Context, request FederatedOfflineRequest) (bool, error) {
	if c.service == nil || request.Provider == nil || request.UserID == "" || request.ConfigurationHash == "" || request.ConfigurationHash != request.Provider.OfflineConfigurationHash() {
		return false, remotesessions.ErrFederatedConfiguration
	}
	status, err := c.service.OfflineStatus(ctx, request.Provider, request.UserID)
	if err != nil {
		return false, fmt.Errorf("read federated offline status: %w", err)
	}
	return !status.UsableRefresh && (!status.Refused || request.ExplicitRetry), nil
}

func (c *federatedDelegationConsumer) ConsumeFederatedLogin(ctx context.Context, login AuthorizedFederatedLogin) error {
	if c.service == nil || login.Provider == nil || login.UserID == "" || login.ConfigurationHash == "" || login.ConfigurationHash != login.Provider.OfflineConfigurationHash() {
		return remotesessions.ErrFederatedConfiguration
	}
	if login.OptionalRefused {
		if !login.OfflineRequested || login.Identity != nil {
			return remotesessions.ErrFederatedIdentity
		}
		if err := c.service.RecordOfflineRefusal(ctx, login.Provider, login.UserID); err != nil {
			return fmt.Errorf("record federated offline refusal: %w", err)
		}
		return nil
	}
	if err := c.service.RetainVerifiedLogin(ctx, login.Provider, login.UserID, login.Identity, login.OfflineRequested); err != nil {
		return fmt.Errorf("retain verified federated login: %w", err)
	}
	return nil
}

// retryFederatedDelegation starts a fresh minimal login, not an offline prompt.
// The action endpoint has already checked method, endpoint, CSRF, and resolution.
// Retain the original TTL and bind the renewed login to the canonical human.
func (s *Service) retryFederatedDelegation(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState) error {
	ctx := r.Context()
	if _, ok := s.federatedLoginConsumer.(FederatedOfflinePolicy); !ok {
		return oops.E(oops.CodeFailedPrecondition, nil, "Delegation retry is unavailable")
	}
	if state.Subject == nil || state.Subject.Kind != urn.SessionSubjectKindUser || state.AuthorizerUserID == "" || state.Subject.ID != state.AuthorizerUserID || state.Federation != nil || state.CreatedAt.IsZero() || time.Since(state.CreatedAt) > state.TTL() || state.CreatedAt.After(time.Now().Add(time.Minute)) {
		return oops.E(oops.CodeBadRequest, nil, "Delegation retry requires a resolved human login")
	}
	if state.AuthorizerImpersonated == nil || *state.AuthorizerImpersonated {
		return oops.E(oops.CodeForbidden, nil, "Delegation retry requires a non-impersonated login")
	}
	if state.DelegationRetryUsed {
		return oops.E(oops.CodeFailedPrecondition, nil, "Delegation retry was already used. Restart login")
	}
	humanID := state.AuthorizerUserID
	member, err := s.identityResolver.IsOrganizationMember(ctx, endpoint.OrganizationID, humanID)
	if err != nil {
		return oops.E(oops.CodeUnavailable, nil, "Organization verification is unavailable")
	}
	if !member {
		return oops.E(oops.CodeForbidden, nil, "Your account is not provisioned for this organization")
	}
	provider, issuerID, clientID, _, err := s.federatedProvider(ctx, endpoint)
	if err != nil {
		code, cause := federatedFailure(err)
		return oops.E(code, cause, "Trusted login configuration is unavailable")
	}
	if provider == nil {
		return oops.E(oops.CodeFailedPrecondition, nil, "Trusted login configuration is unavailable")
	}
	if !state.FederatedBinding.matches(issuerID, clientID, provider) {
		return oops.E(oops.CodeFailedPrecondition, nil, "Trusted login binding changed. Restart login")
	}
	// Membership and provider resolution can outlive the action preflight.
	// Recheck authority before spending the single-use retry challenge.
	if err := endpoint.ValidateLiveChallenge(ctx, s.db, state.Endpoint); err != nil {
		return oauthAuthorityError(err)
	}
	consumed, err := s.authnChallengeCache.GetAndDelete(ctx, "authnChallenge:"+state.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, nil, "Delegation retry state was already consumed or expired")
	}
	if consumed.Subject == nil || consumed.Subject.Kind != urn.SessionSubjectKindUser || consumed.Subject.ID != humanID || consumed.AuthorizerUserID != humanID || consumed.CSRFToken != state.CSRFToken || consumed.Federation != nil || consumed.AuthorizerImpersonated == nil || *consumed.AuthorizerImpersonated || consumed.DelegationRetryUsed || !consumed.FederatedBinding.matches(issuerID, clientID, provider) {
		return oops.E(oops.CodeBadRequest, nil, "Delegation retry identity changed")
	}
	if err := endpoint.ValidateChallenge(ctx, consumed.Endpoint, consumed.UserSessionIssuerID); err != nil {
		return oauthAuthorityError(err)
	}
	consumed.ID = uuid.NewString()
	consumed.Subject = nil
	consumed.AuthorizerUserID = ""
	consumed.DelegationRetryUsed = true
	target, err := s.prepareBoundFederatedLogin(w, r, endpoint, &consumed, humanID)
	if err != nil {
		code, cause := federatedFailure(err)
		return oops.E(code, cause, "Trusted login configuration is unavailable")
	}
	if target == nil {
		return oops.E(oops.CodeFailedPrecondition, nil, "Trusted login configuration is unavailable")
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target.String(), http.StatusSeeOther)
	return nil
}
