package organizations

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	redisCache "github.com/go-redis/cache/v9"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	userrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// InviteConfirmationCookiePrefix starts the name of the cookie that binds an
// invite confirmation nonce to the browser that loaded its confirmation page.
// Only that browser can submit the acceptance form, so a link opened in one
// browser cannot be accepted from another, and an acceptance form cannot be
// forged from another site. Each confirmation page gets its own cookie, named
// from its nonce, so pages open in other tabs never replace it. The __Host-
// prefix makes browsers refuse a cookie of that name set by any other host.
const InviteConfirmationCookiePrefix = "__Host-gram_invite_"

// inviteConfirmationCookieNameBytes is how much of the nonce's SHA-256 names
// its cookie: enough to keep a browser's open confirmations apart.
const inviteConfirmationCookieNameBytes = 8

// errInviteConfirmationRefused reports a confirmation that is missing,
// expired, already used, or not bound to this browser.
var errInviteConfirmationRefused = errors.New("invite confirmation refused")

// errInviteConfirmationUnavailable reports that the confirmation store could
// not be read. It carries no detail, because the store's errors name the
// nonce-bearing key.
var errInviteConfirmationUnavailable = errors.New("invite confirmation store unavailable")

// inviteConfirmationTTL bounds how long a confirmation page can be submitted.
// It matches the login nonce lifetime: long enough to read the page, short
// enough that an abandoned page expires.
const inviteConfirmationTTL = 10 * time.Minute

// maxInviteConfirmationFormBytes bounds the acceptance form body. The form
// holds two short tokens.
const maxInviteConfirmationFormBytes = 16 << 10 // 16 KiB

// inviteConfirmationSecretBytes is the entropy of each confirmation nonce and
// browser binding.
const inviteConfirmationSecretBytes = 32

// inviteConfirmationReferrerPolicy sends only this server's origin as a
// referrer, never the page URL with its invite token. It is not no-referrer
// because, under no-referrer, browsers without Fetch Metadata send
// "Origin: null" on the form post, which the acceptance origin check refuses.
const inviteConfirmationReferrerPolicy = "strict-origin"

// inviteConfirmationCSP permits the inlined stylesheet and the same-origin
// brand fonts, and nothing else. It omits form-action on purpose: Chrome
// checks form-action on every hop of the redirect chain after a form
// submission, and an accepted invitation redirects to the dashboard or, for
// an organization that requires SSO, through the identity provider. Blocking
// that hop would strand the browser after the invitation is spent. The form's
// target is fixed to this server, and the acceptance handler checks the
// request origin, the nonce and its binding.
const inviteConfirmationCSP = "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'"

//go:embed invite_confirmation.html
var inviteConfirmationHTML string

var inviteConfirmationTemplate = template.Must(template.Must(template.New("invite-confirmation").Parse(inviteConfirmationHTML)).Parse(consentpage.LogoTemplate))

// inviteConfirmation is the server-side half of a confirmation page: the
// browser binding its cookie must match and the invitation its form accepts.
type inviteConfirmation struct {
	// Binding is the value of the browser's InviteConfirmationCookie.
	Binding string

	// InviteID is the invitation the confirmation page showed.
	InviteID string
}

// inviteConfirmationPage is the data the confirmation page renders. Every
// value is derived on the server from the invitation and the session.
type inviteConfirmationPage struct {
	// Styles is the shared consent page stylesheet.
	Styles template.CSS

	// OrganizationName is the inviting organization's display name.
	OrganizationName string

	// InviteeEmail is the address the invitation was sent to.
	InviteeEmail string

	// SignedInEmail is set when this browser is signed in as a different
	// user. The page then offers no acceptance form.
	SignedInEmail string

	// Problem is set when the page reports a refused acceptance instead of
	// showing an invitation. The page then offers no acceptance form.
	Problem string

	// InviteToken is the invite link's token, carried into the form.
	InviteToken string

	// Nonce is the single-use confirmation nonce carried into the form.
	Nonce string

	// ActionPath is where the form posts.
	ActionPath string

	// SiteURL is the dashboard served on the host this request arrived on,
	// where this browser's session cookie lives.
	SiteURL string
}

func inviteConfirmationKey(nonce string) string {
	return "organizations:invite_confirmation:" + nonce
}

func newInviteConfirmationSecret() (string, error) {
	b := make([]byte, inviteConfirmationSecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate invite confirmation secret: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// inviteConfirmationCookieName names the binding cookie of the confirmation
// that issued nonce.
func inviteConfirmationCookieName(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return InviteConfirmationCookiePrefix + hex.EncodeToString(sum[:inviteConfirmationCookieNameBytes])
}

// validInviteConfirmationSecret reports whether value has the shape
// newInviteConfirmationSecret produces.
func validInviteConfirmationSecret(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == inviteConfirmationSecretBytes
}

// beginInviteConfirmation stores a single-use nonce for inviteID, bound to a
// new browser binding, and sets that binding in the nonce's own cookie. It
// returns the nonce for the confirmation form.
func (s *Service) beginInviteConfirmation(ctx context.Context, w http.ResponseWriter, inviteID string) (string, error) {
	nonce, err := newInviteConfirmationSecret()
	if err != nil {
		return "", err
	}
	binding, err := newInviteConfirmationSecret()
	if err != nil {
		return "", err
	}
	if err := s.cache.Set(ctx, inviteConfirmationKey(nonce), inviteConfirmation{Binding: binding, InviteID: inviteID}, inviteConfirmationTTL); err != nil {
		return "", fmt.Errorf("store invite confirmation: %w", err)
	}

	//nolint:exhaustruct_v5 // only desired fields — avoid unexpected zero-value behavior
	http.SetCookie(w, &http.Cookie{
		Name:     inviteConfirmationCookieName(nonce),
		Value:    binding,
		MaxAge:   int(inviteConfirmationTTL.Seconds()),
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	return nonce, nil
}

// consumeInviteConfirmation redeems nonce and reports the invitation it was
// issued for. The nonce is deleted whatever the outcome, so it is single-use,
// and its cookie is cleared. It returns errInviteConfirmationRefused unless
// the request carries the binding cookie the nonce was issued with, and
// errInviteConfirmationUnavailable when the store cannot be read.
func (s *Service) consumeInviteConfirmation(ctx context.Context, w http.ResponseWriter, r *http.Request, nonce string) (string, error) {
	if !validInviteConfirmationSecret(nonce) {
		return "", errInviteConfirmationRefused
	}

	cookieName := inviteConfirmationCookieName(nonce)
	var binding string
	if c, err := r.Cookie(cookieName); err == nil {
		binding = c.Value
	}
	//nolint:exhaustruct_v5 // only desired fields — avoid unexpected zero-value behavior
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    "",
		MaxAge:   -1,
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})

	var stored inviteConfirmation
	err := s.cache.GetAndDelete(ctx, inviteConfirmationKey(nonce), &stored)
	if errors.Is(err, redisCache.ErrCacheMiss) {
		return "", errInviteConfirmationRefused
	}
	if err != nil {
		return "", errInviteConfirmationUnavailable
	}
	if binding == "" || stored.Binding == "" || subtle.ConstantTimeCompare([]byte(stored.Binding), []byte(binding)) != 1 {
		return "", errInviteConfirmationRefused
	}
	return stored.InviteID, nil
}

// signedInEmail returns the normalized email of the user this browser holds a
// live Speakeasy session for, or "" when it holds none. A session its user
// ended by signing out everywhere is not live. It reads the session without
// refreshing or changing it.
func (s *Service) signedInEmail(ctx context.Context, r *http.Request) (string, error) {
	c, err := r.Cookie(constants.SessionCookie)
	if err != nil || c.Value == "" {
		return "", nil
	}

	session, err := s.sessions.GetSession(ctx, c.Value)
	if errors.Is(err, redisCache.ErrCacheMiss) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read browser session: %w", err)
	}
	if session.UserID == "" {
		return "", nil
	}

	revoked, err := s.sessions.SessionPredatesEpoch(ctx, session.UserID, session.SessionID)
	if err != nil {
		return "", fmt.Errorf("check browser session epoch: %w", err)
	}
	if revoked {
		return "", nil
	}

	user, err := userrepo.New(s.db).GetUser(ctx, session.UserID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read signed-in user: %w", err)
	}
	return conv.NormalizeEmail(user.Email), nil
}

// dashboardURL returns the dashboard served on the host r arrived on, where
// this browser's session cookie lives, or the configured dashboard URL when
// r arrived on no known platform host.
func (s *Service) dashboardURL(r *http.Request) string {
	if s.orgHosts != nil {
		if siteURL, ok := s.orgHosts.SiteURLForHost(r.Host); ok {
			return strings.TrimRight(siteURL.String(), "/")
		}
	}
	return s.siteURL
}

// writeInviteConfirmationPage renders the confirmation page. The page URL
// carries the invite token, so it is never cached and never sent as a
// referrer.
func writeInviteConfirmationPage(w http.ResponseWriter, status int, page inviteConfirmationPage) error {
	page.Styles = consentpage.Styles
	page.ActionPath = inviteCallbackPath

	var body bytes.Buffer
	if err := inviteConfirmationTemplate.Execute(&body, page); err != nil {
		return fmt.Errorf("render invite confirmation page: %w", err)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", inviteConfirmationReferrerPolicy)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", inviteConfirmationCSP)
	w.WriteHeader(status)
	if _, err := w.Write(body.Bytes()); err != nil {
		return fmt.Errorf("write invite confirmation page: %w", err)
	}
	return nil
}
