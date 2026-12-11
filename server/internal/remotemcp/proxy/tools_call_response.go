package proxy

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/mcp/mcpversions"
)

// ToolsCallResponse is a "tools/call"-specific view over the remote message
// carrying the response. Instances are constructed by the proxy and passed
// to each [ToolsCallResponseInterceptor] after the generic
// [RemoteMessageInterceptor] chain has run.
type ToolsCallResponse struct {
	// Error is the JSON-RPC protocol error when upstream returned an error
	// response (e.g. "tool not found", "method not found"). Mutually
	// exclusive with Result.
	Error *jsonrpc.Error

	// RemoteMessage is the underlying remote message. Other interceptors in the
	// generic chain may have observed it already.
	RemoteMessage *RemoteMessage

	// Request is the tools/call request this response is replying to.
	// Available so interceptors can correlate input and output without
	// re-parsing.
	Request *ToolsCallRequest

	// Result is the decoded tools/call result when upstream returned a
	// JSON-RPC success response. Check Result.IsError to distinguish
	// tool-level failures (the tool ran and reported an error) from tool-
	// level successes. Mutually exclusive with Error — exactly one of Result
	// and Error is non-nil.
	Result *mcp.CallToolResult
}

// RefusedBeforeExecution reports whether the server refused the call because
// its mirrored request headers (Mcp-Name, Mcp-Param-*) did not match the
// body. MCP 2026-07-28 requires a server to check these headers before it runs
// the tool, and to answer a mismatch with HTTP 400 and JSON-RPC HeaderMismatch
// (-32020), so the tool did not run and the client is expected to retry with
// corrected headers. Every part is required: before 2026-07-28, -32020 is an
// implementation-defined server error that says nothing about whether the tool
// ran, and an answer to another request id is not this call's.
//
// Interceptors that meter executed calls skip such a refusal so that a refused
// attempt and its retry count as one call. Its error text is still the
// server's output, so interceptors that inspect content keep handling it.
func (r *ToolsCallResponse) RefusedBeforeExecution() bool {
	if r == nil || r.Error == nil || r.Error.Code != RejectCodeHeaderMismatch {
		return false
	}
	msg := r.RemoteMessage
	if msg == nil || msg.RemoteHTTPResponse == nil || msg.RemoteHTTPResponse.StatusCode != http.StatusBadRequest {
		return false
	}
	if msg.RemoteHTTPRequest == nil {
		return false
	}
	if version := msg.RemoteHTTPRequest.Header.Get(mcpversions.HTTPHeader); version == "" || version < mcpversions.Version20260728 {
		return false
	}
	response, ok := msg.Message.(*jsonrpc.Response)
	if !ok || r.Request == nil || r.Request.UserRequest == nil || len(r.Request.UserRequest.JSONRPCMessages) != 1 {
		return false
	}
	request, ok := r.Request.UserRequest.JSONRPCMessages[0].(*jsonrpc.Request)
	return ok && response.ID.Raw() == request.ID.Raw()
}

// toolsCallResponseFromRemoteMessage returns a ToolsCallResponse view over
// msg if msg carries a JSON-RPC response whose payload decodes cleanly as
// either a [mcp.CallToolResult] or a [jsonrpc.Error]. Anything else
// returns ok=false so the typed interceptor loop is skipped. Decoding
// failures do not abort the proxy; the response is relayed to the user
// unchanged.
//
// Used by both the buffered JSON path and the SSE-terminal path. In both
// cases msg.Message is already a *jsonrpc.Response decoded from the wire;
// the helper just re-decodes its payload as a tools/call shape.
func toolsCallResponseFromRemoteMessage(request *ToolsCallRequest, msg *RemoteMessage) (*ToolsCallResponse, bool) {
	if request == nil || msg == nil {
		return nil, false
	}
	rpcResp, ok := msg.Message.(*jsonrpc.Response)
	if !ok {
		return nil, false
	}

	resp := &ToolsCallResponse{
		Error:         nil,
		RemoteMessage: msg,
		Request:       request,
		Result:        nil,
	}

	if rpcResp.Error != nil {
		var wireErr *jsonrpc.Error
		if !errors.As(rpcResp.Error, &wireErr) {
			return nil, false
		}
		resp.Error = wireErr
		return resp, true
	}

	result := &mcp.CallToolResult{
		Content:           nil,
		IsError:           false,
		Meta:              nil,
		StructuredContent: nil,
		InputRequests:     nil,
		RequestState:      "",
	}
	if err := json.Unmarshal(rpcResp.Result, result); err != nil {
		return nil, false
	}
	resp.Result = result
	return resp, true
}
