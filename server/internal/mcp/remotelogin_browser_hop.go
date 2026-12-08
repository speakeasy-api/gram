package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

const (
	// The callback-host route serves bind and any confirm on an IdP callback host.
	remoteLoginBindPath = "/mcp/remote_login_bind"
	// Consent routes already carry the parent state in the state parameter.
	remoteLoginConfirmParam = "remote_login_confirm"
)

// remoteLoginHop carries a bound browser from the host holding the parent
// proof to a remote client's callback host and back. The bind stop sets a
// host-only cookie on the callback host; the confirm stop checks the parent
// proof. Only then is the
// upstream authorization URL revealed, and the callback accepts the
// callback-host cookie only once a confirmed marker exists for it. Every stop
// is single-use.
type remoteLoginHop struct {
	ID                string `json:"id"`
	Phase             string `json:"phase"`
	ParentChallengeID string `json:"parent_challenge_id"`
	CookieID          string `json:"cookie_id"`
	Browser           string `json:"browser,omitempty"`
	ConfirmURL        string `json:"confirm_url"`
	AuthorizationURL  string `json:"authorization_url"`
	// ConnectionRecovery marks a connection link's login, whose confirm stop
	// checks its person's Speakeasy session instead of a parent challenge's
	// callback cookie.
	ConnectionRecovery bool      `json:"connection_recovery,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
}

var _ cache.CacheableObject[remoteLoginHop] = (*remoteLoginHop)(nil)

func (h remoteLoginHop) CacheKey() string   { return "remoteLoginHop:" + h.ID }
func (h remoteLoginHop) TTL() time.Duration { return 10 * time.Minute }

const (
	remoteLoginHopBind      = "bind"
	remoteLoginHopConfirm   = "confirm"
	remoteLoginHopConfirmed = "confirmed"
)

// remoteLoginHopConfirmedID keys the marker a successful confirm stop leaves
// for the callback. It is never a valid one-time stop id.
func remoteLoginHopConfirmedID(cookieID string) string { return "confirmed-" + cookieID }

// startRemoteLogin mints the outbound login for parent. A browser-bound challenge
// whose remote callback lands on a host other than its proof cookie host
// first binds the browser on that host; hop reports when the returned URL is
// that bind stop rather than the upstream authorization URL.
func (s *Service) startRemoteLogin(ctx context.Context, challengeState AuthnChallengeState, callbackOrigin *url.URL, confirmConsentURL string, parent remotesessions.ParentChallenge, mint func(remotesessions.ParentChallenge) (string, error)) (target string, hop bool, err error) {
	if challengeState.Browser == nil || callbackOrigin == nil {
		target, err = mint(parent)
		return target, false, err
	}
	cookieOrigin := s.callbackCookieOrigin(challengeState.Browser)
	if sameOrigin(callbackOrigin, cookieOrigin) {
		target, err = mint(parent)
		return target, false, err
	}
	// A callback on the consent page's host checks the consent cookie itself.
	if consent, err := url.Parse(challengeState.Browser.ConsentOrigin); err == nil && consent.Host != "" && sameOrigin(callbackOrigin, consent) {
		parent.BrowserCookieID = challengeState.Browser.CookieID
		parent.BrowserHash = challengeState.Browser.OriginHash
		target, err = mint(parent)
		return target, false, err
	}
	browser, err := generateOpaqueToken()
	if err != nil {
		return "", false, err
	}
	parent.BrowserCookieID = uuid.NewString()
	parent.BrowserHash = sha256Hex(browser)
	authorizationURL, err := mint(parent)
	if err != nil {
		return "", false, err
	}
	bindURL, err := url.JoinPath(strings.TrimRight(callbackOrigin.String(), "/"), remoteLoginBindPath)
	if err != nil {
		return "", false, fmt.Errorf("build remote login bind URL: %w", err)
	}
	confirmURL := confirmConsentURL
	if challengeState.remoteLoginConfirmOnConsent() {
		if confirmURL == "" {
			return "", false, errors.New("missing remote login consent URL")
		}
	} else {
		confirmURL, err = url.JoinPath(strings.TrimRight(cookieOrigin.String(), "/"), remoteLoginBindPath)
		if err != nil {
			return "", false, fmt.Errorf("build remote login confirm URL: %w", err)
		}
	}
	state := remoteLoginHop{
		ConnectionRecovery: false,
		ID:                 uuid.NewString(),
		Phase:              remoteLoginHopBind,
		ParentChallengeID:  challengeState.ID,
		CookieID:           parent.BrowserCookieID,
		Browser:            browser,
		ConfirmURL:         confirmURL,
		AuthorizationURL:   authorizationURL,
		CreatedAt:          time.Now(),
	}
	if err := s.remoteLoginHopCache.Store(ctx, state); err != nil {
		return "", false, fmt.Errorf("store remote login browser hop: %w", err)
	}
	return bindURL + "?" + url.Values{"state": {state.ID}}.Encode(), true, nil
}

// HandleRemoteLoginBind serves GET /mcp/remote_login_bind. The bind stop runs
// on the remote client's callback host and the confirm stop on the host
// that holds the parent challenge's proof cookie.
func (s *Service) HandleRemoteLoginBind(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if origin, ok := requestorigin.FromContext(ctx); ok && origin.Surface != requestorigin.SurfacePlatform {
		return oops.E(oops.CodeNotFound, nil, "not found")
	}
	return s.continueRemoteLoginHop(w, r, r.URL.Query().Get("state"), nil)
}

// continueRemoteLoginHop advances the global bind/confirm route or confirms
// a consent-host hop after the validated parent is loaded on its own route.
func (s *Service) continueRemoteLoginHop(w http.ResponseWriter, r *http.Request, stateID string, parent *AuthnChallengeState) error {
	ctx := r.Context()
	if _, err := uuid.Parse(stateID); err != nil {
		return fmt.Errorf("validate login handoff: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "remote login handoff expired"), oauthui.ReasonExpired))
	}
	key := "remoteLoginHop:" + stateID
	state, err := s.remoteLoginHopCache.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("validate login handoff: %w", s.remoteLoginStateError(ctx, err))
	}
	remaining := time.Until(state.CreatedAt.Add(state.TTL()))
	if state.CreatedAt.IsZero() || remaining <= 0 || state.CreatedAt.After(time.Now().Add(time.Minute)) {
		return fmt.Errorf("validate login handoff: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login handoff expired"), oauthui.ReasonExpired))
	}
	if parent != nil && (state.Phase != remoteLoginHopConfirm || state.ConnectionRecovery || state.ParentChallengeID != parent.ID) {
		return fmt.Errorf("validate login handoff: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "invalid remote login handoff"), oauthui.ReasonSessionChanged))
	}
	confirm, err := url.Parse(state.ConfirmURL)
	if err != nil {
		return fmt.Errorf("parse remote login confirm URL: %w", err)
	}
	query := confirm.Query()
	consentRoute := query.Has("state")
	switch state.Phase {
	case remoteLoginHopBind:
		if state.Browser == "" || state.CookieID == "" {
			return fmt.Errorf("validate login handoff: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "invalid remote login handoff"), oauthui.ReasonSessionChanged))
		}
	case remoteLoginHopConfirm:
		if (parent != nil) != consentRoute || (parent != nil && query.Get("state") != parent.ID) ||
			r.URL.Path != confirm.Path || !sameOrigin(&url.URL{Scheme: confirm.Scheme, Host: r.Host}, confirm) {
			return fmt.Errorf("validate login handoff: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "invalid remote login handoff"), oauthui.ReasonSessionChanged))
		}
		validateOwner := s.validateRemoteLoginHopOwner
		if state.ConnectionRecovery {
			validateOwner = s.validateConnectionRecoveryHopOwner
		}
		if err := validateOwner(r, state); err != nil {
			return fmt.Errorf("validate login handoff: %w", err)
		}
	default:
		return fmt.Errorf("validate login handoff: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "invalid remote login handoff"), oauthui.ReasonSessionChanged))
	}

	// Each stop is immutable and gets a fresh ID. Only the request that
	// atomically removes the validated stop may advance the handoff.
	if _, err := s.remoteLoginHopCache.GetAndDelete(ctx, key); err != nil {
		return fmt.Errorf("validate login handoff: %w", s.remoteLoginStateError(ctx, err))
	}

	var target string
	if state.Phase == remoteLoginHopBind {
		http.SetCookie(w, federatedBrowserCookie(state.CookieID, state.Browser, int(remaining.Seconds())))
		state.ID = uuid.NewString()
		state.Phase = remoteLoginHopConfirm
		state.Browser = ""
		if err := s.remoteLoginHopCache.Store(ctx, state); err != nil {
			return fmt.Errorf("store remote login browser confirm: %w", err)
		}
		param := "state"
		if consentRoute {
			param = remoteLoginConfirmParam
		}
		query.Set(param, state.ID)
		confirm.RawQuery = query.Encode()
		target = confirm.String()
	} else {
		target = state.AuthorizationURL
		confirmed := state
		confirmed.ID = remoteLoginHopConfirmedID(state.CookieID)
		confirmed.Phase = remoteLoginHopConfirmed
		confirmed.AuthorizationURL = ""
		if err := s.remoteLoginHopCache.Store(ctx, confirmed); err != nil {
			return fmt.Errorf("store remote login browser confirmation: %w", err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target, http.StatusFound)
	return nil
}

// validateRemoteLoginHopOwner proves the confirming browser holds the parent
// challenge's callback cookie, so a copied bind link never reaches upstream.
func (s *Service) validateRemoteLoginHopOwner(r *http.Request, state remoteLoginHop) error {
	parent, err := s.authnChallengeCache.Get(r.Context(), "authnChallenge:"+state.ParentChallengeID)
	if err != nil {
		return fmt.Errorf("load parent browser state: %w", s.remoteLoginStateError(r.Context(), err))
	}
	if parent.Browser == nil {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "missing parent browser binding"), oauthui.ReasonSessionChanged))
	}
	if browserBindingRemaining(parent, time.Now()) <= 0 {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login link expired"), oauthui.ReasonExpired))
	}
	if err := validateChallengeBrowser(r, parent, true); err != nil {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "invalid remote login browser"), oauthui.ReasonSessionChanged))
	}
	return nil
}

// validateRemoteLoginHopBrowser checks the callback-host cookie a bind stop set,
// and that the same browser then passed the confirm stop. A browser that
// followed a copied bind link holds the cookie but was never confirmed.
func (s *Service) validateRemoteLoginHopBrowser(r *http.Request, parent AuthnChallengeState, remote remotesessions.RemoteLoginState) error {
	if browserBindingRemaining(parent, time.Now()) <= 0 {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login link expired"), oauthui.ReasonExpired))
	}
	if parent.Browser == nil || remote.BrowserCookieID == "" {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "invalid remote login browser binding"), oauthui.ReasonSessionChanged))
	}
	cookie, err := r.Cookie(federationCookieName(remote.BrowserCookieID))
	if err != nil || subtle.ConstantTimeCompare([]byte(sha256Hex(cookieValue(cookie))), []byte(remote.BrowserHash)) != 1 {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, err, "invalid remote login browser binding"), oauthui.ReasonSessionChanged))
	}
	// The consent page's own cookie needs no hop: the consent request that
	// started this login already proved it.
	if remote.BrowserCookieID == parent.Browser.CookieID && remote.BrowserHash == parent.Browser.OriginHash {
		return nil
	}
	confirmed, err := s.remoteLoginHopCache.Get(r.Context(), "remoteLoginHop:"+remoteLoginHopConfirmedID(remote.BrowserCookieID))
	if err != nil {
		return fmt.Errorf("load remote login confirmation: %w", s.remoteLoginStateError(r.Context(), err))
	}
	if confirmed.Phase != remoteLoginHopConfirmed || confirmed.CookieID != remote.BrowserCookieID || confirmed.ParentChallengeID != remote.ParentChallengeID {
		return fmt.Errorf("validate remote login browser: %w", oops.WithBrowserReason(oops.E(oops.CodeUnauthorized, nil, "remote login browser was not confirmed"), oauthui.ReasonSessionChanged))
	}
	return nil
}

// callbackCookieOrigin is the host holding the proof for remote login.
// Challenges minted before this was recorded used the outbound origin.
func (s *Service) callbackCookieOrigin(browser *ChallengeBrowserBinding) *url.URL {
	if browser.CallbackOrigin != "" {
		if origin, err := url.Parse(browser.CallbackOrigin); err == nil && origin.Scheme != "" && origin.Host != "" {
			return origin
		}
	}
	return s.outboundOrigin()
}

func sameOrigin(a, b *url.URL) bool {
	if a.User != nil || b.User != nil || !strings.EqualFold(a.Scheme, b.Scheme) {
		return false
	}
	ah, err := requestorigin.CanonicalHost(a.Host)
	if err != nil {
		return false
	}
	bh, err := requestorigin.CanonicalHost(b.Host)
	if err != nil || ah != bh {
		return false
	}
	return browserOriginPort(a) == browserOriginPort(b) && (strings.EqualFold(a.Scheme, "http") || strings.EqualFold(a.Scheme, "https"))
}

// CanonicalHost has already validated each explicit port as a decimal uint16.
func browserOriginPort(u *url.URL) uint64 {
	if port := u.Port(); port != "" {
		value, _ := strconv.ParseUint(port, 10, 16)
		return value
	}
	if strings.EqualFold(u.Scheme, "https") {
		return 443
	}
	return 80
}
