package remotemcp

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
)

const rateLimitedText = "rate limit exceeded: too many requests\nretry later"

// cannedAnswer is one upstream answer to a JSON-RPC method.
type cannedAnswer struct {
	status      int
	contentType string
	retryAfter  string
	body        string
}

// methodUpstream answers each JSON-RPC method with its canned answer.
func methodUpstream(t *testing.T, answers map[string]cannedAnswer) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &req)
		answer, ok := answers[req.Method]
		if !ok {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if answer.contentType != "" {
			w.Header().Set("Content-Type", answer.contentType)
		}
		if answer.retryAfter != "" {
			w.Header().Set("Retry-After", answer.retryAfter)
		}
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// rateLimitedReply is the JSON-RPC error the app got.
type rateLimitedReply struct {
	ID    *int `json:"id"`
	Error struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	} `json:"error"`
}

// A plain-text 429 reaches the app as a JSON-RPC error for its request, keeping the 429 and
// Retry-After, and is still recorded as the server rate limiting.
func TestRequestConnections_RateLimitedPlainText(t *testing.T) {
	t.Parallel()

	for _, wait := range []struct {
		name       string
		retryAfter string
		message    string
		header     string
	}{
		{name: "no Retry-After", retryAfter: "", message: "Try again shortly.", header: ""},
		{name: "Retry-After seconds", retryAfter: "30", message: "Try again in 30 seconds.", header: "30"},
		{name: "Retry-After date", retryAfter: "date", message: "Try again in ", header: "date"},
		{name: "unreadable Retry-After", retryAfter: "soon", message: "Try again shortly.", header: "soon"},
	} {
		for _, method := range answeredMethods {
			t.Run(wait.name+" on "+method.name, func(t *testing.T) {
				t.Parallel()

				retryAfter, header := wait.retryAfter, wait.header
				at := time.Now().Add(90 * time.Second).Truncate(time.Second)
				if retryAfter == "date" {
					retryAfter = at.UTC().Format(http.TimeFormat)
					header = retryAfter
				}
				upstream := methodUpstream(t, map[string]cannedAnswer{method.name: {status: http.StatusTooManyRequests, contentType: "text/plain; charset=utf-8", retryAfter: retryAfter, body: rateLimitedText}})
				rec := mcpconnectionattemptstest.New(t)
				sent := time.Now()
				rr := serveRequest(t, recordingConnections(rec, "token"), upstream, method.body)
				answered := time.Now()

				row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)
				require.Len(t, rec.Rows(), 1)
				require.Equal(t, string(mcpconnectionattempts.WhoProvider), row.WhoFixes)
				require.Equal(t, method.label, row.SubReason)

				require.Equal(t, http.StatusOK, rr.Code, "SDK clients read a JSON-RPC error only on a 2xx")
				require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
				require.Equal(t, "1", rr.Header().Get(constants.HeaderProxiedResponse))
				require.Equal(t, header, rr.Header().Get("Retry-After"))

				var reply rateLimitedReply
				require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply), rr.Body.String())
				require.NotNil(t, reply.ID)
				require.Equal(t, map[string]int{"initialize": 1, "tools/list": 2, "tools/call": 7}[method.name], *reply.ID, "the error answers the app's request")
				require.Equal(t, -32603, reply.Error.Code)
				require.True(t, strings.HasPrefix(reply.Error.Message, "The server is rate limiting requests. "+wait.message), reply.Error.Message)
				require.Contains(t, reply.Error.Message, contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String(), "the app gets the row's reference")
				require.NotContains(t, reply.Error.Message, "rate limit exceeded", "the server's own words stay out of the message")
				require.Equal(t, "rate limit exceeded: too many requests", reply.Error.Data["upstream_reason"], "only the first line is kept")
				require.InDelta(t, http.StatusTooManyRequests, reply.Error.Data["upstream_status"], 0)
				require.Equal(t, "text/plain; charset=utf-8", reply.Error.Data["upstream_content_type"])
				require.NotContains(t, reply.Error.Data, "upstream_body")
				switch wait.name {
				case "Retry-After seconds":
					require.InDelta(t, 30, reply.Error.Data["retry_after_seconds"], 0)
				case "Retry-After date":
					seconds, ok := reply.Error.Data["retry_after_seconds"].(float64)
					require.True(t, ok)
					require.GreaterOrEqual(t, seconds, math.Floor(at.Sub(answered).Seconds()))
					require.LessOrEqual(t, seconds, math.Ceil(at.Sub(sent).Seconds()))
				default:
					require.NotContains(t, reply.Error.Data, "retry_after_seconds")
				}
			})
		}
	}
}

// In a session the server answers with streams, a plain-text 429 still reaches the app as a
// JSON-RPC error, and the stream answer before it is unchanged.
func TestRequestConnections_RateLimitedInStreamingSession(t *testing.T) {
	t.Parallel()

	initResult := `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"upstream","version":"1.0.0"}}}`
	upstream := methodUpstream(t, map[string]cannedAnswer{
		"initialize": {status: http.StatusOK, contentType: "text/event-stream", body: "data: " + initResult + "\n\n"},
		"tools/list": {status: http.StatusTooManyRequests, contentType: "text/plain", retryAfter: "5", body: "Too Many Requests"},
	})

	rec := mcpconnectionattemptstest.New(t)
	init := serveRequest(t, recordingConnections(rec, "token"), upstream, connectionInitialize)
	require.Equal(t, http.StatusOK, init.Code)
	require.Contains(t, init.Header().Get("Content-Type"), "text/event-stream")
	require.Contains(t, init.Body.String(), initResult)
	rec.RequireNothing()

	rr := serveRequest(t, recordingConnections(rec, "token"), upstream, connectionToolsList)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "application/json", rr.Header().Get("Content-Type"))
	require.Equal(t, "5", rr.Header().Get("Retry-After"))
	var reply rateLimitedReply
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply), rr.Body.String())
	require.Equal(t, 2, *reply.ID)
	require.Contains(t, reply.Error.Message, "Try again in 5 seconds.")
	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)
	require.Equal(t, "tools_list", row.SubReason)
}

// A 429 the app can already read, or one owed no reply, reaches the app as before.
func TestRequestConnections_RateLimitedAnswersUnchanged(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		request string
		answer  cannedAnswer
		method  string
	}{
		{name: "JSON-RPC error for the request", request: connectionToolsList, method: "tools/list", answer: cannedAnswer{status: http.StatusTooManyRequests, contentType: "application/json", retryAfter: "30", body: `{"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"slow down"}}`}},
		{name: "JSON-RPC error with no id", request: connectionInitialize, method: "initialize", answer: cannedAnswer{status: http.StatusTooManyRequests, contentType: "application/json", retryAfter: "30", body: `{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"slow down"}}`}},
		{name: "notification", request: connectionNotice, method: "notifications/initialized", answer: cannedAnswer{status: http.StatusTooManyRequests, contentType: "text/plain", retryAfter: "30", body: rateLimitedText}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			rr := serveRequest(t, recordingConnections(rec, "token"), methodUpstream(t, map[string]cannedAnswer{tc.method: tc.answer}), tc.request)
			require.Equal(t, http.StatusTooManyRequests, rr.Code)
			require.Equal(t, tc.answer.body, rr.Body.String(), "the body is relayed as sent")
			require.Equal(t, tc.answer.contentType, rr.Header().Get("Content-Type"))
			require.Equal(t, "30", rr.Header().Get("Retry-After"))
			if tc.request != connectionNotice {
				rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)
			}
		})
	}
}

// A 2xx keeps its answer, even one that carries a Retry-After.
func TestRequestConnections_SuccessWithRetryAfterUnchanged(t *testing.T) {
	t.Parallel()

	result := `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`
	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequest(t, recordingConnections(rec, "token"), methodUpstream(t, map[string]cannedAnswer{"tools/list": {status: http.StatusOK, contentType: "application/json", retryAfter: "30", body: result}}), connectionToolsList)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "30", rr.Header().Get("Retry-After"))
	var reply map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply))
	require.NotContains(t, reply, "error")
	require.Contains(t, reply, "result")
	rec.RequireNothing()
}

// A web page sent with a 429 gives the app no excerpt of the page.
func TestRequestConnections_RateLimitedPageHasNoExcerpt(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusTooManyRequests, "text/html", webPage), connectionInitialize)
	require.Equal(t, http.StatusOK, rr.Code)
	var reply rateLimitedReply
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply), rr.Body.String())
	require.NotContains(t, reply.Error.Data, "upstream_reason")
	require.NotContains(t, rr.Body.String(), "Welcome")
	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)
}

// Other 429 bodies the app cannot read are answered the same way, and the server's rate-limit
// headers still reach the app while its other headers do not.
func TestRequestConnections_RateLimitedOtherBodies(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, contentType, body string }{
		{name: "empty body", contentType: "", body: ""},
		{name: "JSON that is not JSON-RPC", contentType: "application/json", body: `{"error":"busy"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.Header().Set("RateLimit-Reset", "12")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("Set-Cookie", "limiter=1")
				w.Header().Set("Mcp-Session-Id", "session-1")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(upstream.Close)

			rec := mcpconnectionattemptstest.New(t)
			rr := serveRequest(t, recordingConnections(rec, "token"), upstream.URL, connectionInitialize)
			require.Equal(t, http.StatusOK, rr.Code)
			require.Equal(t, "12", rr.Header().Get("RateLimit-Reset"))
			require.Equal(t, "0", rr.Header().Get("X-RateLimit-Remaining"))
			require.Empty(t, rr.Header().Get("Set-Cookie"))
			require.Equal(t, "session-1", rr.Header().Get("Mcp-Session-Id"), "the session id reaches the app as before")
			require.Empty(t, rr.Header().Get("Retry-After"))
			var reply rateLimitedReply
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply), rr.Body.String())
			require.Equal(t, 1, *reply.ID)
			require.True(t, strings.HasPrefix(reply.Error.Message, "The server is rate limiting requests. Try again shortly."), reply.Error.Message)
			require.NotContains(t, reply.Error.Data, "upstream_reason")
			rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)
		})
	}
}

// A method the connection log does not record still gets the JSON-RPC error, with no reference.
func TestRequestConnections_RateLimitedUnrecordedMethod(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	upstream := methodUpstream(t, map[string]cannedAnswer{"resources/read": {status: http.StatusTooManyRequests, contentType: "text/plain", retryAfter: "7", body: rateLimitedText}})
	rr := serveRequest(t, recordingConnections(rec, "token"), upstream, connectionRead)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Equal(t, "7", rr.Header().Get("Retry-After"))
	var reply rateLimitedReply
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply), rr.Body.String())
	require.Equal(t, 3, *reply.ID)
	require.Equal(t, "The server is rate limiting requests. Try again in 7 seconds.", reply.Error.Message)
	rec.RequireNothing()
}
