package oops

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"

	goa "goa.design/goa/v3/pkg"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
)

// ErrHandle returns a middleware that wraps an http handler. It calls the
// underlying handler and captures any returned error. The error is
// appropriately serialized back to the client. It recognizes ShareableError and
// goa.ServiceError types. Any other error types are treated as internal server
// errors and a generic message is returned to the client. All errors are logged
// with the provided logger.
func ErrHandle(logger *slog.Logger, handler func(http.ResponseWriter, *http.Request) error) http.Handler {
	return errHandle(logger, handler, false, false)
}

// AuthErrHandle is ErrHandle for machine routes an MCP client signs in through,
// such as discovery, where a 500 restarts sign-in and an outage must say retry.
func AuthErrHandle(logger *slog.Logger, handler func(http.ResponseWriter, *http.Request) error) http.Handler {
	return errHandle(logger, handler, false, true)
}

// BrowserErrHandle opts a navigation route into HTML failures. Machine endpoints
// keep ErrHandle or OAuthErrHandle; request headers never choose the format.
func BrowserErrHandle(logger *slog.Logger, handler func(http.ResponseWriter, *http.Request) error) http.Handler {
	return errHandle(logger, handler, true, true)
}

func errHandle(logger *slog.Logger, handler func(http.ResponseWriter, *http.Request) error, browser, outages bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(contextvalues.WithConnectionReferenceSlot(r.Context()))
		recorded := &oauthResponseWriter{ResponseWriter: w, committed: false}
		writer := w
		if browser {
			writer = recorded
		}
		err := handler(writer, r)
		if err == nil {
			return
		}
		if outages {
			err = answerOutage(r.Context(), logger, w, err)
		}

		code := http.StatusInternalServerError
		payload := goa.NewServiceError(
			errors.New(CodeUnexpected.UserMessage()),
			string(CodeUnexpected),
			false,
			false,
			true,
		)

		var se *ShareableError
		switch {
		case errors.As(err, &se):
			code = se.HTTPStatus(r.Context())
			payload = se.AsGoa(r.Context())
		default:
			stack := string(debug.Stack())
			logger.ErrorContext(r.Context(), "unexpected error", attr.SlogErrorID(payload.ID), attr.SlogError(err), attr.SlogErrorStack(stack))
		}

		if recorded.committed {
			return
		}
		if browser {
			reason := oauthui.ReasonDefault
			clientName := ""
			providerName, adminDetail := "", ""
			popup := false
			var recovery *oauthui.RecoveryLink
			if presentation, ok := errors.AsType[*browserError](err); ok {
				reason = presentation.reason
				clientName = presentation.clientName
				providerName = presentation.providerName
				adminDetail = presentation.adminDetail
				recovery = presentation.recovery
				popup = presentation.popup
			}
			// A fault's message is written for developers; the error ID finds it.
			description := payload.Message
			if payload.Fault {
				description = CodeUnexpected.UserMessage()
				if reason == oauthui.ReasonDefault {
					reason = oauthui.ReasonInternal
				}
			}
			page := oauthui.AuthorizationError{
				Recovery:       recovery,
				Popup:          popup,
				Setup:          false,
				Status:         code,
				Reason:         reason,
				ErrorID:        payload.ID,
				Code:           payload.Name,
				Description:    description,
				CallbackURL:    "",
				ClientName:     clientName,
				ClientID:       "",
				ClientIDOrigin: "",
				ServerName:     "",
				ProviderName:   providerName,
				AdminDetail:    adminDetail,
			}
			if err := oauthui.WriteAuthorizationError(r.Context(), w, page); err != nil {
				logger.ErrorContext(r.Context(), "write browser error response", attr.SlogError(err))
			}
			return
		}
		payload.Message = contextvalues.AppendConnectionReference(r.Context(), payload.Message)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		err = json.NewEncoder(w).Encode(payload)
		if err != nil {
			logger.ErrorContext(r.Context(), "failed to encode response", attr.SlogError(err))
		}
	})
}

// browserError carries presentation metadata without changing the underlying
// error's public code, status, identifier, or machine serialization.
type browserError struct {
	// cause is the error whose transport semantics remain authoritative.
	cause error

	// reason selects actionable browser copy.
	reason oauthui.Reason

	// clientName is a display name from validated flow state.
	clientName string

	// recovery is a caller-controlled destination for restarting the flow.
	recovery *oauthui.RecoveryLink

	// providerName names the sign-in provider that is down, from validated flow state.
	providerName string

	// adminDetail says what is wrong for an administrator, on the page's Technical details only.
	adminDetail string

	// popup marks a page in a window the dashboard opened and watches.
	popup bool
}

func (e *browserError) Error() string { return e.cause.Error() }
func (e *browserError) Unwrap() error { return e.cause }

// WithBrowserReason annotates an error for browser routes. JSON wrappers still
// find the underlying ShareableError through errors.As.
func WithBrowserReason(err error, reason oauthui.Reason) error {
	if err == nil {
		return nil
	}
	presentation := browserPresentation(err)
	presentation.reason = reason
	return presentation
}

// WithBrowserClient identifies the client to restart from without adding a redirect.
// Callers must use a fixed label or a name from validated flow state.
func WithBrowserClient(err error, name string) error {
	if err == nil {
		return nil
	}
	presentation := browserPresentation(err)
	presentation.clientName = name
	return presentation
}

// WithBrowserProvider names the provider on an outage page, from validated flow state.
func WithBrowserProvider(err error, name string) error {
	if err == nil {
		return nil
	}
	presentation := browserPresentation(err)
	presentation.providerName = name
	return presentation
}

// WithBrowserAdminDetail adds what is wrong for an administrator to the page's Technical details; clients never receive it.
func WithBrowserAdminDetail(err error, detail string) error {
	if err == nil {
		return nil
	}
	presentation := browserPresentation(err)
	presentation.adminDetail = detail
	return presentation
}

// WithBrowserRecovery adds an explicit recovery action to browser failures.
// Callers must use a trusted destination, never a callback or request URL.
func WithBrowserRecovery(err error, recovery *oauthui.RecoveryLink) error {
	if err == nil {
		return nil
	}
	presentation := browserPresentation(err)
	presentation.recovery = recovery
	return presentation
}

// WithBrowserPopup marks a failure shown in a window the dashboard opened, which the person closes to try again.
func WithBrowserPopup(err error) error {
	if err == nil {
		return nil
	}
	presentation := browserPresentation(err)
	presentation.popup = true
	presentation.recovery = nil
	return presentation
}

func browserPresentation(err error) *browserError {
	presentation := &browserError{cause: err, reason: oauthui.ReasonDefault, clientName: "", recovery: nil, providerName: "", adminDetail: "", popup: false}
	if existing, ok := errors.AsType[*browserError](err); ok {
		*presentation = *existing
		presentation.cause = err
	}
	return presentation
}
