package oauthui_test

import (
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/net/html"

	"github.com/speakeasy-api/gram/server/internal/consentpage"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/oauthui"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestAuthorizationErrorPagePreservesCallbackAndEscapesText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ uri, destination string }{
		{"https://client.example:8443/cb", "client.example:8443"},
		{"com.example.app://callback", "com.example.app://callback"},
		{"com.example.app:callback", "com.example.app:"},
	} {
		t.Run(tc.uri, func(t *testing.T) {
			t.Parallel()
			description := `unsupported method "<script>alert(1)</script>"`
			callback := tc.uri + "?" + url.Values{
				oauthwire.ParamError:            {oautherr.CodeInvalidRequest},
				oauthwire.ParamErrorDescription: {description},
				oauthwire.ParamState:            {`state&"<payload>`},
				"iss":                           {"https://issuer.example/mcp/server"},
			}.Encode()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{CallbackURL: callback, Code: oautherr.CodeInvalidRequest, Description: description, ClientName: `<b>client</b>`, ClientID: "client-id", ClientIDOrigin: "", ServerName: "acme-server"}))
			parsed := oauthtest.RequireAuthorizationErrorCallback(t, response, http.StatusBadRequest)
			require.Equal(t, callback, parsed.String())
			require.Contains(t, response.Body.String(), "Return to "+tc.destination)
			require.NotContains(t, response.Body.String(), "<script>")
			require.NotContains(t, response.Body.String(), "#ZgotmplZ")
			require.Contains(t, response.Body.String(), "&lt;script&gt;")
			require.NotContains(t, response.Body.String(), "<b>client</b>")
			require.Contains(t, response.Header().Get("Content-Security-Policy"), "default-src 'none'")
		})
	}
}

func TestAuthorizationErrorPageRejectsUnsafeSchemes(t *testing.T) {
	t.Parallel()
	for _, scheme := range []string{"javascript", "data", "vbscript", "file", "blob", "view-source"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			err := oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{CallbackURL: strings.ToUpper(scheme) + ":payload", Code: oautherr.CodeInvalidRequest, Description: "invalid request", ClientName: "", ClientID: "", ClientIDOrigin: "", ServerName: ""})
			require.Error(t, err)
			require.Contains(t, response.Body.String(), "Request could not be completed")
			require.NotContains(t, response.Body.String(), "href=")
			require.Empty(t, response.Header().Get("Location"))
		})
	}
}

func TestAuthorizationErrorPageFallbackSurvivesCanceledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	response := httptest.NewRecorder()
	err := oauthui.WriteAuthorizationError(ctx, response, oauthui.AuthorizationError{
		Status:      http.StatusForbidden,
		Code:        `<script>alert("code")</script>`,
		Description: `<img src=x onerror="alert('description')">`,
		CallbackURL: "https://client.example/callback",
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, http.StatusForbidden, response.Code)
	require.Equal(t, "text/html; charset=utf-8", response.Header().Get("Content-Type"))
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
	require.Equal(t, "no-referrer", response.Header().Get("Referrer-Policy"))
	require.Equal(t, "nosniff", response.Header().Get("X-Content-Type-Options"))
	require.Equal(t, "default-src 'none'; style-src 'unsafe-inline'; font-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'", response.Header().Get("Content-Security-Policy"))
	require.Empty(t, response.Header().Get("Location"))
	body := response.Body.String()
	require.Contains(t, body, string(consentpage.Styles))
	require.Contains(t, body, "<svg")
	require.Contains(t, body, "Secured by Speakeasy.")
	require.Contains(t, body, "Request could not be completed")
	require.Contains(t, body, "&lt;script&gt;")
	require.Contains(t, body, "&lt;img")
	require.NotContains(t, body, "<script")
	require.NotContains(t, body, "<img")
	require.NotContains(t, body, "href=")
	require.NotContains(t, body, "https://client.example/callback")
}

func TestAuthorizationErrorPageExplainsErrorForEndUsers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ code, explanation string }{
		{oautherr.CodeInvalidRequest, "started sign-in in a way"},
		{oautherr.CodeUnsupportedResponseType, "started sign-in in a way"},
		{oautherr.CodeInvalidScope, "started sign-in in a way"},
		{oautherr.CodeInvalidTarget, "is set up with an address that doesn"},
		{oautherr.CodeAccessDenied, "allowed to connect to"},
		{oautherr.CodeInvalidClient, "allowed to connect to"},
		{oautherr.CodeServerError, "This is a problem on our side"},
		{oautherr.CodeTemporarilyUnavailable, "This is a problem on our side"},
		{"vendor_specific", "couldn"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()
			traceID := trace.TraceID{0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19}
			ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, TraceState: trace.TraceState{}, Remote: false}))
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(ctx, response, oauthui.AuthorizationError{CallbackURL: "https://client.example/cb?error=" + tc.code, Code: tc.code, Description: "developer description", ClientName: "Example Client", ClientID: "client-id", ClientIDOrigin: "metadata.example", ServerName: "acme-server"}))
			body := response.Body.String()
			require.Contains(t, body, tc.explanation)
			require.Contains(t, body, "Example Client")
			require.Contains(t, body, "acme-server")
			require.Contains(t, body, traceID.String())
			require.Contains(t, body, "developer description")
			require.Contains(t, body, "Returns to")
			require.Contains(t, body, "client.example")
			require.Contains(t, body, "Client verified from")
			require.Contains(t, body, "metadata.example")
		})
	}
}

func TestAuthorizationErrorPageNamesUnknownClientAndServerGenerically(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{CallbackURL: "https://client.example/cb", Code: oautherr.CodeInvalidRequest, Description: "", ClientName: "", ClientID: "", ClientIDOrigin: "", ServerName: ""}))
	body := response.Body.String()
	require.Contains(t, body, "Your MCP client")
	require.Contains(t, body, "this MCP server")
	require.NotContains(t, body, ">Trace ID<")
}

func TestAuthorizationErrorPageCopiesTechnicalDetailsAsPlainText(t *testing.T) {
	t.Parallel()
	traceID := trace.TraceID{0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18, 0x19}
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled, TraceState: trace.TraceState{}, Remote: false}))
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(ctx, response, oauthui.AuthorizationError{CallbackURL: "https://client.example/cb?state=secret-state", Code: oautherr.CodeInvalidRequest, Description: `code_challenge is required <b>`, ClientName: "Example Client", ClientID: "client-id", ClientIDOrigin: "metadata.example", ServerName: "acme-server"}))
	oauthtest.RequireAuthorizationErrorCallback(t, response, http.StatusBadRequest)

	doc, err := html.Parse(strings.NewReader(response.Body.String()))
	require.NoError(t, err)
	copied := ""
	for node := range doc.Descendants() {
		for _, attr := range node.Attr {
			if attr.Key == "data-copy-text" {
				copied = attr.Val
			}
		}
	}
	require.Equal(t, strings.Join([]string{
		"Speakeasy authorization error",
		"Trace ID: " + traceID.String(),
		"Time: " + strings.SplitN(strings.SplitN(copied, "Time: ", 2)[1], "\n", 2)[0],
		"Error: invalid_request",
		"Error description: code_challenge is required <b>",
		"MCP client: Example Client",
		"MCP client ID: client-id",
		"Client verified from: metadata.example",
		"MCP server: acme-server",
		"Returns to: client.example",
	}, "\n"), copied)
	require.NotContains(t, copied, "secret-state")
}

func TestAuthorizationErrorPageWithoutCallback(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: status, Code: oautherr.CodeInvalidRequest, Description: "public detail"}))
			body := oauthtest.RequireAuthorizationErrorPage(t, response, status)
			require.Equal(t, oautherr.CodeInvalidRequest, body.Code)
			require.Equal(t, "public detail", body.Description)
			require.NotContains(t, response.Body.String(), "Returns to")
			require.NotContains(t, response.Body.String(), "Return to")
			require.Contains(t, response.Body.String(), "close this tab and start again")
			require.Contains(t, response.Body.String(), "data-copy-details")
		})
	}
}

func TestAuthorizationErrorPageReasonOverridesCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason oauthui.Reason
		want   string
	}{
		{"blocked", oauthui.ReasonOrganizationBlocked, "Your organization doesn't allow"},
		{"expired", oauthui.ReasonExpired, "link expired or was already used"},
		{"unavailable", oauthui.ReasonUnavailable, "This is a problem on our side"},
		{"session", oauthui.ReasonSessionChanged, "current browser or sign-in session"},
		{"restarted", oauthui.ReasonSignInRestarted, "If that sign-in is still open, finish it there. Otherwise, start connecting again from"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Code: oautherr.CodeInvalidClient, Reason: tc.reason, ClientName: "Example Client", ServerName: "example-server"}))
			body := oauthtest.RequireAuthorizationErrorPage(t, response, http.StatusBadRequest)
			require.Equal(t, oautherr.CodeInvalidClient, body.Code)
			require.Contains(t, response.Body.String(), tc.want)
			require.NotContains(t, response.Body.String(), "before you signed in")
		})
	}
}

func TestWriteTooManyAttempts(t *testing.T) {
	t.Parallel()
	refusal := oops.C(oops.CodeRateLimitExceeded)
	errorID := refusal.AsGoa(t.Context()).ID
	require.NotEmpty(t, errorID)
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteTooManyAttempts(t.Context(), response, fmt.Errorf("refused: %w", refusal)))
	body := oauthtest.RequireAuthorizationErrorPage(t, response, http.StatusTooManyRequests)
	require.Equal(t, "rate_limit_exceeded", body.Code)
	page := response.Body.String()
	require.Contains(t, page, "<title>Too many sign-in attempts · Speakeasy</title>")
	require.Regexp(t, `(?s)<h1\b[^>]*>\s*<span>Too many sign-in attempts</span>\s*</h1>`, page)
	require.NotContains(t, page, "Your MCP client")
	require.Regexp(t, `<p class="text-eyebrow[^"]*">Couldn't connect</p>`, page)
	require.Contains(t, page, "There have been too many sign-in attempts.")
	require.NotContains(t, page, "network")
	require.Contains(t, page, "Wait a few seconds, then try connecting again.")
	require.NotContains(t, page, "Return to")
	require.Contains(t, page, errorID)
}

func TestWriteTooManyAttemptsWithoutErrorID(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteTooManyAttempts(t.Context(), response, errors.New("refused")))
	require.Equal(t, "rate_limit_exceeded", oauthtest.RequireAuthorizationErrorPage(t, response, http.StatusTooManyRequests).Code)
	require.NotContains(t, response.Body.String(), "Error ID")
}

func TestAuthorizationErrorPageProviderOutage(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		provider string
		want     string
	}{
		{"named provider", "auth.example.com", "auth.example.com isn't available right now"},
		{"unknown provider", "", "The service this connection uses isn't available right now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusServiceUnavailable, Code: "unavailable", Reason: oauthui.ReasonProviderUnavailable, ProviderName: tc.provider, ClientName: "Example Client", ServerName: "example-server"}))
			page := strings.Join(strings.Fields(response.Body.String()), " ")
			require.Equal(t, http.StatusServiceUnavailable, response.Code)
			require.Contains(t, page, tc.want)
			require.Contains(t, page, "Try connecting again shortly")
			require.Contains(t, page, "This isn't something you did")
			require.NotContains(t, page, "problem on our side")
			require.NotContains(t, page, "isn't allowed")
		})
	}
}

func TestAuthorizationErrorPageSignInAddress(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusBadGateway, Code: "gateway_error", Reason: oauthui.ReasonSignInAddress, ClientName: "Example Client", ServerName: "example-server"}))
	page := strings.Join(strings.Fields(response.Body.String()), " ")
	require.Equal(t, http.StatusBadGateway, response.Code)
	require.Contains(t, page, "because its sign-in address is a private or internal one that Speakeasy can't reach. This isn't something you did.")
	require.Contains(t, page, "Ask your IT administrators to fix this server's sign-in address. Share the technical details below with them.")
	require.NotContains(t, page, "isn't available right now")
	require.NotContains(t, page, "shortly")
	require.NotContains(t, page, "problem on our side")
}

// The administrator's detail appears only under Technical details and in their copied text.
func TestAuthorizationErrorPageAdminDetailIsTechnicalOnly(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusBadGateway, Code: "gateway_error", Description: "plain sentence", Reason: oauthui.ReasonSignInAddress, AdminDetail: "The exact problem."}))
	body := response.Body.String()
	require.Contains(t, body, `data-admin-detail>The exact problem.</dd>`)
	require.Contains(t, body, "Problem: The exact problem.", "the copied technical details carry it")
	require.Equal(t, 2, strings.Count(body, "The exact problem."), "only the Problem row and the copied details carry it")
	page := strings.Join(strings.Fields(body), " ")
	require.Contains(t, page, "because its sign-in address is a private or internal one that Speakeasy can't reach. This isn't something you did.")
}

func TestAuthorizationErrorPageSignInAddressMissing(t *testing.T) {
	t.Parallel()

	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusBadGateway, Code: "gateway_error", Reason: oauthui.ReasonSignInAddressMissing, ClientName: "Example Client", ServerName: "example-server"}))
	page := strings.Join(strings.Fields(response.Body.String()), " ")
	require.Contains(t, page, "because its sign-in address doesn't exist. This isn't something you did.")
	require.Contains(t, page, "Ask your IT administrators to fix this server's sign-in address. Share the technical details below with them.")
	require.NotContains(t, page, "private or internal")
}

// The page says who has to act, and says the client isn't allowed only for an explicit OAuth client-refusal code.
func TestAuthorizationErrorPageNamesWhoActs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		page    oauthui.AuthorizationError
		want    []string
		without []string
	}{
		{
			name:    "no server access",
			page:    oauthui.AuthorizationError{Status: http.StatusForbidden, Code: "forbidden", Reason: oauthui.ReasonNoServerAccess, ClientName: "Example Client", ServerName: "example-server"},
			want:    []string{`You don't have access to <span class="text-foreground font-medium">example-server</span>.`, "Ask your IT administrators for access. Share the technical details below with them.", "You can close this tab."},
			without: []string{"isn't allowed", "start again"},
		},
		{
			name:    "sign-in setup",
			page:    oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: "unauthorized", Reason: oauthui.ReasonSignInSetup},
			want:    []string{"Your MCP client couldn't connect to this MCP server because the server's sign-in setup needs fixing. This isn't something you did.", "Signing in again won't help. Ask your IT administrators to fix this server's sign-in setup. Share the technical details below with them.", "You can close this tab."},
			without: []string{"isn't allowed", "shortly", "start again"},
		},
		{
			name:    "bare 403",
			page:    oauthui.AuthorizationError{Status: http.StatusForbidden, Code: "forbidden"},
			want:    []string{"Your MCP client couldn't connect to this MCP server. The connection could not be completed.", "Try connecting again from your MCP client.", "You can close this tab and start again from your MCP client."},
			without: []string{"isn't allowed", "problem on our side"},
		},
		{
			name:    "bare 401",
			page:    oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: "unauthorized"},
			want:    []string{"Your MCP client couldn't connect to this MCP server. The connection could not be completed."},
			without: []string{"isn't allowed", "problem on our side"},
		},
		{
			name:    "connection not allowed",
			page:    oauthui.AuthorizationError{Status: http.StatusForbidden, Code: "forbidden", Reason: oauthui.ReasonConnectionNotAllowed, ClientName: "Example Client", ServerName: "example-server"},
			want:    []string{`<span class="text-foreground font-medium">Example Client</span> couldn't connect to <span class="text-foreground font-medium">example-server</span> because this connection isn't allowed.`, "Ask your IT administrators if you need access. Share the technical details below with them.", "You can close this tab."},
			without: []string{"isn't allowed to connect", "start again", "Try connecting again"},
		},
		{
			name:    "sign-in setup with a dashboard link",
			page:    oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: "unauthorized", Reason: oauthui.ReasonSignInSetup, ClientName: "Speakeasy dashboard", Recovery: &oauthui.RecoveryLink{URL: "https://app.example.test/@self", Label: "Return to dashboard"}},
			want:    []string{"Signing in again won't help.", "You can close this tab.", "Return to dashboard"},
			without: []string{"try again", "Try connecting again", "start again"},
		},
		{
			name:    "no server access with a dashboard link",
			page:    oauthui.AuthorizationError{Status: http.StatusForbidden, Code: "forbidden", Reason: oauthui.ReasonNoServerAccess, ClientName: "Speakeasy dashboard", Recovery: &oauthui.RecoveryLink{URL: "https://app.example.test/@self", Label: "Return to dashboard"}},
			want:    []string{"Ask your IT administrators for access.", "You can close this tab.", "Return to dashboard"},
			without: []string{"try again", "Try connecting again", "start again"},
		},
		{
			name:    "general page with a dashboard link",
			page:    oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: "unauthorized", ClientName: "Speakeasy dashboard", Recovery: &oauthui.RecoveryLink{URL: "https://app.example.test/@self", Label: "Return to dashboard"}},
			want:    []string{"Use the button below to return to", "and try again.", "Return to dashboard"},
			without: []string{"Try connecting again", "Close this tab"},
		},
		{
			name:    "dashboard popup",
			page:    oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: "unauthorized", ClientName: "Speakeasy dashboard", Popup: true, Recovery: &oauthui.RecoveryLink{URL: "https://app.example.test/@self", Label: "Return to dashboard"}},
			want:    []string{"Close this tab and try again from the Speakeasy dashboard. If it still fails, share the technical details below with your IT administrators.", "You can close this tab."},
			without: []string{"Return to dashboard", "Use the button below", "Try connecting again", "start again"},
		},
		{
			name:    "dashboard popup on the sign-in setup page",
			page:    oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: "unauthorized", Reason: oauthui.ReasonSignInSetup, ClientName: "Speakeasy dashboard", Popup: true},
			want:    []string{"Signing in again won't help.", "You can close this tab."},
			without: []string{"Return to dashboard", "try again", "Try connecting again"},
		},
		{
			name: "explicit access_denied keeps the page",
			page: oauthui.AuthorizationError{Status: http.StatusForbidden, Code: oautherr.CodeAccessDenied},
			want: []string{"Your MCP client isn't allowed to connect to this MCP server."},
		},
		{
			name: "explicit unauthorized_client keeps the page",
			page: oauthui.AuthorizationError{Status: http.StatusUnauthorized, Code: oautherr.CodeUnauthorizedClient},
			want: []string{"Your MCP client isn't allowed to connect to this MCP server."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, tc.page))
			page := pageText(response)
			require.Equal(t, tc.page.Status, response.Code)
			for _, want := range tc.want {
				require.Contains(t, page, want)
			}
			for _, without := range tc.without {
				require.NotContains(t, page, without)
			}
		})
	}
}

func TestAuthorizationErrorRecoveryLink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		setup  bool
		reason oauthui.Reason
	}{
		{name: "setup", setup: true},
		{name: "canceled", reason: oauthui.ReasonCanceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const destination = "https://app.example.test/@self/setup"
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{
				Setup: tc.setup, Reason: tc.reason, Status: http.StatusForbidden,
				Code: oautherr.CodeAccessDenied, Description: "forbidden",
				Recovery: &oauthui.RecoveryLink{URL: destination, Label: "Open <organization> setup"},
			}))
			body := oauthtest.RequireAuthorizationErrorRecovery(t, response, http.StatusForbidden, destination)
			require.Equal(t, oautherr.CodeAccessDenied, body.Code)
			require.Equal(t, "forbidden", body.Description)
			require.Contains(t, response.Body.String(), "Open &lt;organization&gt; setup")
			require.NotContains(t, response.Body.String(), "Return to app.example.test", "recovery must not use OAuth callback wording")
		})
	}
}

func TestAuthorizationErrorRejectsUnsafeRecoveryLink(t *testing.T) {
	t.Parallel()
	for _, target := range []string{
		"javascript:alert(1)", "data:text/html,example", "//untrusted.example/setup",
		"/@self/setup", "https://", "https://user:password@app.example.test/setup", "com.example.app:callback",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			err := oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{
				Status: http.StatusForbidden, Code: oautherr.CodeAccessDenied,
				Recovery: &oauthui.RecoveryLink{URL: target, Label: "Open organization setup"},
			})
			require.Error(t, err)
			require.Equal(t, http.StatusForbidden, response.Code)
			require.NotContains(t, response.Body.String(), "href=")
			require.Empty(t, response.Header().Get("Location"))
		})
	}
}

// Every failure page leads with what happened, in normal text with the names picked out.
func TestAuthorizationErrorLeadsWithWhatHappened(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		page oauthui.AuthorizationError
	}{
		{"connection", oauthui.AuthorizationError{Status: http.StatusBadRequest, Code: "invalid_request", ClientName: "Client", ServerName: "Server"}},
		{"provider outage", oauthui.AuthorizationError{Status: http.StatusServiceUnavailable, Code: "unavailable", Reason: oauthui.ReasonProviderUnavailable, ClientName: "Client", ServerName: "Server"}},
		{"setup", oauthui.AuthorizationError{Status: http.StatusBadRequest, Code: "invalid_request", Setup: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, tc.page))
			require.Contains(t, response.Body.String(), `<p class="text-sm text-foreground" data-what-happened>`)
			if tc.page.ClientName != "" {
				require.Contains(t, response.Body.String(), `<span class="text-foreground font-medium">Client</span>`)
			}
		})
	}
}

// pageText is the rendered page with whitespace collapsed and apostrophes unescaped.
func pageText(response *httptest.ResponseRecorder) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(response.Body.String()), " "), "&#39;", "'")
}

// Only an outage says to retry; a fault of ours points to support.
func TestAuthorizationErrorPageRetriesOnlyOutages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		status    int
		want      string
		wantRetry bool
	}{
		{"internal fault", http.StatusInternalServerError, "Share the technical details below with Speakeasy support.", false},
		{"not implemented", http.StatusNotImplemented, "Share the technical details below with Speakeasy support.", false},
		{"bad gateway", http.StatusBadGateway, "Try connecting again shortly.", true},
		{"outage", http.StatusServiceUnavailable, "Try connecting again shortly.", true},
		{"gateway timeout", http.StatusGatewayTimeout, "Try connecting again shortly.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: tc.status, Code: "unexpected", ErrorID: "err-123", ClientName: "Example Client", ServerName: "example-server"}))
			page := pageText(response)
			require.Contains(t, page, "This is a problem on our side")
			require.Contains(t, page, tc.want)
			require.Equal(t, tc.wantRetry, strings.Contains(page, "again shortly"))
			require.Contains(t, page, "err-123")
		})
	}
}

// A failed server connection check names the check, and says to retry only when retrying can help.
func TestAuthorizationErrorPageNamesTheConnectionCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason    oauthui.Reason
		want      string
		wantRetry bool
	}{
		{oauthui.ReasonCheckFailed, "Share the technical details below with Speakeasy support.", false},
		{oauthui.ReasonCheckUnavailable, "Try again shortly. If it keeps happening, share the technical details below with Speakeasy support.", true},
		{oauthui.ReasonCheckNeedsAdmin, "Ask your IT administrators to check this server's connection settings.", false},
		{oauthui.ReasonCheckNotAllowed, "Ask your IT administrators for access. Share the technical details below with them.", false},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			t.Parallel()
			response := httptest.NewRecorder()
			require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusInternalServerError, Code: "unexpected", Reason: tc.reason, ErrorID: "err-123"}))
			page := pageText(response)
			require.Contains(t, page, "<title>Couldn't check the connection · Speakeasy</title>")
			require.Contains(t, page, "Checking the server's connection")
			require.NotContains(t, page, "Your MCP client")
			require.NotContains(t, page, "Couldn't connect")
			require.Contains(t, page, tc.want)
			require.Equal(t, tc.wantRetry, strings.Contains(page, "again shortly"))
			require.Contains(t, page, "back button")
			require.Contains(t, page, "err-123")
		})
	}
}

func TestAuthorizationErrorPageAsksToSignInAgain(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusBadRequest, Code: "bad_request", Reason: oauthui.ReasonSignInRequired, ClientName: "Speakeasy dashboard", ServerName: "example-server"}))
	page := pageText(response)
	require.Contains(t, page, "Your sign-in service needs you to sign in again")
	require.Contains(t, page, "sign in when your sign-in service asks")
	require.Contains(t, page, "Speakeasy dashboard")
	require.NotContains(t, strings.ToLower(page), "your mcp client")
}

// A fault on organization setup keeps setup wording rather than calling the link incomplete.
func TestAuthorizationErrorPageSetupFault(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Setup: true, Status: http.StatusInternalServerError, Code: oautherr.CodeServerError}))
	page := pageText(response)
	require.Contains(t, page, "Speakeasy couldn't finish checking your setup. This is a problem on our side")
	require.NotContains(t, page, "incomplete")
}

// A first-party sign-in service outage names the sign-in service, not the connection's service.
func TestAuthorizationErrorPageSignInServiceUnavailable(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusServiceUnavailable, Code: "unavailable", Reason: oauthui.ReasonSignInUnavailable, ClientName: "Speakeasy dashboard"}))
	page := pageText(response)
	require.Contains(t, page, "Your sign-in service isn't available right now. This isn't something you did.")
	require.Contains(t, page, "Try again in a few minutes. If it keeps happening, share the technical details below with your IT administrators or Speakeasy support.")
	require.NotContains(t, page, "The service this connection uses")
}

// A sign-in the service refused for an unnamed reason may be an outage or a broken setup: retry, then IT administrators.
func TestAuthorizationErrorPageSignInFailed(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusBadRequest, Code: "bad_request", Reason: oauthui.ReasonSignInFailed, ClientName: "Speakeasy dashboard"}))
	page := pageText(response)
	require.Contains(t, page, "Your sign-in service couldn't sign you in. This isn't something you did.")
	require.Contains(t, page, "Try again. If it keeps happening, share the technical details below with your IT administrators.")
	require.NotContains(t, page, "isn't available right now")
}

func TestAuthorizationErrorConnectionReference(t *testing.T) {
	t.Parallel()

	render := func(ctx context.Context) string {
		w := httptest.NewRecorder()
		require.NoError(t, oauthui.WriteAuthorizationError(ctx, w, oauthui.AuthorizationError{Status: http.StatusForbidden, Code: "access_denied"}))
		return w.Body.String()
	}

	require.NotContains(t, render(contextvalues.WithConnectionReferenceSlot(t.Context())), "data-connection-reference", "no stored row, no reference")

	ctx := contextvalues.WithConnectionReferenceSlot(t.Context())
	contextvalues.SetConnectionReference(ctx, "6f1c0000-0000-0000-0000-000000000000")
	body := render(ctx)
	require.Contains(t, body, "data-connection-reference")
	require.Contains(t, body, "6f1c0000-0000-0000-0000-000000000000")
	require.Contains(t, body, "Reference: <span")
}

func TestAuthorizationErrorPage_SignInNotStartedShowsItsSentence(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusBadRequest, Code: "bad_request", Reason: oauthui.ReasonSignInNotStarted, Description: "This page expired; start connecting again."}))
	page := strings.Join(strings.Fields(stdhtml.UnescapeString(response.Body.String())), " ")
	require.Contains(t, page, "Couldn't start a new sign-in")
	require.Contains(t, page, "data-what-happened> This page expired; start connecting again. </p>")
	require.NotContains(t, page, "close this tab")
	require.NotContains(t, page, "Couldn't connect")
}

// An action that fixes the problem sits under the advice, before the technical
// details; "You can close this tab." ends the page with no button under it.
func TestAuthorizationErrorPagePutsTheFixWithTheAdvice(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{
		Status: http.StatusForbidden, Code: "forbidden", Reason: oauthui.ReasonNoServerAccess,
		Recovery: &oauthui.RecoveryLink{URL: "https://app.example.test/example/request-access?resource_id=server", Label: "Request access", Fixes: true},
	}))
	page := pageText(response)
	order := []string{
		"You don't have access to this MCP server.",
		"Ask your IT administrators for access, or request it here.",
		"Request access",
		"Technical details",
		"You can close this tab.",
	}
	at := -1
	for _, want := range order {
		next := strings.Index(page, want)
		require.Greater(t, next, at, "%q comes after the text before it in %q", want, page)
		at = next
	}
	require.Equal(t, 1, strings.Count(page, "Request access"))
	_, last, found := strings.Cut(page, "You can close this tab.")
	require.True(t, found)
	require.NotContains(t, last, "<a ", "no button under the last line")
	require.Contains(t, response.Body.String(), `data-recovery-fix`)
	require.NotContains(t, page, "request it here. Share the technical details", "the technical details row sits right under the advice")
	require.Contains(t, page, `class="bg-primary text-primary-foreground`, "the one useful action is the primary button")
}

// Without a request link the advice stays as it was and no button shows.
func TestAuthorizationErrorPageWithoutAFixKeepsTheAdvice(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	require.NoError(t, oauthui.WriteAuthorizationError(t.Context(), response, oauthui.AuthorizationError{Status: http.StatusForbidden, Code: "forbidden", Reason: oauthui.ReasonNoServerAccess}))
	page := pageText(response)
	require.Contains(t, page, "Ask your IT administrators for access. Share the technical details below with them.")
	require.NotContains(t, page, "request it here")
	require.NotContains(t, response.Body.String(), "data-recovery-fix")
}
