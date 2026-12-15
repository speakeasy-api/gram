package remotemcp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/mcpconnectionattemptstest"
)

// answeringUpstream is an upstream that answers every POST with status, contentType and body.
func answeringUpstream(t *testing.T, status int, contentType, body string) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

const webPage = "<!doctype html><html><body><h1>Welcome</h1></body></html>"

// notMCPAnswers are answers an MCP server never gives to a request, each with the status the app gets.
var notMCPAnswers = []struct {
	name        string
	status      int
	contentType string
	body        string
	appStatus   int
}{
	{name: "web page", status: http.StatusOK, contentType: "text/html", body: webPage, appStatus: http.StatusOK},
	{name: "empty body", status: http.StatusOK, contentType: "application/json", body: "", appStatus: http.StatusOK},
	{name: "wrong content type", status: http.StatusOK, contentType: "application/xml", body: "<ok/>", appStatus: http.StatusOK},
	{name: "malformed JSON", status: http.StatusOK, contentType: "application/json", body: `{"jsonrpc":"2.0","id":1,"result":`, appStatus: http.StatusOK},
	{name: "JSON that is not JSON-RPC", status: http.StatusOK, contentType: "application/json", body: `{"status":"ok"}`, appStatus: http.StatusOK},
	{name: "405 web page", status: http.StatusMethodNotAllowed, contentType: "text/html", body: webPage, appStatus: http.StatusMethodNotAllowed},
	{name: "404 web page", status: http.StatusNotFound, contentType: "text/html", body: webPage, appStatus: http.StatusNotFound},
}

var answeredMethods = []struct{ name, body, label string }{
	{name: "initialize", body: connectionInitialize, label: "initialize"},
	{name: "tools/list", body: connectionToolsList, label: "tools_list"},
	{name: "tools/call", body: connectionToolsCall, label: ""},
}

// A server that answers with something other than MCP is the server's fault on every
// method, and the app gets a plain error with the row's reference instead of the answer.
func TestRequestConnections_NotMCPAnswer(t *testing.T) {
	t.Parallel()

	for _, answer := range notMCPAnswers {
		for _, method := range answeredMethods {
			t.Run(answer.name+" on "+method.name, func(t *testing.T) {
				t.Parallel()

				rec := mcpconnectionattemptstest.New(t)
				rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, answer.status, answer.contentType, answer.body), method.body)

				row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeNotMCPResponse)
				require.Len(t, rec.Rows(), 1)
				require.Equal(t, string(mcpconnectionattempts.WhoAdmin), row.WhoFixes)
				require.Equal(t, method.label, row.SubReason)
				require.Equal(t, "provider.example.com", row.ProviderHost)
				require.Equal(t, answer.appStatus, rr.Code)
				message := appErrorMessage(t, rr.Body.String())
				require.Contains(t, message, "not with an MCP response")
				require.Contains(t, message, contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String(), "the app gets the row's reference")
				require.NotContains(t, message, "Welcome", "the app is not handed the page as the answer")
				require.Equal(t, "1", rr.Header().Get(constants.HeaderProxiedResponse), "the status is the server's")
			})
		}
	}
}

// appErrorMessage is the JSON-RPC error message the app got.
func appErrorMessage(t *testing.T, body string) string {
	t.Helper()

	for line := range strings.Lines(body) {
		line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		var reply struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(line), &reply) == nil && reply.Error != nil {
			return reply.Error.Message
		}
	}
	require.FailNow(t, "no JSON-RPC error in the app's answer", body)
	return ""
}

// A stream the server closes before its reply is the server's error, not a wrong address.
func TestRequestConnections_StreamClosedBeforeReply(t *testing.T) {
	t.Parallel()

	for _, method := range answeredMethods {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			upstream := answeringUpstream(t, http.StatusOK, "text/event-stream", `data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":1,"progress":1}}`+"\n\n")
			rr := serveRequest(t, recordingConnections(rec, "token"), upstream, method.body)

			row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderServerError)
			require.Len(t, rec.Rows(), 1)
			require.Equal(t, string(mcpconnectionattempts.WhoProvider), row.WhoFixes)
			require.Equal(t, method.label, row.SubReason)
			message := appErrorMessage(t, rr.Body.String())
			require.Contains(t, message, "closed its response stream before responding")
			require.Contains(t, message, contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String())
		})
	}
}

// A healthy answer, in JSON or a stream, writes no failure row, and neither does a JSON-RPC
// answer sent with an unusual content type, which the app can still read.
func TestRequestConnections_HealthyAnswersRecordNothing(t *testing.T) {
	t.Parallel()

	reply := func(id string) string {
		return `{"jsonrpc":"2.0","id":` + id + `,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"upstream","version":"1.0.0"},"tools":[],"content":[]}}`
	}
	for _, method := range answeredMethods {
		id := map[string]string{"initialize": "1", "tools/list": "2", "tools/call": "7"}[method.name]
		for _, answer := range []struct{ name, contentType, body string }{
			{name: "JSON", contentType: "application/json", body: reply(id)},
			{name: "stream", contentType: "text/event-stream", body: "data: " + reply(id) + "\n\n"},
			{name: "JSON-RPC as text", contentType: "text/plain", body: reply(id)},
		} {
			t.Run(answer.name+" on "+method.name, func(t *testing.T) {
				t.Parallel()

				rec := mcpconnectionattemptstest.New(t)
				rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusOK, answer.contentType, answer.body), method.body)
				require.Equal(t, http.StatusOK, rr.Code)
				require.NotContains(t, rr.Body.String(), "not with an MCP response")
				rec.RequireNothing()
			})
		}
	}
}

// A 429 or 5xx is read on every method as on a tool call: the provider fixes it, and the
// app still gets the server's status, except a 429 it could not read.
func TestRequestConnections_ErrorStatusOnEveryMethod(t *testing.T) {
	t.Parallel()

	for _, status := range []struct {
		code int
		want mcpconnectionattempts.Code
	}{
		{code: http.StatusTooManyRequests, want: mcpconnectionattempts.CodeProviderRateLimited},
		{code: http.StatusInternalServerError, want: mcpconnectionattempts.CodeProviderServerError},
		{code: http.StatusBadGateway, want: mcpconnectionattempts.CodeProviderServerError},
		{code: http.StatusServiceUnavailable, want: mcpconnectionattempts.CodeProviderServerError},
		{code: http.StatusGatewayTimeout, want: mcpconnectionattempts.CodeProviderServerError},
	} {
		for _, method := range answeredMethods {
			t.Run(http.StatusText(status.code)+" on "+method.name, func(t *testing.T) {
				t.Parallel()

				rec := mcpconnectionattemptstest.New(t)
				rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, status.code, "text/html", webPage), method.body)
				appStatus := status.code
				if status.code == http.StatusTooManyRequests {
					// A 429 the app cannot read is answered as a JSON-RPC error on a 200.
					appStatus = http.StatusOK
				}
				require.Equal(t, appStatus, rr.Code, "the app gets the server's status")

				row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, status.want)
				require.Len(t, rec.Rows(), 1)
				require.Equal(t, string(mcpconnectionattempts.WhoProvider), row.WhoFixes)
				require.Equal(t, method.label, row.SubReason)
			})
		}
	}
}

// A 401 still reaches the app unchanged and is recorded as a rejected credential, even with a page for a body.
func TestRequestConnections_RejectedCredentialWithAPageIsUnchanged(t *testing.T) {
	t.Parallel()

	for _, method := range answeredMethods {
		t.Run(method.name, func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusUnauthorized, "text/html", webPage), method.body)
			require.Equal(t, http.StatusUnauthorized, rr.Code)
			require.Contains(t, rr.Body.String(), "<h1>", "the challenge is relayed as before")
			rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected)
			require.Len(t, rec.Rows(), 1)
		})
	}
}

// A notification is owed no reply, so an empty or odd answer to it is not judged.
func TestRequestConnections_NotificationAnswerIsNotJudged(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusOK, "text/html", webPage), connectionNotice)
	rec.RequireNothing()
}

// An error status keeps its own reason when it comes as an empty stream.
func TestRequestConnections_EmptyStreamWithErrorStatus(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusTooManyRequests, "text/event-stream", ""), connectionToolsList)
	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)
	require.Len(t, rec.Rows(), 1)
}

// A 405 that is not MCP keeps the server's Allow header.
func TestRequestConnections_NotMCPMethodNotAllowedKeepsAllow(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Allow", "GET")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = io.WriteString(w, webPage)
	}))
	t.Cleanup(upstream.Close)

	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequest(t, recordingConnections(rec, "token"), upstream.URL, connectionInitialize)
	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeNotMCPResponse)
	require.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	require.Equal(t, "GET", rr.Header().Get("Allow"))
}

// A request or notification sent as the whole answer to a request is no reply to it.
func TestRequestConnections_MessageThatIsNoReplyIsNotMCP(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusOK, "application/json", `{"jsonrpc":"2.0","method":"notifications/initialized"}`), connectionInitialize)

	row := rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeNotMCPResponse)
	require.Len(t, rec.Rows(), 1)
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, appErrorMessage(t, rr.Body.String()), contextvalues.ConnectionReferenceMarker[1:]+row.AttemptID.String())
}

// A JSON-RPC error with a null id comes from an MCP endpoint, so it is not judged.
func TestRequestConnections_UncorrelatedJSONRPCErrorIsMCP(t *testing.T) {
	t.Parallel()

	const body = `{"jsonrpc":"2.0","error":{"code":-32000,"message":"Method not allowed."},"id":null}`
	for _, status := range []int{http.StatusOK, http.StatusMethodNotAllowed, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()

			rec := mcpconnectionattemptstest.New(t)
			rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, status, "application/json", body), connectionInitialize)
			rec.RequireNothing()
			require.Equal(t, status, rr.Code)
		})
	}
}

// A null-id reply whose error is not a JSON-RPC error object is not MCP.
func TestRequestConnections_NullIDWithoutErrorObjectIsNotMCP(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusMethodNotAllowed, "application/json", `{"jsonrpc":"2.0","id":null,"error":"Method not allowed"}`), connectionInitialize)

	rec.RequireEnded(mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeNotMCPResponse)
	require.Contains(t, appErrorMessage(t, rr.Body.String()), "not with an MCP response")
}

// A null-id JSON-RPC error on a 2xx reaches the app with the server's code and message, under the app's id.
func TestRequestConnections_NullIDErrorKeepsServerError(t *testing.T) {
	t.Parallel()

	rec := mcpconnectionattemptstest.New(t)
	rr := serveRequest(t, recordingConnections(rec, "token"), answeringUpstream(t, http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"Parse error"}}`), connectionInitialize)

	rec.RequireNothing()
	require.Equal(t, http.StatusOK, rr.Code)
	var reply struct {
		ID    json.RawMessage `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &reply))
	require.JSONEq(t, "1", string(reply.ID))
	require.Equal(t, -32700, reply.Error.Code)
	require.Contains(t, reply.Error.Message, "Parse error")
	require.NotContains(t, reply.Error.Message, "not with an MCP response")
}
