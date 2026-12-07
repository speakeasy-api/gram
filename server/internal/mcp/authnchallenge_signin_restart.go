package mcp

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpmetrics"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

const browserHandoffManagedRestart = "managed_restart"

func managedRestartAtConsent(state AuthnChallengeState) bool {
	return state.FreshLoginForced && !state.FirstParty && state.Federation == nil && state.Browser != nil && state.Browser.Handoff == browserHandoffManagedRestart
}

func (s *Service) onManagedRestartConsentOrigin(r *http.Request, state AuthnChallengeState) bool {
	base := requestorigin.BaseURL(r.Context(), s.serverURL.String())
	if authHost, ok := authenticationHostBaseURL(r.Context()); ok {
		base = authHost
	}
	origin, err := url.Parse(base)
	consent, consentErr := url.Parse(state.Browser.ConsentOrigin)
	return err == nil && consentErr == nil && consent.Host != "" && sameOrigin(origin, consent)
}

// A consent-host restart can renew the proof immediately. A WorkOS callback on
// another origin cannot read or set that cookie; redirect there without renewing
// the server-side deadline until the original proof is checked on its own host.
func (s *Service) prepareManagedRestart(r *http.Request, endpoint *ResolvedMcpEndpoint, state *AuthnChallengeState, restart signInRestart, now time.Time) (*http.Cookie, string, error) {
	if state.Browser == nil {
		return nil, "", invalidManagedRestartBrowser()
	}
	if browserBindingExpired(*state, now) {
		return nil, "", s.consentBrowserError(r, endpoint, *state, errChallengeBrowserExpired)
	}
	if s.onManagedRestartConsentOrigin(r, *state) {
		if err := validateChallengeBrowser(r, *state, false); err != nil {
			return nil, "", s.consentBrowserError(r, endpoint, *state, err)
		}
		cookie, err := bindConsentBrowser(state, state.Browser.ConsentOrigin, now)
		return cookie, "", err
	}
	if restart.MustEnd || !state.FreshLoginForced {
		return nil, "", invalidManagedRestartBrowser()
	}
	browser := *state.Browser
	browser.Handoff = browserHandoffManagedRestart
	state.Browser = &browser
	target, err := s.challengeConsentURL(endpoint, *state)
	return nil, target, err
}

func invalidManagedRestartBrowser() error {
	return fmt.Errorf("restart sign-in: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "sign-in browser binding is invalid"), oauthui.ReasonSessionChanged))
}

func (s *Service) completeManagedRestart(w http.ResponseWriter, r *http.Request, logger *slog.Logger, endpoint *ResolvedMcpEndpoint, state AuthnChallengeState) error {
	if !managedRestartAtConsent(state) || !s.onManagedRestartConsentOrigin(r, state) {
		return invalidManagedRestartBrowser()
	}
	if err := validateChallengeBrowser(r, state, false); err != nil {
		return s.consentBrowserError(r, endpoint, state, err)
	}
	ctx := r.Context()
	consumed, err := s.authnChallengeCache.GetAndDelete(ctx, "authnChallenge:"+state.ID)
	if err != nil {
		return consentChallengeCacheError(ctx, logger, err)
	}
	if !managedRestartAtConsent(consumed) || !s.onManagedRestartConsentOrigin(r, consumed) {
		return invalidManagedRestartBrowser()
	}
	if err := validateChallengeBrowser(r, consumed, false); err != nil {
		return s.consentBrowserError(r, endpoint, consumed, err)
	}
	consumed.ID = uuid.NewString()
	cookie, err := bindConsentBrowser(&consumed, consumed.Browser.ConsentOrigin, time.Now())
	if err != nil {
		return err
	}
	if err := s.authnChallengeCache.Store(ctx, consumed); err != nil {
		return fmt.Errorf("store renewed sign-in challenge: %w", err)
	}
	// This handoff is only for revoked sign-ins. The callback already tried
	// to end the provider session; just request the fresh login now.
	return s.redirectRestartedSignIn(ctx, w, r, logger, endpoint, consumed, signInRestart{
		WorkOSSessionID: "", Stage: mcpmetrics.OAuthFlowStageIDPCallback, MustEnd: false, LoginHint: "", WorkOSOrganizationID: "",
	}, cookie)
}
