package proxy_test

import (
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
)

func TestToolsCallResponseRefusedBeforeExecution(t *testing.T) {
	t.Parallel()

	headerMismatch := &jsonrpc.Error{Code: proxy.RejectCodeHeaderMismatch, Message: "header mismatch", Data: nil}
	invalidParams := &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid params", Data: nil}
	result := &mcp.CallToolResult{Content: nil, IsError: false, Meta: nil, StructuredContent: nil, InputRequests: nil, RequestState: ""}

	cases := []struct {
		name       string
		status     int
		version    string
		responseID int64
		err        *jsonrpc.Error
		result     *mcp.CallToolResult
		want       bool
	}{
		{name: "header mismatch with 400 on 2026-07-28", status: http.StatusBadRequest, version: mcpversions.Version20260728, responseID: 1, err: headerMismatch, result: nil, want: true},
		{name: "header mismatch with 200", status: http.StatusOK, version: mcpversions.Version20260728, responseID: 1, err: headerMismatch, result: nil, want: false},
		{name: "other error with 400", status: http.StatusBadRequest, version: mcpversions.Version20260728, responseID: 1, err: invalidParams, result: nil, want: false},
		{name: "header mismatch without an HTTP response", status: 0, version: mcpversions.Version20260728, responseID: 1, err: headerMismatch, result: nil, want: false},
		{name: "-32020 on an earlier revision", status: http.StatusBadRequest, version: "2025-11-25", responseID: 1, err: headerMismatch, result: nil, want: false},
		{name: "-32020 without a negotiated revision", status: http.StatusBadRequest, version: "", responseID: 1, err: headerMismatch, result: nil, want: false},
		{name: "header mismatch answering another request", status: http.StatusBadRequest, version: mcpversions.Version20260728, responseID: 2, err: headerMismatch, result: nil, want: false},
		{name: "result", status: http.StatusOK, version: mcpversions.Version20260728, responseID: 1, err: nil, result: result, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			call := refusalCandidate(t, tc.status, tc.version, tc.responseID, tc.err)
			call.Result = tc.result
			require.Equal(t, tc.want, call.RefusedBeforeExecution())
		})
	}
}

// refusalCandidate builds the response to tools/call request id 1, sent with
// the given MCP-Protocol-Version, that answered with status, error, and id.
func refusalCandidate(t *testing.T, status int, version string, responseID int64, rpcErr *jsonrpc.Error) *proxy.ToolsCallResponse {
	t.Helper()
	requestID, err := jsonrpc.MakeID(float64(1))
	require.NoError(t, err)
	answeredID, err := jsonrpc.MakeID(float64(responseID))
	require.NoError(t, err)

	remoteRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://member.test/mcp", http.NoBody)
	require.NoError(t, err)
	if version != "" {
		remoteRequest.Header.Set(mcpversions.HTTPHeader, version)
	}
	var remoteResponse *http.Response
	if status != 0 {
		remoteResponse = &http.Response{StatusCode: status}
	}
	return &proxy.ToolsCallResponse{
		Error: rpcErr,
		RemoteMessage: &proxy.RemoteMessage{
			UserHTTPRequest:    nil,
			RemoteHTTPRequest:  remoteRequest,
			RemoteHTTPResponse: remoteResponse,
			Message:            &jsonrpc.Response{ID: answeredID, Result: nil, Error: rpcErr},
		},
		Request: &proxy.ToolsCallRequest{
			UserRequest: &proxy.UserRequest{UserHTTPRequest: nil, JSONRPCMessages: []jsonrpc.Message{&jsonrpc.Request{ID: requestID, Method: "tools/call", Params: nil}}},
			Params:      nil,
		},
		Result: nil,
	}
}
