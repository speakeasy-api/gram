package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

func TestLogSafeURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "no secrets untouched",
			in:   "/rpc/skills.list?limit=10",
			want: "/rpc/skills.list?limit=10",
		},
		{
			name: "token query parameter redacted",
			in:   "/rpc/skills.getShared?token=supersecret",
			want: "/rpc/skills.getShared?token=REDACTED",
		},
		{
			name: "staff OAuth query credentials redacted",
			in:   "/admin-mcp/authorize?code=secret&state=secret&code_verifier=secret&return_to=secret&client_id=client_123",
			want: "/admin-mcp/authorize?code=REDACTED&state=REDACTED&code_verifier=REDACTED&return_to=REDACTED&client_id=client_123",
		},
		{
			name: "support handoff query parameter redacted",
			in:   "/rpc/auth.login?support_handoff=opaque-secret&redirect=%2Fhome",
			want: "/rpc/auth.login?support_handoff=REDACTED&redirect=%2Fhome",
		},
		{
			name: "token query parameter redacted among others",
			in:   "/rpc/chatSessions.revoke?a=1&token=supersecret",
			want: "/rpc/chatSessions.revoke?a=1&token=REDACTED",
		},
		{
			name: "shared skill path segment redacted",
			in:   "/shared/skills/supersecrettoken",
			want: "/shared/skills/REDACTED",
		},
		{
			name: "shared skill path with trailing segment redacted",
			in:   "/shared/skills/supersecrettoken/extra",
			want: "/shared/skills/REDACTED/extra",
		},
		{
			name: "shared skill path and token query both redacted",
			in:   "/shared/skills/supersecrettoken?token=alsosecret",
			want: "/shared/skills/REDACTED?token=REDACTED",
		},
		{
			name: "shared skills prefix without token untouched",
			in:   "/shared/skills/",
			want: "/shared/skills/",
		},
		{
			name: "shared handoff path segment redacted",
			in:   "/shared/handoffs/aabbccddeeff00112233445566778899aabbccddeeff00112233445566778899",
			want: "/shared/handoffs/REDACTED",
		},
		{
			name: "marketplace token path segment redacted",
			in:   "/marketplace/abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ.git/info/refs?service=git-upload-pack",
			want: "/marketplace/REDACTED/info/refs?service=git-upload-pack",
		},
		{
			name: "marketplace token behind empty segment redacted",
			in:   "/marketplace//abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ.git/info/refs",
			want: "/marketplace/REDACTED",
		},
		{
			name: "marketplace token behind dot segment redacted",
			in:   "/marketplace/./abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ.git/info/refs",
			want: "/marketplace/REDACTED",
		},
		{
			name: "marketplace reached through traversal redacted",
			in:   "/x/../marketplace/abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ.git/info/refs",
			want: "/marketplace/REDACTED",
		},
		{
			name: "marketplace path cleaned away still redacted",
			in:   "/marketplace/abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ.git/../../x",
			want: "/marketplace/REDACTED",
		},
		{
			name: "noncanonical path naming marketplace elsewhere untouched",
			in:   "/docs//marketplace-guide",
			want: "/docs//marketplace-guide",
		},
		{
			name: "unrelated noncanonical path untouched",
			in:   "/rpc//toolsets.list",
			want: "/rpc//toolsets.list",
		},
		{
			name: "unrelated shared path untouched",
			in:   "/shared/other/value",
			want: "/shared/other/value",
		},
		{
			name: "absolute referrer URL with tokenized path redacted",
			in:   "https://app.example.com/shared/skills/supersecrettoken",
			want: "https://app.example.com/shared/skills/REDACTED",
		},
		{
			name: "absolute referrer URL with token query redacted",
			in:   "https://app.example.com/page?token=supersecret",
			want: "https://app.example.com/page?token=REDACTED",
		},
		{
			name: "login email query parameter redacted",
			in:   "/rpc/auth.login?email=dev%40acme.corp",
			want: "/rpc/auth.login?email=REDACTED",
		},
		{
			name: "agent email query parameter redacted alongside other params",
			in:   "/rpc/agent.getPlugins?email=dev%40acme.corp&org_name=acme",
			want: "/rpc/agent.getPlugins?email=REDACTED&org_name=acme",
		},
		{
			name: "every occurrence of a repeated email parameter redacted",
			in:   "/rpc/auth.login?email=first%40acme.corp&email=second%40acme.corp",
			want: "/rpc/auth.login?email=REDACTED&email=REDACTED",
		},
		{
			name: "chat search query parameter redacted",
			in:   "/rpc/chat.listChats?search=dev%40acme.corp&limit=10",
			want: "/rpc/chat.listChats?search=REDACTED&limit=10",
		},
		{
			name: "command resource query redacted",
			in:   "/rpc/commandSearch.search?q=sensitive-resource",
			want: "/rpc/commandSearch.search?q=REDACTED",
		},
		{
			name: "admin review queue search redacted",
			in:   "/admin/cimdClientCandidates.list?status=pending&q=https%3A%2F%2Frestricted.example.test%2Fclient.json",
			want: "/admin/cimdClientCandidates.list?status=pending&q=REDACTED",
		},
		{
			name: "admin AI product search redacted",
			in:   "/admin/aiProducts.list?query=restricted-product&include_deleted=true",
			want: "/admin/aiProducts.list?query=REDACTED&include_deleted=true",
		},
		{
			name: "credential and personal data redacted together",
			in:   "/rpc/auth.login?email=dev%40acme.corp&token=supersecret",
			want: "/rpc/auth.login?email=REDACTED&token=REDACTED",
		},
		{
			name: "empty email query parameter still redacted",
			in:   "/rpc/auth.login?email=",
			want: "/rpc/auth.login?email=REDACTED",
		},
		{
			name: "login analytics session id redacted, utm params kept",
			in:   "/rpc/auth.login?utm_source=linkedin&analytics_session_id=sess-123",
			want: "/rpc/auth.login?utm_source=linkedin&analytics_session_id=REDACTED",
		},
		{
			name: "unlisted parameter carrying an address untouched",
			in:   "/rpc/organizations.listMembers?user_id=abc123",
			want: "/rpc/organizations.listMembers?user_id=abc123",
		},
		{
			name: "parameter merely containing a denylisted name untouched",
			in:   "/rpc/auth.login?xemail=1&emails_enabled=true",
			want: "/rpc/auth.login?xemail=1&emails_enabled=true",
		},
		{
			name: "percent-encoded email key redacted",
			in:   "/rpc/auth.login?em%61il=dev%40acme.corp",
			want: "/rpc/auth.login?em%61il=REDACTED",
		},
		{
			name: "percent-encoded token key redacted",
			in:   "/rpc/skills.getShared?to%6ben=supersecret",
			want: "/rpc/skills.getShared?to%6ben=REDACTED",
		},
		{
			name: "percent-encoded key redacted alongside plain parameters",
			in:   "/rpc/auth.login?redirect=%2Fhome&em%61il=dev%40acme.corp",
			want: "/rpc/auth.login?redirect=%2Fhome&em%61il=REDACTED",
		},
		{
			name: "semicolon inside a redacted value takes the whole value",
			in:   "/rpc/auth.login?email=dev%40acme.corp;x=1",
			want: "/rpc/auth.login?email=REDACTED",
		},
		{
			name: "search value full of semicolons redacted to the end",
			in:   "/rpc/chat.listChats?search=select;from;users",
			want: "/rpc/chat.listChats?search=REDACTED",
		},
		{
			name: "semicolons in a redacted value do not reach a later parameter",
			in:   "/rpc/chat.listChats?search=a;b;c&limit=10",
			want: "/rpc/chat.listChats?search=REDACTED&limit=10",
		},
		{
			name: "semicolon used as a separator still redacted",
			in:   "/rpc/auth.login?a=1;email=dev%40acme.corp",
			want: "/rpc/auth.login?a=1;email=REDACTED",
		},
		{
			name: "invalid percent escape in a redacted value still redacted",
			in:   "/rpc/auth.login?email=%zz-dev%40acme.corp",
			want: "/rpc/auth.login?email=REDACTED",
		},
		{
			name: "invalid percent escape elsewhere does not defeat redaction",
			in:   "/rpc/auth.login?broken=%zz&email=dev%40acme.corp",
			want: "/rpc/auth.login?broken=%zz&email=REDACTED",
		},
		{
			name: "invite token redacted",
			in:   "/invite?invite_token=supersecret",
			want: "/invite?invite_token=REDACTED",
		},
		{
			name: "unrelated parameters keep their order and encoding",
			in:   "/rpc/auth.login?redirect=%2Fhome&email=dev%40acme.corp&org_name=acme+corp",
			want: "/rpc/auth.login?redirect=%2Fhome&email=REDACTED&org_name=acme+corp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			u, err := url.Parse(tt.in)
			require.NoError(t, err)
			require.Equal(t, tt.want, logSafeURL(u))
		})
	}
}

// Fixtures for the worst case the redaction has to survive: an address in the
// request query, a second one in the Referer, and a live token alongside both.
const (
	personalDataEmail   = "dev@acme.corp"
	refererEmail        = "referred@acme.corp"
	personalDataTarget  = "/rpc/auth.login?email=dev%40acme.corp&org_name=acme&token=supersecret"
	personalDataReferer = "https://app.example.com/signup?email=referred%40acme.corp"
)

// Covers the wiring rather than logSafeURL alone: the redacted URL, not the
// raw one, is what the middleware hands to slog. Asserting over the whole log
// buffer catches any attribute carrying the raw URL, not just url.original.
func TestHTTPLoggingMiddlewareKeepsPersonalDataOutOfLogs(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{
		AddSource:   false,
		Level:       slog.LevelDebug,
		ReplaceAttr: nil,
	}))

	handler := NewHTTPLoggingMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, personalDataTarget, nil)
	req.Header.Set("Referer", personalDataReferer)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	logs := buf.String()
	require.NotEmpty(t, logs, "middleware emitted no log lines, so the assertions below would pass vacuously")
	// A URL reaches the log through url.URL.String(), which percent-encodes
	// the "@", so both forms of an address must be absent.
	for _, email := range []string{personalDataEmail, refererEmail} {
		require.NotContains(t, logs, email, "email reached the logs")
		require.NotContains(t, logs, url.QueryEscape(email), "percent-encoded email reached the logs")
	}
	require.NotContains(t, logs, "supersecret", "token reached the logs")
	require.Contains(t, logs, "REDACTED")
}

func TestHTTPLoggingMiddlewarePropagatesPanics(t *testing.T) {
	t.Parallel()

	handler := NewHTTPLoggingMiddleware(testenv.NewLogger(t))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	require.PanicsWithValue(t, "boom", func() {
		handler.ServeHTTP(httptest.NewRecorder(), req)
	})
}

func TestHTTPLoggingMiddlewarePreservesAbortHandlerPanic(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	handler := NewHTTPLoggingMiddleware(logger)(NewRecovery(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	})))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		handler.ServeHTTP(httptest.NewRecorder(), req)
	})
}

func TestHTTPLoggingMiddlewareOmitsEmptyOptionalAttributes(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	handler := NewHTTPLoggingMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	logs := buf.String()
	require.NotEmpty(t, logs)
	require.NotContains(t, logs, string(attr.HTTPRouteKey))
	require.NotContains(t, logs, string(attr.HTTPRequestIDKey))
	require.NotContains(t, logs, string(attr.HTTPRequestHeaderRefererKey))
	require.NotContains(t, logs, string(attr.HTTPRequestHeaderUserAgentKey))
	require.NotContains(t, logs, string(attr.HTTPRefererHostKey))
}

func TestHTTPLoggingMiddlewareNormalizesRoutePattern(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	handler := NewHTTPLoggingMiddleware(logger)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/rpc/widgets.list", nil)
	req.Pattern = "POST /rpc/widgets.list"
	handler.ServeHTTP(httptest.NewRecorder(), req)

	var event map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &event))
	require.Equal(t, "/rpc/widgets.list", event[string(attr.HTTPRouteKey)])
}

// The request context is the second sink: every downstream handler that logs
// inherits ReqURL from here, so a raw URL stored on it leaks far from this
// middleware.
func TestHTTPLoggingMiddlewareKeepsPersonalDataOutOfRequestContext(t *testing.T) {
	t.Parallel()

	var (
		captured *contextvalues.RequestContext
		found    bool
	)

	handler := NewHTTPLoggingMiddleware(testenv.NewLogger(t))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, found = contextvalues.GetRequestContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, personalDataTarget, nil)
	req.Header.Set("Referer", personalDataReferer)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	require.True(t, found, "middleware did not install a request context")
	require.Equal(t, "/rpc/auth.login?email=REDACTED&org_name=acme&token=REDACTED", captured.ReqURL)
	require.Equal(t, "https://app.example.com/signup?email=REDACTED", captured.Referer)
}

// A late error-path WriteHeader after the response has committed is ignored
// by net/http; the wrapper's recorded status must not change either, or
// access logs relabel an already-sent response (e.g. a relayed SSE stream
// that dies mid-flight gets logged as a 500 despite a 200 on the wire).
func TestResponseWriterIgnoresWriteHeaderAfterWriteHeader(t *testing.T) {
	t.Parallel()

	inner := httptest.NewRecorder()
	rw := newResponseWriter(inner)

	rw.WriteHeader(http.StatusOK)
	rw.WriteHeader(http.StatusInternalServerError)

	require.Equal(t, http.StatusOK, rw.statusCode)
	require.Equal(t, http.StatusOK, inner.Code)
}

func TestResponseWriterIgnoresWriteHeaderAfterWrite(t *testing.T) {
	t.Parallel()

	inner := httptest.NewRecorder()
	rw := newResponseWriter(inner)

	_, err := rw.Write([]byte("body"))
	require.NoError(t, err)
	rw.WriteHeader(http.StatusInternalServerError)

	require.Equal(t, http.StatusOK, rw.statusCode)
	require.Equal(t, http.StatusOK, inner.Code)
}

func TestResponseWriterIgnoresWriteHeaderAfterFlush(t *testing.T) {
	t.Parallel()

	inner := httptest.NewRecorder()
	rw := newResponseWriter(inner)

	rw.Flush()
	rw.WriteHeader(http.StatusInternalServerError)

	require.Equal(t, http.StatusOK, rw.statusCode)
}
