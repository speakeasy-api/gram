// OAuth 2.1 authorization endpoint (RFC 6749 §4.1.1) on the issuer-gated
// authn-challenge surface. Mints an AuthnChallengeState in Redis and 302s
// the user to either the Speakeasy IDP (private toolsets) or the consent
// UI (public toolsets).

package mcp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcproute"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// HandleAuthorize implements the OAuth 2.1 authorization endpoint (RFC 6749
// §4.1.1) on the issuer-gated authn-challenge surface. Mounted at
// `GET /mcp/{mcpSlug}/authorize`.
//
// Flow:
//   - validate the request (response_type=code, S256 PKCE, known client,
//     allowed redirect_uri)
//   - mint an AuthnChallengeState in Redis carrying the request context
//   - branch on the server's hosting privacy:
//   - private: 302 to the Speakeasy IDP login page; on
//     return HandleIDPCallback stamps `user:<id>` onto the state
//   - public: stamp an anonymous subject, then 302 directly
//     to /connect
func (s *Service) HandleAuthorize(w http.ResponseWriter, r *http.Request) error {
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
	return s.ServeAuthorize(w, r, endpoint)
}

// ServeAuthorize is the post-resolution entry point for the OAuth 2.1
// authorize endpoint, called by HandleAuthorize after slug resolution.
func (s *Service) ServeAuthorize(w http.ResponseWriter, r *http.Request, endpoint *ResolvedMcpEndpoint) error {
	if s.redirectToAuthorizationServer(w, r, endpoint) {
		return nil
	}
	ctx := r.Context()
	logger := endpoint.LogWith(s.logger)

	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppUnverified), mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.FromRequest(r))
	defer t.Finish(ctx)

	req := usersessions.AuthorizationRequestFromQuery(r.URL.Query())
	req.SetDefaults()
	page := authorizationErrorPage(nil, req.ClientID, authorizeServerName(endpoint))

	// Stamp the presented client_id before anything can reject the request.
	// Without this it only reaches the logs on the post-resolution "oauth
	// flow started" line, so every REJECTED attempt — an unknown client, a
	// malformed CIMD document, an admission denial — is invisible by URI.
	// That URI is the single most useful field when diagnosing why a real
	// client cannot connect, since the client itself surfaces only the
	// error_description to its user.
	logger = logger.With(attr.SlogOAuthClientID(truncateClientIDForLog(req.ClientID)))

	// RFC 6749 §4.1.2.1 wants validation errors carried back to the client
	// via redirect when we can trust the redirect_uri, and surfaced inline
	// otherwise. That motivates the two-phase split: validate the fields
	// needed to match the URI first, then validate the rest.
	if err := req.ValidateRedirectableFields(); err != nil {
		s.refusedWithoutRow(ctx, t, "authorize_invalid_request")
		return writeAuthorizeOAuthError(ctx, w, logger, http.StatusBadRequest, page, err)
	}

	// The origin of the endpoint's resource. It is the mint origin by
	// definition — the challenge below snapshots it — and the issuer derives
	// from it, so both the error redirect below and every response built later
	// in the flow agree on it. On the authentication host it is the platform
	// origin, and on a shared authorization server it is the origin of the
	// resource the client named.
	baseURL := s.resourceBaseURL(r, endpoint)

	// One snapshot drives admission, the AI tool block check and attribution here.
	clientCatalog := s.aiCatalog.SnapshotFor(ctx)

	// A client_id naming this endpoint is a misconfigured client, not a client
	// metadata document. Refused ahead of admission so every admission mode
	// gives the same actionable answer, and ahead of the fetch it would
	// otherwise send back to this server.
	namesEndpoint, err := s.clientIDNamesEndpoint(endpoint, baseURL, req.ClientID)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "check client_id against endpoint URLs").LogError(ctx, logger)
	}
	if namesEndpoint {
		logger.InfoContext(ctx, "oauth authorize rejected client_id naming this endpoint", attr.SlogOAuthFailureReason(clientIDNamesEndpointReason))
		s.refusedWithoutRow(ctx, t, clientIDNamesEndpointReason)
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidClient, clientIDNamesEndpointDescription)
	}

	// URL-shaped client_ids resolve via CIMD here (admission-gated, inside
	// the resolver). All resolution failures render inline per RFC 6749
	// §4.1.2.1 — the redirect_uri of an unresolved client cannot be
	// trusted — and a document fetch failure aborts the request per
	// draft-ietf-oauth-client-id-metadata-document-02 §5.1 (fail closed,
	// no stale fallback).
	// A callback host the loaded policy already denies is refused before a
	// client metadata document is fetched, so the request is not answered
	// with a retryable fetch failure. Requests that proceed still have to
	// match a registered redirect_uri below.
	if cimd.IsClientIDURL(req.ClientID) && !oauthwire.RedirectHostAllowed(endpoint.allowedRedirectHosts, req.RedirectURI) {
		t.Scope(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, req.ClientID, mcpconnectionattempts.ClientIDNotAdmitted)))
		t.Refuse(ctx, mcpconnectionattempts.CodeRedirectHostDenied)
		page.Reason = oauthui.ReasonInvalidClient
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidRequest, oauthwire.RedirectHostDeniedDescription)
	}

	var client *usersessions_repo.UserSessionClient
	if req.ClientID == dashboardInspectClientID {
		redirectURIs := s.dashboardInspectRedirectURIs()
		if !slices.Contains(redirectURIs, req.RedirectURI) {
			// This client ID is recognized by the server before it has a row.
			t.Scope(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, req.ClientID, mcpconnectionattempts.ClientIDAdmitted)))
			t.Refuse(ctx, mcpconnectionattempts.CodeRedirectURIMismatch)
			page.Reason = oauthui.ReasonInvalidClient
			return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, "invalid_request", "redirect_uri is not registered for this client")
		}
		client, err = s.registerDashboardInspectClient(ctx, logger, endpoint, clientCatalog, redirectURIs)
	} else {
		client, err = s.resolveUserSessionClient(ctx, logger, endpoint, clientCatalog, req.ClientID, resolveClientCIMD)
	}
	if err != nil {
		if admissionErr, ok := errors.AsType[*admission.DenialError](err); ok {
			page.Reason = oauthui.ReasonOrganizationBlocked
			t.Scope(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, req.ClientID, mcpconnectionattempts.ClientIDNotAdmitted)))
			t.Refuse(ctx, mcpconnectionattempts.CodeCIMDAdmissionDenied)
			// Checked before the generic *oauthwire.Error branch below, since an
			// admission denial is policy rather than a spec violation and
			// carries its own actionable description. Already logged with
			// the presented client_id inside admitCIMDClient.
			return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidClient, admissionErr.Description())
		}
		if oauthErr, ok := errors.AsType[*oauthwire.Error](err); ok {
			t.Scope(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, req.ClientID, mcpconnectionattempts.ClientIDNotAdmitted)))
			t.Refuse(ctx, mcpconnectionattempts.CodeCIMDMetadataInvalid)
			code := oauthErr.Code
			if code == oautherr.CodeInvalidClientMetadata || code == oautherr.CodeInvalidRedirectURI {
				code = oautherr.CodeInvalidClient
			}
			return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, code, oauthErr.Description)
		}
		if fetchFailed, invalid, limited := errors.Is(err, errCIMDFetchFailed), errors.Is(err, errCIMDDocumentInvalid), errors.Is(err, errCIMDFirstFetchLimited); fetchFailed || invalid || limited {
			// One response for both. This endpoint is unauthenticated, and a
			// response that told an unreachable host apart from a reachable
			// one serving a bad document would let any caller probe hosts
			// through Speakeasy. The cause may also name internal network
			// conditions (SSRF denials, DNS failures), so it stays in the log.
			// The causes stay apart in the connection-attempt record only. A
			// limited caller never reached the app, so that is recorded as a
			// local refusal rather than a problem with the app.
			logger.InfoContext(ctx, "cimd client resolution failed", attr.SlogError(err))
			t.Scope(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, req.ClientID, mcpconnectionattempts.ClientIDNotAdmitted)))
			code := mcpconnectionattempts.CodeCIMDFetchFailed
			switch {
			case invalid:
				code = mcpconnectionattempts.CodeCIMDMetadataInvalid
			case limited:
				code = mcpconnectionattempts.CodeTransientFailure
			}
			t.Refuse(ctx, code)
			return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidClient, cimdClientUnusableDescription)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			s.refusedWithoutRow(ctx, t, "authorize_unknown_client_id")
			return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidClient, "unknown client_id")
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "lookup MCP sign-in client").LogError(ctx, logger)
	}
	page = authorizationErrorPage(client, req.ClientID, authorizeServerName(endpoint))
	t.Scope(connectionScope(endpoint, mcpconnectionattempts.AppOf(clientCatalog, req.ClientID, mcpconnectionattempts.ClientIDAdmitted)))
	t.With(mcpconnectionattempts.UserSessionClient(client.ID))
	if !redirectURIMatches(client, req.RedirectURI) {
		t.Refuse(ctx, mcpconnectionattempts.CodeRedirectURIMismatch)
		page.Reason = oauthui.ReasonInvalidClient
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, "invalid_request", "redirect_uri is not registered for this client")
	}
	// A client registered before the capture-host rule existed still holds the
	// URI it registered. Only that rule is rechecked here, inline, so no code
	// is sent to it; the full validator would also refuse older clients whose
	// URIs predate rules that carry no capture risk.
	if oauthwire.IsCaptureRedirectURI(req.RedirectURI) {
		logger.WarnContext(ctx, "oauth authorize rejected registered redirect_uri", attr.SlogOAuthFailureReason("redirect_uri_not_permitted"))
		t.Refuse(ctx, mcpconnectionattempts.CodeRedirectURIBlocked)
		page.Reason = oauthui.ReasonInvalidClient
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, "invalid_request", "redirect_uri is not permitted")
	}

	// Shadow AI blocking, refused inline for the same reason an admission
	// denial is: it is policy about the client itself, so forwarding it to
	// the client's redirect_uri would hand a blocked tool a normal-looking
	// error page instead of telling the person what happened. It runs after
	// resolution because only a resolved client_id is a credential the server
	// verified.
	//
	// A retryable gateway failure is held until the redirect host policy below
	// is read, so a callback host the policy denies is reported as such
	// instead of as a failure worth retrying.
	gatewayErr := s.checkAIToolGatewayBlock(ctx, logger, clientCatalog, endpoint.OrganizationID, req.ClientID)
	if blockedErr, ok := errors.AsType[*AIToolBlockedError](gatewayErr); ok {
		t.Refuse(ctx, mcpconnectionattempts.CodeAIToolBlocked)
		page.Reason = oauthui.ReasonOrganizationBlocked
		page.ClientName = blockedErr.DisplayName
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidClient, blockedErr.Description())
	}

	// Resolving the client may have fetched its metadata document, and the
	// gateway check reads organization settings, so the policy may have
	// changed since the endpoint loaded. The issuer's redirect host policy is
	// read again before a challenge starts or a callback URL is built.
	allowed, err := currentIssuerRedirectAllowed(ctx, usersessions_repo.New(s.db), endpoint, req.RedirectURI)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnavailable, err, "read issuer redirect policy").LogError(ctx, logger)
	}
	if !allowed {
		t.Refuse(ctx, mcpconnectionattempts.CodeRedirectHostDenied)
		page.Reason = oauthui.ReasonInvalidClient
		return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidRequest, oauthwire.RedirectHostDeniedDescription)
	}

	if gatewayErr != nil {
		if errors.Is(gatewayErr, ErrAIToolBlockCheckUnavailable) {
			t.Refuse(ctx, mcpconnectionattempts.CodeAIToolCheckUnavailable)
			return writeAuthorizeError(ctx, w, logger, http.StatusServiceUnavailable, page, "temporarily_unavailable", "cannot determine whether this client is permitted right now")
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, gatewayErr, "check ai tool gateway block").LogError(ctx, logger)
	}

	// The RFC 9207 `iss` on every authorization response, equal to the AS
	// metadata issuer. It names the authentication host when the endpoint's
	// issuer opts in, and the endpoint's canonical URI otherwise.
	issuer, err := s.issuerURL(endpoint, baseURL)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build authorization response issuer").LogError(ctx, logger)
	}
	// The RFC 9728 protected-resource `resource`, which always stays on the
	// MCP host. It is what the RFC 8707 check below compares against: a value
	// the client was already handed.
	resource, err := endpoint.RootURL(baseURL)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build resource identifier").LogError(ctx, logger)
	}

	// Registered callbacks can still be attacker-controlled. Before authentication,
	// only loopback destinations receive automatic error redirects.
	validationErr := req.ValidatePostRedirect()
	refusal := mcpconnectionattempts.CodeInvalidRequest
	failureReason := ""
	if validationErr == nil {
		// RFC 8707 §2: a resource naming some other server means the client
		// believes it is getting a token for an endpoint this one will never mint
		// for. Reject it now instead of at first use.
		validationErr = oauthwire.ValidateResourceIndicators(req.Resources, resource)
		refusal = mcpconnectionattempts.CodeResourceMismatch
		failureReason = "resource_mismatch"
	}
	if validationErr != nil {
		t.Refuse(ctx, refusal)
		return writePreAuthenticationAuthorizeError(ctx, w, r, logger, issuer, req.RedirectURI, req.State, failureReason, page, validationErr)
	}

	challengeID := uuid.NewString()
	// flowID is the stable correlation key for this whole OAuth flow. It is
	// minted once here and preserved across the idp_callback cache-key
	// rotation and the consent→/token handoff, unlike challengeID which is
	// the (rotating) Redis cache key. From here on the request logger carries
	// it so every line in the flow shares one filterable value.
	flowID := uuid.NewString()
	logger = logger.With(attr.SlogOAuthFlowID(flowID))

	csrfToken, err := generateOpaqueToken()
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "generate consent csrf token").LogError(ctx, logger)
	}
	// Ambient cookies / Bearer tokens MUST NOT identify the caller on
	// this endpoint — /authorize is reachable cross-site, so honouring
	// them turns it into a CSRF primitive against the resulting
	// remote_sessions row. Public callers that want a user-bound
	// session opt in via requireUserIdentity; HandleIDPCallback then
	// stamps Subject from authoritative IDP claims.
	forceIDP := !endpoint.IsPublic || req.RequireUserIdentity

	var subject *urn.SessionSubject
	if !forceIDP {
		sub := urn.NewAnonymousSubject(uuid.NewString())
		subject = &sub
	}

	endpointRef, err := endpoint.EndpointRef(ctx, s.db, baseURL)
	if err != nil {
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, endpoint.UserSessionIssuerID.String(), endpoint.Slug, mcpmetrics.OAuthFlowStageAuthorize)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oauthAuthorityError(err).LogError(ctx, logger)
		}
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged)
		return oops.E(oops.CodeBadRequest, err, "capture OAuth endpoint authority").LogWarn(ctx, logger)
	}
	agentTarget, _ := agentAuthorizationTarget(endpoint)
	challengeState := AuthnChallengeState{ConnectPendingSignIn: false, CodeReconnect: nil, WorkloadReconnect: nil, FederatedBinding: nil, DelegationRetryUsed: false,
		Browser:                  nil,
		Federation:               nil,
		ID:                       challengeID,
		FlowID:                   flowID,
		UserSessionIssuerID:      endpoint.UserSessionIssuerID,
		AuthorizerUserID:         "",
		AuthorizerImpersonated:   nil,
		SignInID:                 nil,
		FreshLoginForced:         false,
		AccountSwitches:          0,
		AgentAuthorizationTarget: agentTarget,
		Endpoint:                 endpointRef,
		ClientID:                 req.ClientID,
		RedirectURI:              req.RedirectURI,
		State:                    req.State,
		CodeChallenge:            req.CodeChallenge,
		CodeChallengeMethod:      req.CodeChallengeMethod,
		CSRFToken:                csrfToken,
		Subject:                  subject,
		CreatedAt:                time.Now(),
		FirstParty:               false,
		BindingRefreshAttemptID:  "",
		ReauthenticateClientID:   uuid.Nil,

		// Auto-connect has not run for a challenge this new.
		AutoConnectDone: false,
		FocusServer:     "",
	}

	consentCookie, err := bindConsentBrowser(&challengeState, s.challengeAuthorizationServerBaseURL(endpoint, challengeState), challengeState.CreatedAt)
	if err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "bind consent browser").LogError(ctx, logger)
	}

	if err := s.authnChallengeCache.Store(ctx, challengeState); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "store authn challenge state").LogError(ctx, logger)
	}

	// Flow start: counted exactly once per minted challenge, the unit the
	// companion completion-ratio monitor divides terminal outcomes against.
	flow := oauthFlowFor(endpoint.UserSessionIssuerID.String(), endpoint.Slug, req.ClientID)
	s.metrics.RecordOAuthFlowStarted(ctx, flow)
	logger.InfoContext(ctx, "oauth flow started")
	attempt := challengeState.connectionAttempt(clientCatalog, endpoint)
	t.Attach(attempt)
	t.Consumed()
	s.connections.Start(ctx, attempt, mcpconnectionattempts.StepInboundAuthorize, mcpconnectionattempts.ResultAccepted,
		mcpconnectionattempts.FromRequest(r),
		mcpconnectionattempts.UserSessionIssuer(endpoint.UserSessionIssuerID),
		mcpconnectionattempts.UserSessionClient(client.ID),
		mcpconnectionattempts.Subject(subject),
	)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if forceIDP {
		federatedURL, err := s.prepareFederatedLogin(w, r, endpoint, &challengeState)
		if err != nil {
			_, _ = s.authnChallengeCache.GetAndDelete(ctx, "authnChallenge:"+challengeState.ID)
			allowed, policyErr := currentChallengeRedirectAllowed(ctx, usersessions_repo.New(s.db), endpoint, challengeState)
			if policyErr != nil {
				t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
				s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageAuthorize)
				return oops.E(oops.CodeUnavailable, policyErr, "read issuer redirect policy").LogError(ctx, logger)
			}
			if !allowed {
				t.Refuse(ctx, mcpconnectionattempts.CodeRedirectHostDenied)
				s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageAuthorize)
				page.Reason = oauthui.ReasonInvalidClient
				return writeAuthorizeError(ctx, w, logger, http.StatusBadRequest, page, oautherr.CodeInvalidRequest, oauthwire.RedirectHostDeniedDescription)
			}
			t.Refuse(ctx, federatedHappened(err))
			failureCode, cause := federatedFailure(err)
			return s.finishFederatedFailure(w, r, endpoint, challengeState, mcpmetrics.OAuthFlowStageAuthorize, failureCode, cause, "Federated login configuration is unavailable. Restart login or contact your administrator", false)
		}
		if federatedURL != nil {
			t.Continue()
			http.Redirect(w, r, federatedURL.String(), http.StatusFound)
			return nil
		}

		callbackURL, err := endpoint.IDPCallbackURL(s.outboundOrigin().String())
		if err != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageAuthorize)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "build IDP callback URL").LogError(ctx, logger)
		}
		idpURL, err := s.identityResolver.BuildAuthorizationURL(ctx, identity.AuthorizationURLParams{
			CallbackURL:     callbackURL,
			Scope:           "",
			State:           challengeID,
			ScopesSupported: nil,
			LoginHint:       "",
			ScreenHint:      identity.ScreenHintSignIn,
			Prompt:          "",
			OrganizationID:  "",
		})
		if err != nil {
			// A failure to build the IDP authorization URL typically means the
			// issuer's IDP wiring is misconfigured — a config-class flow failure.
			s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageAuthorize)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "build IDP authorization URL").LogError(ctx, logger)
		}
		http.SetCookie(w, consentCookie)
		t.Continue()
		http.Redirect(w, r, idpURL.String(), http.StatusFound)
		return nil
	}

	// Consent is an authorization server page, so it is served where the
	// issuer lives.
	consentURL, err := s.challengeConsentURL(endpoint, challengeState)
	if err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, flow, mcpmetrics.OAuthFlowStageAuthorize)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build consent URL").LogError(ctx, logger)
	}
	http.SetCookie(w, consentCookie)
	t.Continue()
	http.Redirect(w, r, consentURL, http.StatusFound)
	return nil
}

// writeAuthorizeOAuthError unwraps a *oauthwire.Error to its code +
// description and forwards to writeAuthorizeError. Falls back to a generic
// invalid_request if err is something else (shouldn't happen — Validate
// returns *oauthwire.Error).
func writeAuthorizeOAuthError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, status int, page oauthui.AuthorizationError, err error) error {
	if oauthErr, ok := errors.AsType[*oauthwire.Error](err); ok {
		return writeAuthorizeError(ctx, w, logger, status, page, oauthErr.Code, oauthErr.Description)
	}
	return writeAuthorizeError(ctx, w, logger, status, page, "invalid_request", err.Error())
}

// writePreAuthenticationAuthorizeError sends errors to a registered callback
// automatically only for loopback destinations. Other callbacks require an
// explicit user click, preventing DCR and CIMD phishing redirects (RFC 9700 §4.11.2).
// failureReason preserves resource-rejection telemetry across response modes.
// page names the client and server the way the consent page does; its error
// and callback fields are filled in here.
func writePreAuthenticationAuthorizeError(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *slog.Logger, issuer, redirectURI, originalState, failureReason string, page oauthui.AuthorizationError, err error) error {
	code := "invalid_request"
	description := err.Error()
	if oauthErr, ok := errors.AsType[*oauthwire.Error](err); ok {
		code = oauthErr.Code
		description = oauthErr.Description
	}
	args := []any{
		attr.SlogOAuthError(code),
		attr.SlogOAuthErrorDescription(description),
	}
	if failureReason != "" {
		args = append(args, attr.SlogOAuthFailureReason(failureReason))
	}
	logger.InfoContext(ctx, "authorize request rejected before authentication", args...)
	redirect, err := buildClientRedirect(clientRedirectParams{
		RedirectURI:      redirectURI,
		Issuer:           issuer,
		Code:             "",
		State:            originalState,
		ErrorCode:        code,
		ErrorDescription: description,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "build client redirect").LogError(ctx, logger)
	}
	if !oauthwire.MayAutoRedirectBeforeAuthentication(redirectURI) {
		page.CallbackURL, page.Code, page.Description = redirect, code, description
		if err := oauthui.WriteAuthorizationError(ctx, w, page); err != nil {
			return oops.E(oops.CodeUnexpected, err, "render authorization error page").LogError(ctx, logger)
		}
		return nil
	}
	http.Redirect(w, r, redirect, http.StatusFound)
	return nil
}

// authorizeServerName names the server on a page shown before sign-in: a private
// server's name is not public, so it keeps the slug the caller already has.
func authorizeServerName(endpoint *ResolvedMcpEndpoint) string {
	if endpoint.IsPublic {
		return consentServerName(endpoint)
	}
	return endpoint.Slug
}

// authorizationErrorPage names the client and server on the authorization
// error page as the consent page does. clientID is the value the request
// presented, which the browser already holds.
func authorizationErrorPage(client *usersessions_repo.UserSessionClient, clientID, serverName string) oauthui.AuthorizationError {
	page := oauthui.AuthorizationError{
		Recovery:       nil,
		Popup:          false,
		Setup:          false,
		Status:         http.StatusBadRequest,
		Reason:         oauthui.ReasonDefault,
		ErrorID:        "",
		CallbackURL:    "",
		Code:           "",
		Description:    "",
		ClientName:     "",
		ClientID:       clientID,
		ClientIDOrigin: "",
		ServerName:     serverName,
		ProviderName:   "",
		AdminDetail:    "",
	}
	if client == nil {
		return page
	}
	page.ClientName = client.ClientName
	if client.ClientIDMetadataUri.Valid {
		if u, err := url.Parse(client.ClientIDMetadataUri.String); err == nil {
			page.ClientIDOrigin = u.Host
		}
	}
	return page
}

// writeAuthorizeError refuses an inline authorization request without following
// an unvalidated callback. Its public status and OAuth code remain unchanged.
func writeAuthorizeError(ctx context.Context, w http.ResponseWriter, logger *slog.Logger, status int, page oauthui.AuthorizationError, code, description string) error {
	logger.InfoContext(ctx, "authorize request rejected", attr.SlogOAuthError(code), attr.SlogOAuthErrorDescription(description))
	page.Status, page.Code, page.Description = status, code, description
	if page.Reason == oauthui.ReasonDefault && code == oautherr.CodeInvalidClient {
		page.Reason = oauthui.ReasonInvalidClient
	}
	if err := oauthui.WriteAuthorizationError(ctx, w, page); err != nil {
		return oops.E(oops.CodeUnexpected, err, "write authorize error page").LogError(ctx, logger)
	}
	return nil
}
