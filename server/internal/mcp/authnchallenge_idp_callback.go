// IDP callback handler for the issuer-gated authn-challenge surface.
// Pairs with remote_login_callback (in remotesessions/) — the other
// callback on this surface, used for outbound authorization servers
// (Linear, Notion, etc.). Reading the two side-by-side: the IDP returns user
// identity; the outbound authorization server returns resource-access tokens.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	redisCache "github.com/go-redis/cache/v9"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth/identity"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/networkingress"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// HandleIDPCallback is the GET endpoint the IDP redirects back to after the
// user authenticates on the private-toolset path. Mounted at
// `GET /mcp/idp_callback` (WorkOS) and `GET /mcp/idp_callback/{clientID}`
// (federated logins); the legacy `GET /mcp/{mcpSlug}/idp_callback`
// route is still accepted, but the toolset is resolved from the stored
// AuthnChallengeState.
//
// Without a trusted client it drives the unchanged WorkOS bootstrap. With an
// explicit trusted client it verifies OIDC identity and resolves an existing
// provisioned human without creating or synchronizing users.
//
// Side effects on success: AuthnChallengeState rewrite (subject stamped);
// WorkOS alone may upsert users. Federation offers ephemeral credentials only
// to an explicitly installed, post-authorization consumer. No chat session
// persists.
func (s *Service) HandleIDPCallback(w http.ResponseWriter, r *http.Request) (retErr error) {
	ctx := r.Context()
	routeMcpSlug := chi.URLParam(r, "mcpSlug")
	routeClientID := chi.URLParam(r, "clientID")
	logger := s.logger

	q := r.URL.Query()
	stateID := q.Get("state")
	if stateID == "" {
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "state is required").LogError(ctx, logger), oauthui.ReasonInvalidLink))
	}

	// Peek first so a transient live-authority lookup can return 503 without
	// burning the single-use callback state. After validation below, GETDEL
	// atomically elects one callback winner before any identity side effects.
	challengeState, err := s.authnChallengeCache.Get(ctx, "authnChallenge:"+stateID)
	if err != nil {
		if !errors.Is(err, redisCache.ErrCacheMiss) {
			return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeUnavailable, err, "login state is temporarily unavailable").LogError(ctx, logger), oauthui.ReasonUnavailable))
		}
		// No challenge in hand (expired / replayed / never existed): nothing to
		// attribute to an issuer, and an expired state is closer to abandonment
		// than a flow failure, so it is left to the started-without-terminal gap.
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge state not found or expired").LogWarn(ctx, logger), oauthui.ReasonExpired))
	}

	if challengeState.FirstParty {
		defer func() { retErr = s.firstPartyBrowserError(retErr, challengeState.connectionPopup()) }()
	}

	if managedRestartAtConsent(challengeState) {
		return invalidManagedRestartBrowser()
	}

	if challengeState.Subject != nil || challengeState.AuthorizerUserID != "" {
		// Resolved identities cannot be replaced, even in malformed legacy state.
		// Consume the invalid callback key before rejecting it.
		if _, err := s.authnChallengeCache.GetAndDelete(ctx, "authnChallenge:"+stateID); err != nil {
			return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge state not found or expired").LogWarn(ctx, logger), oauthui.ReasonExpired))
		}
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "authn challenge identity is already resolved").LogWarn(ctx, logger), oauthui.ReasonExpired))
	}

	// Challenge in hand: correlate every subsequent log line by flow_id, and
	// use the cached ref's issuer/slug for flow metrics until the endpoint is
	// re-resolved below.
	logger = logger.With(attr.SlogOAuthFlowID(challengeState.FlowID))
	issuerID := challengeState.UserSessionIssuerID.String()
	mcpSlug := challengeState.Endpoint.McpSlug

	if mcpSlug == "" {
		// Corrupted in-flight state (a code/data integrity failure), terminal
		// for the flow.
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		return oops.E(oops.CodeBadRequest, nil, "mcp slug is missing from authn challenge state").LogError(ctx, logger)
	}
	if routeMcpSlug != "" && routeMcpSlug != mcpSlug {
		// State-confusion guard (state minted for a different route). Attacker-
		// controllable, so deliberately NOT counted as a flow failure.
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "authn challenge state does not match this MCP server").LogWarn(ctx, logger), oauthui.ReasonInvalidLink))
	}
	if routeClientID != "" && (challengeState.Federation == nil || routeClientID != challengeState.Federation.ClientID.String()) {
		// Per-client callbacks serve only their own federated client, never WorkOS. Attacker-controllable.
		logger.InfoContext(ctx, "federated callback rejected", attr.SlogOAuthFederatedCallbackRejectReason("client_mismatch"))
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "authn challenge state does not match this callback"), oauthui.ReasonInvalidLink))
	}
	if federation := challengeState.Federation; federation != nil {
		// Validate before GETDEL so a misrouted callback cannot burn the single-use state.
		if reason := federatedCallbackMisrouted(r, federation, routeClientID, requestorigin.BaseURL(ctx, s.serverURL.String())); reason != "" {
			logger.InfoContext(ctx, "federated callback rejected", attr.SlogOAuthFederatedCallbackRejectReason(reason))
			return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "authn challenge state does not match this callback"), oauthui.ReasonInvalidLink))
		}
	}
	endpoint, err := s.loadResolvedMcpEndpointByRef(ctx, challengeState.Endpoint)
	if err != nil {
		// The endpoint backing an in-flight challenge could not be re-resolved
		// (e.g. toolset removed mid-flow) — a config-class terminal failure.
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		if errors.Is(err, errToolsetEndpointMismatch) {
			return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge endpoint does not match the endpoint that started the flow").LogWarn(ctx, logger), oauthui.ReasonInvalidLink))
		}
		return err
	}
	authorityStarted := time.Now()
	if err := endpoint.ValidateGlobalChallenge(ctx, s.db, challengeState.Endpoint, challengeState.UserSessionIssuerID); err != nil {
		s.recordPrivateOAuthAuthority(ctx, challengeState.Endpoint.Authority, authorityStarted, err)
		s.recordIDPAuthorityRefusal(ctx, logger, endpoint, challengeState, mcpconnectionattempts.FromRequest(r), err)
		if errors.Is(err, networkingress.ErrAuthorityUnavailable) {
			s.metrics.RecordOAuthAuthorityUnavailable(ctx, issuerID, mcpSlug, mcpmetrics.OAuthFlowStageIDPCallback)
			return oops.E(oops.CodeUnavailable, err, "private OAuth authority lookup is unavailable").LogError(ctx, logger)
		}
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge endpoint authority changed while the flow was in progress").LogWarn(ctx, logger), oauthui.ReasonInvalidLink))
	}
	s.recordPrivateOAuthAuthority(ctx, challengeState.Endpoint.Authority, authorityStarted, nil)

	// Ready bootstrap URLs carry no browser proof themselves. Check the
	// host-only callback cookie before consuming state so a copied URL cannot
	// prevent the initiating browser from completing its login (including retries).
	if federation := challengeState.Federation; federation != nil && federation.StartPhase == "ready" {
		if err := validateChallengeBrowser(r, challengeState, true); err != nil {
			// An unbound request must neither consume state nor redirect to a
			// destination the issuer no longer permits. The authority check
			// above reads the database, so the policy is read live here.
			allowed, err := currentChallengeRedirectAllowed(ctx, usersessions_repo.New(s.db), endpoint, challengeState)
			if err != nil {
				return oops.E(oops.CodeUnavailable, err, "read issuer redirect policy").LogError(ctx, logger)
			}
			if !allowed {
				return redirectHostCallbackError(ctx, logger)
			}
			s.connections.Step(ctx, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeSessionChanged, mcpconnectionattempts.FromRequest(r))
			return s.finishFederatedFailure(w, r, endpoint, challengeState, mcpmetrics.OAuthFlowStageIDPCallback, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "Login browser binding is invalid. Restart login", false)
		}
	}

	// A first-party browser proves its cookie before the callback can spend the
	// state, so a copied callback URL cannot end the owner's sign-in.
	if browser := challengeState.Browser; challengeState.FirstParty && challengeState.Federation == nil && browser != nil {
		if browserBindingExpired(challengeState, time.Now()) {
			s.endAttemptOnce(ctx, logger, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeExpired, mcpconnectionattempts.FromRequest(r))
			return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, errChallengeBrowserExpired, "sign-in took too long").LogWarn(ctx, logger), oauthui.ReasonExpired))
		}
		if q.Get("federated_start") == "1" && q.Get("code") == "" && q.Get("error") == "" {
			return s.continueFirstPartyBrowserHandoff(w, r, endpoint, challengeState)
		}
		if (browser.Handoff != "" && browser.Handoff != browserHandoffLogin) || !browserCookieMatches(r, browser.CookieID, browser.CallbackHash) {
			s.connections.Step(ctx, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.CodeSessionChanged, mcpconnectionattempts.FromRequest(r))
			return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "sign-in browser binding is invalid").LogWarn(ctx, logger), oauthui.ReasonSessionChanged))
		}
	}

	challengeState, err = s.authnChallengeCache.GetAndDelete(ctx, "authnChallenge:"+stateID)
	if err != nil {
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge state not found or expired").LogWarn(ctx, logger), oauthui.ReasonExpired))
	}
	// The state is spent, so whatever does not redirect onward ends the attempt.
	t := s.connections.Track(connectionScope(endpoint, mcpconnectionattempts.AppOf(s.aiCatalog.SnapshotFor(ctx), challengeState.ClientID, mcpconnectionattempts.ClientIDAdmitted)), mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.FromRequest(r))
	t.Attach(challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint))
	t.Consumed()
	defer t.Finish(ctx)
	onward := func(err error) error {
		if err != nil {
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return err
		}
		t.Continue()
		return nil
	}
	// Reject identity replacement against the consumed value so invalid callbacks
	// stay single-use without consuming state on transient authority failures.
	if challengeState.Subject != nil || challengeState.AuthorizerUserID != "" {
		// A replay of a callback that already resolved: its flow goes on.
		t.Continue()
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, "authn challenge identity is already resolved").LogWarn(ctx, logger), oauthui.ReasonExpired))
	}
	// Recheck the consumed snapshot without another live lookup.
	if err := endpoint.validateChallengeRef(challengeState.Endpoint, challengeState.UserSessionIssuerID); err != nil {
		t.Refuse(ctx, mcpconnectionattempts.CodeConnectionChanged, mcpconnectionattempts.Detail("endpoint_authority"))
		return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, err, "authn challenge endpoint authority changed while the flow was in progress").LogWarn(ctx, logger), oauthui.ReasonInvalidLink))
	}

	logger = endpoint.LogWith(logger)
	// issuerID is unchanged (same issuer the ref resolved to); re-point mcpSlug
	// at the resolved endpoint's canonical slug for the flow-metric dimension.
	mcpSlug = endpoint.Slug

	if challengeRedirectHostDenied(endpoint, challengeState) {
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		t.Refuse(ctx, mcpconnectionattempts.CodeRedirectHostDenied)
		return redirectHostCallbackError(ctx, logger)
	}

	// This handler is registered at a global URL and so has no
	// customdomains.Context of its own; every URL it emits hangs off the
	// mint-time origin instead. Both responses it can produce — the forwarded
	// IDP error and the consent redirect — use this one value, so the client
	// sees the same origin whichever way the flow goes.
	baseURL := challengeState.mintOriginOr(s.serverURL.String())

	checkErrorRedirect := func() error {
		allowed, err := currentChallengeRedirectAllowed(ctx, usersessions_repo.New(s.db), endpoint, challengeState)
		if err != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, err, "read issuer redirect policy").LogError(ctx, logger)
		}
		if !allowed {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeRedirectHostDenied)
			return redirectHostCallbackError(ctx, logger)
		}
		return nil
	}
	finishFederation := func(what mcpconnectionattempts.Code, code oops.Code, cause error, message string, declined bool) error {
		if err := checkErrorRedirect(); err != nil {
			return err
		}
		t.Refuse(ctx, what)
		err := s.finishFederatedFailure(w, r, endpoint, challengeState, mcpmetrics.OAuthFlowStageIDPCallback, code, cause, message, declined)
		if what == mcpconnectionattempts.CodeNotOrgMember && challengeState.FirstParty {
			return oops.WithBrowserReason(err, oauthui.ReasonNoServerAccess)
		}
		return err
	}
	failFederationDependency := func(err error, message string) error {
		code, cause := federatedFailure(err)
		return finishFederation(federatedHappened(err), code, cause, message, false)
	}
	// Resolve through the live endpoint organization; a callback cannot select
	// a provider, and an in-flight challenge can never switch to or from WorkOS.
	optionalRefused := false
	provider, trustedIssuerID, trustedClientID, configuration, err := s.federatedProvider(ctx, endpoint)
	if err != nil {
		return failFederationDependency(err, "Login configuration is unavailable. Restart login or contact your administrator")
	}
	if (provider == nil) != (challengeState.Federation == nil) {
		return finishFederation(mcpconnectionattempts.CodeConnectionChanged, oops.CodeFailedPrecondition, remotesessions.ErrFederatedConfiguration, "Login configuration changed. Restart login or contact your administrator", false)
	}
	if federation := challengeState.Federation; federation != nil {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		for _, parameter := range []string{"state", "code", "iss", "error", "federated_start"} {
			if len(q[parameter]) > 1 {
				return finishFederation(mcpconnectionattempts.CodeSignInProviderError, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "Invalid login response", false)
			}
		}
		if reason := s.federatedCallbackRejectReason(r, &challengeState, routeClientID, endpoint.OrganizationID, trustedIssuerID, trustedClientID, configuration); reason != "" {
			logger.InfoContext(ctx, "federated callback rejected", attr.SlogOAuthFederatedCallbackRejectReason(reason))
			what := mcpconnectionattempts.CodeConnectionChanged
			if reason == "expired" {
				what = mcpconnectionattempts.CodeExpired
			}
			return finishFederation(what, oops.CodeFailedPrecondition, remotesessions.ErrFederatedConfiguration, "Login configuration changed or expired. Restart login", false)
		}
		if q.Get("federated_start") == "1" && q.Get("code") == "" && q.Get("error") == "" {
			if federation.StartPhase == "bootstrap" {
				if err := s.prepareFederatedBrowserHandoff(w, r, endpoint, &challengeState); err != nil {
					return failFederationDependency(err, "Federated browser handoff failed. Restart login")
				}
				t.Continue()
				return nil
			}
			if federation.StartPhase != "ready" || validateChallengeBrowser(r, challengeState, true) != nil {
				return finishFederation(mcpconnectionattempts.CodeSessionChanged, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "Login browser binding is invalid. Restart login", false)
			}
			if err := s.startFederatedLogin(w, r, &challengeState, provider); err != nil {
				return failFederationDependency(err, "Federated login is unavailable. Restart login or contact your administrator")
			}
			t.Continue()
			return nil
		}
		if err := validateFederatedBrowser(r, challengeState); err != nil || federation.StartPhase != "login" || q.Get("federated_start") != "" {
			return finishFederation(mcpconnectionattempts.CodeSessionChanged, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "Login browser binding is invalid. Restart login", false)
		}
		if err := provider.ValidateAuthorizationResponseIssuer(q); err != nil {
			return finishFederation(mcpconnectionattempts.CodeIssuerMismatch, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "Login provider response is invalid. Restart login", false)
		}
		// Provider errors are untrusted input, not safe browser/log messages.
		// WorkOS error propagation below is intentionally unchanged.
		if q.Get("error") != "" {
			if q.Get("error") == "access_denied" {
				if federation.OfflineRequested && federation.ValidatedUserID != "" && federation.ValidatedIdentity != nil && q.Get("code") == "" {
					optionalRefused = true
				} else {
					return finishFederation(mcpconnectionattempts.CodeProviderDenied, oops.CodeForbidden, nil, "Login was declined", true)
				}
			} else {
				return finishFederation(mcpconnectionattempts.CodeSignInProviderError, oops.CodeGatewayError, errors.New("federated provider returned an error"), "Federated login failed. Contact your administrator", false)
			}
		}
	}

	// If the IDP returned an error (user cancelled at the IDP, IDP refused
	// to authenticate, etc.) per OAuth 2.0, forward it back to the MCP
	// client with the same error code so the client can render an
	// appropriate message instead of seeing a generic "state and code are
	// required" 400.
	if idpErr := q.Get("error"); idpErr != "" && !optionalRefused {
		errDescription := q.Get("error_description")
		// First-party challenges have no MCP client to bounce the error back to
		// (no RedirectURI), so surface it directly. Declines are forbidden;
		// anything else is config/IDP trouble.
		if challengeState.FirstParty {
			if idpErr == "access_denied" {
				t.Refuse(ctx, mcpconnectionattempts.CodeProviderDenied)
				s.metrics.RecordOAuthFlowDeclined(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
				logger.InfoContext(ctx, "oauth flow declined at idp", attr.SlogOAuthError(idpErr), attr.SlogOAuthErrorDescription(errDescription))
				return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeForbidden, nil, "login was declined").LogWarn(ctx, logger), oauthui.ReasonCanceled))
			}
			label := oautherr.RegisteredCodeLabel(idpErr)
			failure := firstPartyIDPFailureOf(label)
			t.Refuse(ctx, failure.what, mcpconnectionattempts.Detail(label))
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			logger.InfoContext(ctx, "oauth flow failed at idp callback", attr.SlogOAuthError(idpErr), attr.SlogOAuthErrorDescription(errDescription))
			refusal := oops.E(failure.code, nil, "sign-in provider returned an error: %s", label)
			if failure.code == oops.CodeUnexpected {
				refusal = refusal.LogError(ctx, logger)
			} else {
				refusal = refusal.LogWarn(ctx, logger)
			}
			return fmt.Errorf("finish sign-in: %w", oops.WithBrowserReason(refusal, failure.page))
		}
		issuer, err := s.issuerURL(endpoint, baseURL)
		if err != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "build authorization response issuer").LogError(ctx, logger)
		}
		if err := checkErrorRedirect(); err != nil {
			return err
		}
		clientRedirect, err := buildClientRedirect(clientRedirectParams{
			RedirectURI:      challengeState.RedirectURI,
			Issuer:           issuer,
			Code:             "",
			State:            challengeState.State,
			ErrorCode:        idpErr,
			ErrorDescription: errDescription,
		})
		if err != nil {
			// Recorded as failed even for access_denied: the IDP error never
			// reached the client, so this flow ended on a fault. Exactly one
			// terminal outcome is counted per started flow either way.
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "build client redirect").LogError(ctx, logger)
		}
		// access_denied is the user opting out at the IDP — a decline, not an
		// errant config. Any other IDP error code (server_error, invalid_scope,
		// ...) points at IDP/config trouble. Both are terminal; bucket them
		// accordingly before bouncing the error back to the client.
		if idpErr == "access_denied" {
			t.Refuse(ctx, mcpconnectionattempts.CodeProviderDenied)
			s.metrics.RecordOAuthFlowDeclined(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			logger.InfoContext(ctx, "oauth flow declined at idp", attr.SlogOAuthError(idpErr), attr.SlogOAuthErrorDescription(errDescription))
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeSignInProviderError, mcpconnectionattempts.Detail(oautherr.RegisteredCodeLabel(idpErr)))
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			logger.InfoContext(ctx, "oauth flow failed at idp callback", attr.SlogOAuthError(idpErr), attr.SlogOAuthErrorDescription(errDescription))
		}
		http.Redirect(w, r, clientRedirect, http.StatusFound)
		return nil
	}

	code := q.Get("code")
	if code == "" && !optionalRefused {
		if challengeState.Federation != nil {
			return finishFederation(mcpconnectionattempts.CodeSignInProviderError, oops.CodeBadRequest, remotesessions.ErrFederatedIdentity, "Invalid login response", false)
		}
		// IDP returned neither code nor error — a broken IDP redirect.
		t.Refuse(ctx, mcpconnectionattempts.CodeSignInProviderError, mcpconnectionattempts.Detail("no_code"))
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		return oops.E(oops.CodeBadRequest, nil, "code is required").LogError(ctx, logger)
	}

	var federatedIdentity *remotesessions.FederatedIdentity
	var gramUserID string
	var exchange *signins.ExchangeParams
	impersonated := false
	if federation := challengeState.Federation; federation != nil {
		verified := federation.ValidatedIdentity
		if !optionalRefused {
			// The login's credentials are retained once verified, and the code
			// cannot be redeemed twice, so the organization's key must be able
			// to seal them before the provider is asked.
			if s.federatedLoginConsumer != nil {
				if err := s.remoteChallengeMgr.UpstreamTokens().RequireUsable(ctx, nil, conv.ToPGText(endpoint.OrganizationID)); err != nil {
					// Retryable for the caller, but recorded as a Speakeasy
					// fault: the identity provider was never asked.
					logger.WarnContext(ctx, "organization key cannot store federated login credentials", attr.SlogError(err))
					return finishFederation(mcpconnectionattempts.CodeTransientFailure, oops.CodeUnavailable, remotesessions.ErrFederatedUnavailable, "Sign-in is temporarily unavailable. Try again shortly", false)
				}
			}
			verified, err = s.remoteChallengeMgr.ExchangeFederatedCode(ctx, provider, federation.CallbackURL, code, federation.Nonce, federation.Verifier)
			if err != nil {
				return failFederationDependency(err, "Federated identity verification failed. Restart login or contact your administrator")
			}
			defer verified.DiscardCredentials()
		}
		if (federation.OfflineRequested || federation.ExplicitRetry) && (federation.ValidatedIdentity == nil || verified == nil || verified.Issuer != federation.ValidatedIdentity.Issuer || verified.Subject != federation.ValidatedIdentity.Subject) {
			return finishFederation(mcpconnectionattempts.CodeSessionChanged, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "The offline consent account must match the login account", false)
		}
		federatedIdentity = verified
		gramUserID, err = s.resolveFederatedHuman(ctx, endpoint, verified)
		if err != nil {
			var failure *oops.ShareableError
			if errors.As(err, &failure) && failure.Code == oops.CodeForbidden {
				return finishFederation(mcpconnectionattempts.CodeNotOrgMember, oops.CodeForbidden, errors.New("federated user is not provisioned"), "Your account is not provisioned for this organization. Contact your administrator", false)
			}
			return failFederationDependency(err, "Identity verification is temporarily unavailable. Restart login")
		}
		if (federation.OfflineRequested || federation.ExplicitRetry) && gramUserID != federation.ValidatedUserID {
			return finishFederation(mcpconnectionattempts.CodeSessionChanged, oops.CodeUnauthorized, remotesessions.ErrFederatedIdentity, "The offline consent account must match the login account", false)
		}
		// Hold only in this stack frame until organization authorization below.
	} else {
		// Preserve WorkOS bootstrap and membership synchronization unchanged.
		authenticatedAt := time.Now()
		idpUser, err := s.identityResolver.ExchangeCodeForTokens(ctx, code)
		if err != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			if !errors.Is(err, identity.ErrCodeRejected) {
				t.Refuse(ctx, mcpconnectionattempts.CodeIDPUnavailable, mcpconnectionattempts.Detail("code_exchange"))
				return oops.E(oops.CodeUnavailable, err, "failed to exchange IDP code").LogError(ctx, logger)
			}
			t.Refuse(ctx, mcpconnectionattempts.CodeSignInProviderError, mcpconnectionattempts.Detail("code_rejected"))
			return oops.E(oops.CodeBadRequest, err, "failed to exchange IDP code").LogWarn(ctx, logger)
		}
		login, err := s.identityResolver.CompleteIDPLogin(ctx, idpUser, identity.IDPLoginOptions{SkipMembershipSync: false, Attribution: nil})
		if errors.Is(err, identity.ErrUserBlocked) {
			userblock.LogRefusal(ctx, logger, "mcp_login", idpUser.Sub)
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeSignInProviderError, mcpconnectionattempts.Detail("code_rejected"))
			return oops.E(oops.CodeBadRequest, nil, "failed to exchange IDP code")
		}
		if err != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnexpected, err, "failed to bootstrap user").LogError(ctx, logger)
		}
		gramUserID = login.UserID
		impersonated = idpUser.ImpersonatorEmail() != ""
		exchange = &signins.ExchangeParams{
			Flow:                   signins.FlowMCPAuthorize,
			WorkOSOrganizationID:   idpUser.OrganizationID,
			ExpectedOrganizationID: endpoint.OrganizationID,
			UserID:                 gramUserID,
			WorkOSSessionID:        idpUser.WorkOSSessionID,
			AuthenticationMethod:   idpUser.AuthenticationMethod,
			Evidence: signins.Evidence{
				HostedDomain:        idpUser.Evidence.HostedDomain,
				HostedDomainChecked: idpUser.Evidence.HostedDomainChecked,
				TenantID:            idpUser.Evidence.TenantID,
				VerifiedEmail:       idpUser.Evidence.VerifiedEmail,
				IDPAuthenticatedAt:  idpUser.Evidence.AuthenticatedAt,
			},
			Impersonated:    impersonated,
			AuthenticatedAt: authenticatedAt,
		}
	}

	signedInSubject := urn.NewUserSubject(gramUserID)
	t.With(mcpconnectionattempts.Subject(&signedInSubject))

	// Resolve identity first, then enforce the reconnect owner before recording
	// a sign-in or handing federated credentials to any consumer.
	if err := challengeState.CodeReconnect.authorize(gramUserID, impersonated, time.Now()); err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		logger.WarnContext(ctx, "code reconnect owner authorization rejected", attr.SlogError(err))
		if challengeState.CodeReconnect.expired(time.Now()) {
			t.Refuse(ctx, mcpconnectionattempts.CodeExpired)
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeSessionChanged, mcpconnectionattempts.Detail("reconnect_owner"))
		}
		return err
	}
	if challengeState.CodeReconnect != nil {
		bound := challengeState
		subject := urn.NewUserSubject(gramUserID)
		bound.Subject = &subject
		if _, err := s.consentSubjectMembers(ctx, endpoint, bound); err != nil {
			t.Refuse(ctx, accessHappened(err))
			return accessRefusal(err, err)
		}
	}
	if err := challengeState.WorkloadReconnect.authorize(gramUserID, impersonated, time.Now()); err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		logger.WarnContext(ctx, "workload reconnect owner authorization rejected", attr.SlogError(err))
		if challengeState.WorkloadReconnect.expired(time.Now()) {
			t.Refuse(ctx, mcpconnectionattempts.CodeExpired)
		} else {
			t.Refuse(ctx, mcpconnectionattempts.CodeSessionChanged, mcpconnectionattempts.Detail("reconnect_owner"))
		}
		return err
	}

	// Validate the user belongs to the endpoint's organization before
	// issuing a token. The mcp:connect RBAC policy operates at org level;
	// this is the first gate. Read from the database, not the user-info
	// cache, so the rows the bootstrap just reconciled are what gets judged.
	// The user wanted in but policy refused — a config-relevant failure
	// (e.g. the toolset is exposed to the wrong audience), not a user decline.
	member, err := s.identityResolver.IsOrganizationMember(ctx, endpoint.OrganizationID, gramUserID)
	if err != nil {
		if challengeState.Federation != nil {
			return failFederationDependency(err, "Organization membership verification is temporarily unavailable. Restart login")
		}
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "failed to check organization membership").LogError(ctx, logger)
	}
	if !member {
		return finishFederation(mcpconnectionattempts.CodeNotOrgMember, oops.CodeForbidden, errors.New("organization membership denied"), "Your account is not provisioned for this organization. Contact your administrator", false)
	}
	// Recorded only for members, and only in the endpoint's organization.
	signInID := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	enforced := signins.Enforced(ctx, s.features, endpoint.OrganizationID)
	if exchange != nil {
		recorded := signins.RecordExchange(ctx, logger, s.db, *exchange)
		signInID = recorded.ID
		if recorded.Failed && enforced {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
			t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
			return oops.E(oops.CodeUnavailable, nil, "sign-in could not be recorded; try again").LogError(ctx, logger)
		}
		if recorded.Revoked && enforced {
			if challengeState.FreshLoginForced {
				t.Refuse(ctx, mcpconnectionattempts.CodeSignInRevoked)
				s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
				return oops.E(oops.CodeBadRequest, nil, "this sign-in was revoked; sign in again from the start").LogWarn(ctx, logger)
			}
			challengeState.FreshLoginForced = true
			restartErr := s.restartSignIn(w, r, logger, endpoint, challengeState, signInRestart{
				WorkOSSessionID: exchange.WorkOSSessionID, Stage: mcpmetrics.OAuthFlowStageIDPCallback, MustEnd: false, LoginHint: "", WorkOSOrganizationID: "",
			})
			return onward(restartErr)
		}
	}

	if federation := challengeState.Federation; federation != nil {
		// A provider call may outlive a rotation or administrative unlink. Check
		// again before any credential handoff or consent state is produced.
		current, issuerID, clientID, version, err := s.federatedProvider(ctx, endpoint)
		if err != nil {
			return failFederationDependency(err, "Login configuration is unavailable. Restart login")
		}
		if current == nil || issuerID != federation.IssuerID || clientID != federation.ClientID || version != federation.Configuration {
			return finishFederation(mcpconnectionattempts.CodeConnectionChanged, oops.CodeFailedPrecondition, remotesessions.ErrFederatedConfiguration, "Login configuration changed. Restart login", false)
		}
		if s.federatedLoginConsumer != nil {
			policy, err := current.OfflinePolicy()
			if err != nil {
				return failFederationDependency(err, "Login configuration is unavailable. Restart login")
			}
			if federation.OfflineRequested && federation.ConfigurationHash != policy.ConfigurationHash {
				return finishFederation(mcpconnectionattempts.CodeConnectionChanged, oops.CodeFailedPrecondition, remotesessions.ErrFederatedConfiguration, "Login configuration changed. Restart login", false)
			}

			handedIdentity := federatedIdentity
			if optionalRefused {
				handedIdentity = nil
			}
			err = s.federatedLoginConsumer.ConsumeFederatedLogin(ctx, AuthorizedFederatedLogin{
				OrganizationID: endpoint.OrganizationID, UserID: gramUserID, UserSessionIssuerID: challengeState.UserSessionIssuerID,
				TrustedIssuerID: federation.IssuerID, TrustedClientID: federation.ClientID, Identity: handedIdentity,
				Provider: current, ConfigurationHash: policy.ConfigurationHash, OfflineRequested: federation.OfflineRequested, OptionalRefused: optionalRefused,
			})
			if err != nil {
				return finishFederation(mcpconnectionattempts.CodeInternalError, oops.CodeUnavailable, errors.New("federated credential handoff failed"), "Login credential handoff failed. Restart login", false)
			}
			// Observe policy after retention: an unsolicited refresh credential from
			// minimal login can make the optional consent request unnecessary.
			requestOffline := false
			if lookup, ok := s.federatedLoginConsumer.(FederatedOfflinePolicy); ok && policy.Enabled && !federation.OfflineRequested {
				requestOffline, err = lookup.ShouldRequestFederatedOffline(ctx, FederatedOfflineRequest{
					Provider: current, OrganizationID: endpoint.OrganizationID, UserID: gramUserID,
					TrustedIssuerID: federation.IssuerID, TrustedClientID: federation.ClientID,
					ConfigurationHash: policy.ConfigurationHash, ExplicitRetry: federation.ExplicitRetry,
				})
				if err != nil {
					// Optional policy storage must not invalidate the retained base login.
					// An unknown policy never authorizes an additional consent prompt.
					requestOffline = false
				}
			}
			if requestOffline {
				// The first login is already retained. Cache identity only, never tokens,
				// and allow exactly one more authorization round trip for this challenge.
				federation.ValidatedUserID = gramUserID
				federation.ValidatedIdentity = &remotesessions.FederatedIdentity{ExpiresAt: time.Time{}, Nonce: "", Issuer: federatedIdentity.Issuer, Subject: federatedIdentity.Subject, Email: federatedIdentity.Email, EmailVerified: federatedIdentity.EmailVerified}
				federation.OfflineRequested = true
				federation.ConfigurationHash = policy.ConfigurationHash
				federation.Nonce, err = generateOpaqueToken()
				if err != nil {
					return failFederationDependency(err, "Login is unavailable. Restart login")
				}
				federation.Verifier, err = generateOpaqueToken()
				if err != nil {
					return failFederationDependency(err, "Login is unavailable. Restart login")
				}
				// Preserve this handoff's raw error response, unlike the initial login.
				return federatedOnward(ctx, t, s.startFederatedLogin(w, r, &challengeState, current))
			}
		}
	}

	// Mint a fresh state ID so the /connect URL we redirect to is NOT the
	// same value that just bounced through the IDP. The IDP-returned state
	// is consumed; the new ID is what /connect's GetAndDelete will burn.
	subject := urn.NewUserSubject(gramUserID)
	// Rotate only the cache-key ID (replay protection). challengeState.FlowID
	// is deliberately left untouched so the flow stays correlatable across the
	// rotation — do not regenerate it here.
	challengeState.ID = uuid.NewString()
	challengeState.Subject = &subject
	challengeState.AuthorizerUserID = gramUserID
	challengeState.SignInID = nil
	if signInID.Valid && enforced {
		challengeState.SignInID = &signInID.UUID
	}
	if federation := challengeState.Federation; federation != nil {
		challengeState.FederatedBinding = &FederatedConsentBinding{IssuerID: federation.IssuerID, ClientID: federation.ClientID, Issuer: federatedIdentity.Issuer, Subject: federatedIdentity.Subject}
	}
	challengeState.Federation = nil // Drop nonce and PKCE; Browser must survive consent and remote linking.
	challengeState.AuthorizerImpersonated = &impersonated
	if err := s.authnChallengeCache.Store(ctx, challengeState); err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "failed to update authn challenge state").LogError(ctx, logger)
	}

	// The mint-time origin puts the consent page back on the host the user
	// started on, without a fresh custom_domains lookup, or on the
	// authentication host when the endpoint's issuer lives there.
	consentURL, err := s.challengeConsentURL(endpoint, challengeState)
	if err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), mcpmetrics.OAuthFlowStageIDPCallback)
		t.Refuse(ctx, mcpconnectionattempts.CodeInternalError)
		return oops.E(oops.CodeUnexpected, err, "build consent URL").LogError(ctx, logger)
	}
	s.connections.Step(ctx, challengeState.connectionAttempt(s.aiCatalog.SnapshotFor(ctx), endpoint), mcpconnectionattempts.StepInboundSignIn, mcpconnectionattempts.ResultSignedIn, mcpconnectionattempts.FromRequest(r), mcpconnectionattempts.Subject(&subject))
	t.Continue()
	http.Redirect(w, r, consentURL, http.StatusFound)
	return nil
}

// signInRestart is the WorkOS session a restarted sign-in ends and how the
// new sign-in is steered.
type signInRestart struct {
	WorkOSSessionID string
	Stage           mcpmetrics.OAuthFlowStage
	// MustEnd stops before anything changes when the session can't be ended.
	MustEnd bool
	// LoginHint pre-fills the sign-in screen's email.
	LoginHint string
	// WorkOSOrganizationID is selected for the person on the sign-in screen.
	WorkOSOrganizationID string
}

// reason names why the sign-in restarts, for logs.
func (r signInRestart) reason() string {
	if r.MustEnd {
		return "account_switch"
	}
	return "sign_in_revoked"
}

// restartSignIn ends a WorkOS session, then sends the browser back to
// authenticate again with a fresh login (OIDC Core 1.0 section 3.1.2.1,
// prompt=login). A revoked sign-in restarts once (the caller sets
// FreshLoginForced), so the client is not left retrying a grant that can
// never be vouched for; a person switching accounts restarts from the
// consent page.
func (s *Service) restartSignIn(w http.ResponseWriter, r *http.Request, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, restart signInRestart) error {
	ctx := r.Context()
	mcpSlug, stage := endpoint.Slug, restart.Stage
	// Ended even when another organization uses it: AuthKit would otherwise
	// hand it back and the user could never get past this login.
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokedSignInRevokeTimeout)
	err := s.idpSessions.RevokeSession(revokeCtx, restart.WorkOSSessionID)
	cancel()
	if err != nil && !signins.WorkOSSessionGone(err) {
		if restart.MustEnd {
			return oops.E(oops.CodeUnavailable, err, switchAccountRetry).LogError(ctx, logger)
		}
		logger.WarnContext(ctx, "end workos session before fresh login", attr.SlogError(err))
	}
	// The session is gone now: finish even if the browser goes away.
	ctx = context.WithoutCancel(ctx)
	challengeState.ID = uuid.NewString()
	// The person's browser is here: its binding starts over, so the restart
	// does not inherit the time already spent.
	handoff := ""
	var renewedCookie *http.Cookie
	if !challengeState.FirstParty && challengeState.Federation == nil {
		renewedCookie, handoff, err = s.prepareManagedRestart(r, endpoint, &challengeState, restart, time.Now())
		if err != nil {
			return err
		}
	} else if challengeState.FirstParty && challengeState.Federation == nil && challengeState.Browser != nil {
		if handoff, err = s.rebindFirstPartyBrowser(w, endpoint, &challengeState, time.Now()); err != nil {
			s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), stage)
			return oops.E(oops.CodeUnexpected, err, "rebind sign-in browser").LogError(ctx, logger)
		}
	}
	if err = s.authnChallengeCache.Store(ctx, challengeState); err != nil {
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), stage)
		return oops.E(oops.CodeUnexpected, err, "failed to update authn challenge state").LogError(ctx, logger)
	}
	if handoff != "" {
		logger.InfoContext(ctx, "requiring a fresh login", attr.SlogReason(restart.reason()))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, handoff, http.StatusFound)
		return nil
	}
	return s.redirectRestartedSignIn(ctx, w, r, logger, endpoint, challengeState, restart, renewedCookie)
}

func (s *Service) redirectRestartedSignIn(ctx context.Context, w http.ResponseWriter, r *http.Request, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, challengeState AuthnChallengeState, restart signInRestart, cookie *http.Cookie) error {
	mcpSlug, stage := endpoint.Slug, restart.Stage
	callbackURL, err := endpoint.IDPCallbackURL(s.outboundOrigin().String())
	if err != nil {
		s.dropRestartedChallenge(ctx, logger, challengeState.ID)
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), stage)
		return oops.E(oops.CodeUnexpected, err, "build IDP callback URL").LogError(ctx, logger)
	}
	idpURL, err := s.identityResolver.BuildAuthorizationURL(ctx, identity.AuthorizationURLParams{
		CallbackURL:     callbackURL,
		Scope:           "",
		State:           challengeState.ID,
		ScopesSupported: nil,
		LoginHint:       restart.LoginHint,
		ScreenHint:      identity.ScreenHintSignIn,
		Prompt:          "login",
		OrganizationID:  restart.WorkOSOrganizationID,
	})
	if err != nil {
		s.dropRestartedChallenge(ctx, logger, challengeState.ID)
		s.metrics.RecordOAuthFlowFailed(ctx, challengeState.oauthFlow(mcpSlug), stage)
		return oops.E(oops.CodeUnexpected, err, "build IDP authorization URL").LogError(ctx, logger)
	}
	logger.InfoContext(ctx, "requiring a fresh login", attr.SlogReason(restart.reason()))
	// A form post continues with GET (RFC 9110 section 15.4.4).
	status := http.StatusFound
	if r.Method == http.MethodPost {
		status = http.StatusSeeOther
	}
	if cookie != nil {
		http.SetCookie(w, cookie)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, idpURL.String(), status)
	return nil
}

// dropRestartedChallenge removes a restart's stored challenge whose sign-in never started.
func (s *Service) dropRestartedChallenge(ctx context.Context, logger *slog.Logger, id string) {
	if err := s.authnChallengeCache.DeleteByKey(ctx, "authnChallenge:"+id); err != nil {
		logger.WarnContext(ctx, "remove unstarted sign-in challenge", attr.SlogError(err))
	}
}

// revokedSignInRevokeTimeout bounds ending a revoked WorkOS session inline.
const revokedSignInRevokeTimeout = 5 * time.Second

// federatedCallbackRejectReason names why a federated callback cannot complete, or "" when it can.
func (s *Service) federatedCallbackRejectReason(r *http.Request, state *AuthnChallengeState, routeClientID, organizationID string, trustedIssuerID, trustedClientID uuid.UUID, configuration string) string {
	federation := state.Federation
	if reason := federatedCallbackMisrouted(r, federation, routeClientID, requestorigin.BaseURL(r.Context(), s.serverURL.String())); reason != "" {
		return reason
	}
	switch {
	case federation.ClientID != trustedClientID:
		return "client_mismatch"
	case federation.OrganizationID != organizationID || federation.IssuerID != trustedIssuerID || federation.Configuration != configuration:
		return "config_drift"
	case state.CreatedAt.IsZero() || time.Since(state.CreatedAt) > state.TTL():
		return "expired"
	}
	return ""
}

// firstPartyIDPFailure is what a sign-in service's error means on a first-party
// sign-in: its row and its page, decided together.
type firstPartyIDPFailure struct {
	// what is the row's reason.
	what mcpconnectionattempts.Code

	// code sets the page's status.
	code oops.Code

	// page explains it.
	page oauthui.Reason
}

// firstPartyIDPFailureOf classifies a sign-in service's error code (RFC 6749 §4.1.2.1,
// OpenID Connect Core §3.1.2.6). Speakeasy sends the request, so a request the
// service calls malformed is ours to fix.
func firstPartyIDPFailureOf(label string) firstPartyIDPFailure {
	switch label {
	case oautherr.CodeTemporarilyUnavailable:
		return firstPartyIDPFailure{what: mcpconnectionattempts.CodeIDPTransientFailure, code: oops.CodeUnavailable, page: oauthui.ReasonSignInUnavailable}
	case oautherr.CodeServerError:
		// WorkOS sends this when "the SSO authentication failed for the user", an outage or a broken SSO setup:
		// https://workos.com/docs/reference/user-management/authentication/get-authorization-url
		return firstPartyIDPFailure{what: mcpconnectionattempts.CodeSignInProviderError, code: oops.CodeBadRequest, page: oauthui.ReasonSignInFailed}
	case oautherr.CodeInvalidRequest, oautherr.CodeUnauthorizedClient, oautherr.CodeUnsupportedResponseType, oautherr.CodeInvalidScope,
		oautherr.OIDCCodeRequestNotSupported, oautherr.OIDCCodeRequestURINotSupported, oautherr.OIDCCodeInvalidRequestURI,
		oautherr.OIDCCodeInvalidRequestObject, oautherr.OIDCCodeRegistrationNotSupported:
		return firstPartyIDPFailure{what: mcpconnectionattempts.CodeInternalError, code: oops.CodeUnexpected, page: oauthui.ReasonInternal}
	case oautherr.OIDCCodeLoginRequired, oautherr.OIDCCodeConsentRequired, oautherr.OIDCCodeInteractionRequired, oautherr.OIDCCodeAccountSelectionRequired:
		return firstPartyIDPFailure{what: mcpconnectionattempts.CodeReauthenticationRequired, code: oops.CodeBadRequest, page: oauthui.ReasonSignInRequired}
	default:
		return firstPartyIDPFailure{what: mcpconnectionattempts.CodeSignInProviderError, code: oops.CodeBadRequest, page: oauthui.ReasonDefault}
	}
}

func redirectHostCallbackError(ctx context.Context, logger *slog.Logger) error {
	return fmt.Errorf("validate sign-in callback: %w", oops.WithBrowserReason(oops.E(oops.CodeBadRequest, nil, oauthwire.RedirectHostDeniedDescription).LogWarn(ctx, logger), oauthui.ReasonInvalidClient))
}
