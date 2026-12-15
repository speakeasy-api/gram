package auth

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

// loginRateLimitedCSP allows only the inlined stylesheet and the brand fonts.
const loginRateLimitedCSP = "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'"

//go:embed login_rate_limited.html
var loginRateLimitedHTML string

var loginRateLimitedTemplate = template.Must(template.Must(template.New("login-rate-limited").Parse(loginRateLimitedHTML)).Parse(consentpage.LogoTemplate))

// SetLoginLimiter limits sign-in starts on /rpc/auth.login per caller address.
// It applies whether called before or after Attach. Unset or nil limits nothing.
func (s *Service) SetLoginLimiter(limiter *ratelimit.Limiter) {
	s.loginLimiter = limiter
}

// limitLogin reads the limiter per request, so SetLoginLimiter and Attach may
// run in either order.
func (s *Service) limitLogin(next http.Handler) http.Handler {
	respond := loginRateLimited(s.logger)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if crossSiteSubresource(r) {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "A sign-in can't start from another site's page content.", http.StatusForbidden)
			return
		}
		ratelimit.Middleware(s.loginLimiter, respond)(next).ServeHTTP(w, r)
	})
}

// crossSiteSubresource reports a request Fetch Metadata marks as another
// site's image, script or fetch, which can never start a sign-in and must not
// spend the caller's budget. Navigations and requests without Fetch Metadata
// are not matched.
func crossSiteSubresource(r *http.Request) bool {
	mode := r.Header.Get("Sec-Fetch-Mode")
	return strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") &&
		mode != "" && !strings.EqualFold(mode, "navigate") && !strings.EqualFold(mode, "nested-navigate")
}

// loginRateLimited answers a refused sign-in start with a page rather than a
// redirect: a redirect cannot carry the 429, and the sign-in page would send
// the browser straight back.
func loginRateLimited(logger *slog.Logger) ratelimit.LimitedResponder {
	return func(w http.ResponseWriter, r *http.Request, _ *ratelimit.LimitedError) {
		if err := writeLoginRateLimitedPage(w); err != nil {
			logger.ErrorContext(r.Context(), "write login rate limited page", attr.SlogError(err))
		}
	}
}

func writeLoginRateLimitedPage(w http.ResponseWriter) error {
	var body bytes.Buffer
	renderErr := loginRateLimitedTemplate.Execute(&body, struct{ Styles template.CSS }{Styles: consentpage.Styles})

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if renderErr != nil {
		http.Error(w, "Too many sign-in attempts. Wait a few seconds, then try again.", http.StatusTooManyRequests)
		return fmt.Errorf("render login rate limited page: %w", renderErr)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The login URL can carry an email address or a support handoff token.
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", loginRateLimitedCSP)
	w.WriteHeader(http.StatusTooManyRequests)
	if _, err := w.Write(body.Bytes()); err != nil {
		return fmt.Errorf("write login rate limited page: %w", err)
	}
	return nil
}
