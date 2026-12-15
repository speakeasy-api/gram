// Package oauthui renders browser-facing OAuth responses shared by the
// Speakeasy authorization servers.
package oauthui

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
)

//go:embed authorization_error.html
var authorizationErrorHTML string

// Script is the authorization error page's only script, the technical details
// copy button. Tests allowlist this exact text to prove the page never
// navigates on its own.
//
//go:embed authorization_error_copy.js
var Script string

var authorizationErrorTemplate = template.Must(template.Must(template.New("authorization-error").Parse(authorizationErrorHTML)).Parse(consentpage.LogoTemplate))

//go:embed authorization_error_fallback.html
var authorizationErrorFallbackHTML string

// Pre-render the static shell so the fallback needs no template execution,
// script nonce, or request context when the normal renderer fails.
var authorizationErrorFallbackStart, authorizationErrorFallbackEnd = func() (string, string) {
	tmpl := template.Must(template.Must(template.New("authorization-error-fallback").Parse(authorizationErrorFallbackHTML)).Parse(consentpage.LogoTemplate))
	var start, end bytes.Buffer
	if err := tmpl.ExecuteTemplate(&start, "start", consentpage.Styles); err != nil {
		panic(fmt.Sprintf("render authorization error fallback start: %v", err))
	}
	if err := tmpl.ExecuteTemplate(&end, "end", nil); err != nil {
		panic(fmt.Sprintf("render authorization error fallback end: %v", err))
	}
	return start.String(), end.String()
}()

// RecoveryLink returns the browser to a trusted application page where the
// person can restart the flow. It never carries OAuth callback parameters.
type RecoveryLink struct {
	// URL is an absolute HTTP(S) URL built from server configuration and trusted
	// application state, never from request-controlled return URLs.
	URL string

	// Label names the action the destination supports.
	Label string

	// Fixes marks an action that resolves the problem, such as requesting
	// access. It sits with the advice; a link back to an application page sits
	// at the end of the page.
	Fixes bool
}

// AuthorizationError describes a refused browser authorization or approval
// request. Protocol values only appear under Technical details.
type AuthorizationError struct {
	// Recovery optionally links to a trusted application page.
	Recovery *RecoveryLink

	// Popup marks a page in a window the dashboard opened; the person closes it and tries again there.
	Popup bool

	// Setup selects organization setup recovery instructions.
	Setup bool

	// Status is the original HTTP failure status. Zero defaults to 400.
	Status int

	// Reason selects an explanation independently of the public error code.
	Reason Reason

	// ErrorID is the public service error identifier, when available.
	ErrorID string

	// CallbackURL is the client's registered redirect URI with the error
	// parameters already applied, the same URL an automatic redirect would use.
	// Empty when no validated callback is available.
	CallbackURL string

	// Code is the OAuth error code. It selects the page's explanation.
	Code string

	// Description is the OAuth error_description, written for developers.
	Description string

	// ClientName is the MCP client's display name, as on the consent page.
	// Empty when the client has none.
	ClientName string

	// ClientID is the OAuth client_id the request presented.
	ClientID string

	// ClientIDOrigin is the host a client metadata document was fetched from,
	// the one part of a CIMD client's identity it cannot choose. Empty for
	// other clients.
	ClientIDOrigin string

	// ServerName names the MCP server the client was connecting to, as on the
	// consent page. Empty when the request did not identify one.
	ServerName string

	// ProviderName names the sign-in provider on ReasonProviderUnavailable, when known.
	ProviderName string

	// AdminDetail says what is wrong for an administrator, shown only under Technical details and never sent to the client.
	AdminDetail string
}

// Reason describes what the person can do about a browser failure.
type Reason string

const (
	// ReasonDefault derives the explanation from the error code and status.
	ReasonDefault Reason = ""
	// ReasonCanceled identifies a sign-in the person declined.
	ReasonCanceled Reason = "canceled"
	// ReasonOrganizationBlocked identifies an explicit organization policy refusal.
	ReasonOrganizationBlocked Reason = "organization-blocked"
	// ReasonExpired identifies a link that expired or was already used.
	ReasonExpired Reason = "expired"
	// ReasonSessionChanged identifies an invalid browser or changed sign-in session.
	ReasonSessionChanged Reason = "session-changed"
	// ReasonInvalidClient identifies an unknown or invalid client registration.
	ReasonInvalidClient Reason = "invalid-client"
	// ReasonInvalidLink identifies invalid authorization parameters.
	ReasonInvalidLink Reason = "invalid-link"
	// ReasonUnavailable identifies a dependency failure independently of HTTP status.
	ReasonUnavailable Reason = "unavailable"
	// ReasonInternal identifies a Speakeasy-side fault independently of HTTP status.
	ReasonInternal Reason = "internal"
	// ReasonProviderUnavailable identifies a sign-in provider that is down or rate limiting.
	ReasonProviderUnavailable Reason = "provider-unavailable"
	// ReasonCheckFailed identifies a server connection check that failed on our side; retrying won't help.
	ReasonCheckFailed Reason = "check-failed"
	// ReasonCheckUnavailable identifies a server connection check stopped by a Speakeasy outage; retrying can help.
	ReasonCheckUnavailable Reason = "check-unavailable"
	// ReasonSignInRequired identifies a sign-in service that needs the person to sign in again.
	ReasonSignInRequired Reason = "sign-in-required"
	// ReasonCheckNotAllowed identifies a server connection check for a server the person has no access to.
	ReasonCheckNotAllowed Reason = "check-not-allowed"
	// ReasonSignInFailed identifies a sign-in service that could not sign the person in, for a reason it does not name.
	ReasonSignInFailed Reason = "sign-in-failed"
	// ReasonSignInUnavailable identifies a sign-in service that is down for now.
	ReasonSignInUnavailable Reason = "sign-in-unavailable"
	// ReasonCheckNeedsAdmin identifies a server connection check that an administrator's setup stopped.
	ReasonCheckNeedsAdmin Reason = "check-needs-admin"
	// ReasonSignInRestarted identifies a consent link the person left to sign in again.
	ReasonSignInRestarted Reason = "sign-in-restarted"
	// ReasonSignInNotStarted identifies a new sign-in that couldn't start; the
	// description is a fixed, user-safe sentence saying what to do.
	ReasonSignInNotStarted Reason = "sign-in-not-started"
	// ReasonSignInAddress identifies a sign-in address that is private or internal; an administrator fixes it.
	ReasonSignInAddress Reason = "sign-in-address"
	// ReasonSignInAddressMissing identifies a sign-in address that doesn't exist; an administrator fixes it.
	ReasonSignInAddressMissing Reason = "sign-in-address-missing"
	// ReasonNoServerAccess identifies a person who doesn't have access to the server; an administrator grants it.
	ReasonNoServerAccess Reason = "no-server-access"
	// ReasonSignInSetup identifies a server sign-in setup the provider refused; an administrator fixes it and signing in again won't help.
	ReasonSignInSetup Reason = "sign-in-setup"
	// ReasonConnectionNotAllowed identifies a policy refusal of this connection, not of the MCP client; an administrator decides.
	ReasonConnectionNotAllowed Reason = "connection-not-allowed"
	// ReasonWrongServer identifies a client using an address this server doesn't accept.
	ReasonWrongServer Reason = Reason(errorKindWrongServer)
	// ReasonTooManyAttempts identifies a sign-in refused by a per-address rate limit.
	ReasonTooManyAttempts Reason = "too-many-attempts"
)

// check reports a failed server connection check, rather than a failed connection.
func (r Reason) check() bool {
	switch r {
	case ReasonCheckFailed, ReasonCheckUnavailable, ReasonCheckNeedsAdmin, ReasonCheckNotAllowed:
		return true
	case ReasonDefault, ReasonCanceled, ReasonOrganizationBlocked, ReasonExpired, ReasonSessionChanged, ReasonInvalidClient, ReasonInvalidLink, ReasonUnavailable, ReasonInternal, ReasonProviderUnavailable, ReasonSignInRequired, ReasonSignInUnavailable, ReasonSignInFailed, ReasonSignInRestarted, ReasonSignInNotStarted, ReasonSignInAddress, ReasonSignInAddressMissing, ReasonNoServerAccess, ReasonSignInSetup, ReasonConnectionNotAllowed, ReasonWrongServer, ReasonTooManyAttempts:
		return false
	default:
		return false
	}
}

// errorKind groups OAuth error codes by who can act on them, which is what
// the person reading the page needs to know.
type errorKind string

const (
	// errorKindIncompatible: the MCP client sent a request this server does
	// not support. Its developer has to fix it.
	errorKindIncompatible errorKind = "incompatible"
	// errorKindWrongServer: the client asked for a different resource than
	// this server, usually a misconfigured server URL.
	errorKindWrongServer errorKind = "wrong-server"
	// errorKindNotAllowed: the client is refused by policy, which the
	// organization's administrators control.
	errorKindNotAllowed errorKind = "not-allowed"
	// errorKindUnavailable: a Speakeasy-side outage that retrying may clear.
	errorKindUnavailable errorKind = "unavailable"
	// errorKindInternal: a Speakeasy-side fault that retrying is not known to clear.
	errorKindInternal errorKind = errorKind(ReasonInternal)
	// errorKindOther: any code not classified above.
	errorKindOther errorKind = "other"
)

func classifyError(page AuthorizationError) errorKind {
	if page.Reason != ReasonDefault {
		return errorKind(page.Reason)
	}
	switch page.Status {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		// A dependency failed for now; retrying can clear it.
		return errorKindUnavailable
	}
	if page.Status >= http.StatusInternalServerError {
		return errorKindInternal
	}
	code := page.Code
	switch code {
	case oautherr.CodeInvalidRequest, oautherr.CodeUnsupportedResponseType, oautherr.CodeInvalidScope:
		return errorKindIncompatible
	case oautherr.CodeInvalidTarget:
		return errorKindWrongServer
	case oautherr.CodeAccessDenied, oautherr.CodeInvalidClient, oautherr.CodeUnauthorizedClient:
		return errorKindNotAllowed
	case oautherr.CodeServerError, oautherr.CodeTemporarilyUnavailable:
		return errorKindUnavailable
	default:
		return errorKindOther
	}
}

type authorizationErrorView struct {
	// Recovery is the validated application link, separate from OAuth callbacks.
	Recovery *RecoveryLink

	// Popup mirrors AuthorizationError.
	Popup bool

	// Setup selects organization setup copy.
	Setup bool

	// Check selects server connection check wording.
	Check bool

	// ErrorID preserves the public service error identifier.
	ErrorID string

	// Styles is the shared authorization page stylesheet.
	Styles template.CSS

	// Kind selects the explanation and next step.
	Kind errorKind

	// ClientName, ServerName, ClientID and ClientIDOrigin mirror
	// AuthorizationError.
	ClientName     string
	ServerName     string
	ClientID       string
	ClientIDOrigin string

	// ProviderName mirrors AuthorizationError.
	ProviderName string

	// AdminDetail mirrors AuthorizationError.
	AdminDetail string

	// Code and Description are the OAuth error, shown under Technical details.
	Code        string
	Description string

	// CallbackURL carries the same parameters as the server's error redirect.
	CallbackURL template.URL

	// Destination identifies the callback host or native application scheme.
	Destination string

	// ConnectionReference is the id of the stored connection row, which the person gives
	// their administrator. Empty when no row will be stored.
	ConnectionReference string

	// TraceID is the request's trace ID, which support can look up. Empty when the
	// request is not traced.
	TraceID string

	// Time is when the request was refused, in UTC.
	Time string

	// TechnicalDetails is the plain-text copy of the technical details, with
	// the client and server names the panel leaves to the page title, so it
	// reads on its own when pasted into a ticket.
	TechnicalDetails string

	// ScriptNonce allows the page's one inline script, the copy button.
	ScriptNonce string

	// Script is the copy button script, embedded from a reviewed file.
	Script template.JS
}

func technicalDetailsText(view authorizationErrorView) string {
	var text strings.Builder
	text.WriteString("Speakeasy authorization error")
	for _, field := range []struct{ label, value string }{
		{"Reference", view.ConnectionReference},
		{"Trace ID", view.TraceID},
		{"Error ID", view.ErrorID},
		{"Time", view.Time},
		{"Error", view.Code},
		{"Error description", view.Description},
		{"Problem", view.AdminDetail},
		{"MCP client", view.ClientName},
		{"MCP client ID", view.ClientID},
		{"Client verified from", view.ClientIDOrigin},
		{"MCP server", view.ServerName},
		{"Sign-in provider", view.ProviderName},
		{"Returns to", view.Destination},
	} {
		if field.value != "" {
			fmt.Fprintf(&text, "\n%s: %s", field.label, field.value)
		}
	}
	return text.String()
}

// WriteTooManyAttempts renders the page for an authorization request refused by
// a rate limit. It shows the refusal's public error ID, which the refusal log
// carries, and never links to the client's callback.
func WriteTooManyAttempts(ctx context.Context, w http.ResponseWriter, refusal error) error {
	errorID := ""
	var public interface {
		AsGoa(ctx context.Context) *goa.ServiceError
	}
	if errors.As(refusal, &public) {
		errorID = public.AsGoa(ctx).ID
	}
	return WriteAuthorizationError(ctx, w, AuthorizationError{
		Recovery:       nil,
		Popup:          false,
		Setup:          false,
		Status:         http.StatusTooManyRequests,
		Reason:         ReasonTooManyAttempts,
		ErrorID:        errorID,
		CallbackURL:    "",
		Code:           "rate_limit_exceeded",
		Description:    "Too many sign-in attempts.",
		ClientName:     "",
		ClientID:       "",
		ClientIDOrigin: "",
		ServerName:     "",
		ProviderName:   "",
		AdminDetail:    "",
	})
}

// WriteAuthorizationError renders a terminal error page with an optional callback
// or application recovery link. Rendering failures produce a static branded page
// before returning the error.
// Callers must build CallbackURL only after matching the client's registered
// redirect URI. Scheme validation here protects the HTML link even for stored
// registrations created before the current redirect validation rules.
func WriteAuthorizationError(ctx context.Context, w http.ResponseWriter, page AuthorizationError) (err error) {
	status := page.Status
	if status == 0 {
		status = http.StatusBadRequest
	}
	committed := false
	defer func() {
		if err != nil && !committed {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Pragma", "no-cache")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, "%s<p class=\"font-mono text-sm break-all\">%s</p><p class=\"text-sm text-muted-foreground break-words\">%s</p>%s", authorizationErrorFallbackStart, html.EscapeString(page.Code), html.EscapeString(page.Description), authorizationErrorFallbackEnd)
		}
	}()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("render authorization error: %w", err)
	}
	// A dashboard popup is closed, not navigated, so the dashboard can start a new attempt.
	if page.Popup {
		page.Recovery = nil
	}
	if page.Recovery != nil {
		target, err := url.Parse(page.Recovery.URL)
		if err != nil {
			return fmt.Errorf("parse authorization recovery link: %w", err)
		}
		if (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" || target.User != nil || strings.TrimSpace(page.Recovery.Label) == "" {
			return fmt.Errorf("validate authorization recovery link: absolute HTTP(S) URL and label required")
		}
	}

	destination := ""
	if page.CallbackURL != "" {
		if err := oauthwire.ValidateRedirectURI(page.CallbackURL); err != nil {
			return fmt.Errorf("validate authorization error callback: %w", err)
		}
		uri, err := url.Parse(page.CallbackURL)
		if err != nil {
			return fmt.Errorf("parse authorization error callback: %w", err)
		}
		destination = uri.Host
		if uri.Scheme != "http" && uri.Scheme != "https" {
			destination = uri.Scheme + ":"
			if uri.Host != "" {
				destination += "//" + uri.Host
			}
		}
	}
	traceIDText := ""
	if traceID := trace.SpanContextFromContext(ctx).TraceID(); traceID.IsValid() {
		traceIDText = traceID.String()
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("generate authorization error script nonce: %w", err)
	}
	view := authorizationErrorView{
		Recovery:       page.Recovery,
		Popup:          page.Popup,
		Styles:         consentpage.Styles,
		Setup:          page.Setup,
		Check:          page.Reason.check(),
		ErrorID:        page.ErrorID,
		Kind:           classifyError(page),
		ClientName:     page.ClientName,
		ServerName:     page.ServerName,
		ClientID:       page.ClientID,
		ClientIDOrigin: page.ClientIDOrigin,
		ProviderName:   page.ProviderName,
		AdminDetail:    page.AdminDetail,
		Code:           page.Code,
		Description:    page.Description,
		// Native application schemes require template.URL after scheme validation;
		// html/template still escapes the attribute's contents.
		CallbackURL:         template.URL(page.CallbackURL), //nolint:gosec // G203: registered callback validated above; native schemes must remain clickable.
		Destination:         destination,
		ConnectionReference: contextvalues.ConnectionReference(ctx),
		TraceID:             traceIDText,
		Time:                time.Now().UTC().Format("2006-01-02 15:04:05 UTC"),
		// Built from the other fields below.
		TechnicalDetails: "",
		ScriptNonce:      base64.RawURLEncoding.EncodeToString(nonce),
		Script:           template.JS(Script), //nolint:gosec // G203: embedded at build time from a reviewed file; no request data reaches it.
	}
	view.TechnicalDetails = technicalDetailsText(view)
	var body bytes.Buffer
	if err := authorizationErrorTemplate.Execute(&body, view); err != nil {
		return fmt.Errorf("render authorization error: %w", err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// The nonce admits only the copy button script; the page still never
	// navigates on its own.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; script-src 'nonce-"+view.ScriptNonce+"'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	committed = true
	w.WriteHeader(status)
	if _, err := w.Write(body.Bytes()); err != nil {
		return fmt.Errorf("write authorization error: %w", err)
	}
	return nil
}
