package proxy

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// ResponseEditor edits the remote MCP server's response to the user's request
// before it is relayed, for methods whose answer Speakeasy extends: the
// initialize result that declares an extension Speakeasy serves in front of
// the upstream, or a listing Speakeasy adds its own entries to.
//
// It runs on the JSON path and on the response event of an SSE stream, for
// the response whose id matches the user's request only, after every typed
// response interceptor has accepted it. Server-initiated messages and
// notifications on the same stream are never edited.
type ResponseEditor interface {
	// EditResponse may replace the response's result through
	// [ResponseEdit.SetResult]. A non-nil error rejects the response the way
	// a response interceptor rejection does.
	EditResponse(ctx context.Context, edit *ResponseEdit) error

	// Name returns a stable identifier for this editor, used for tracing
	// span attributes and log correlation.
	Name() string
}

// ResponseEdit is the remote MCP server's response to one user request, with
// the request it answers.
type ResponseEdit struct {
	// Request is the user's request the response answers.
	Request *jsonrpc.Request

	msg  *RemoteMessage
	resp *jsonrpc.Response
}

// Result returns the response's result, or nil when the response is an error.
func (e *ResponseEdit) Result() json.RawMessage {
	if e.resp.Error != nil {
		return nil
	}
	return e.resp.Result
}

// ErrorCode returns the JSON-RPC error code of an error response, and false
// for a successful one.
func (e *ResponseEdit) ErrorCode() (int64, bool) {
	if e.resp.Error == nil {
		return 0, false
	}
	if wire, ok := errors.AsType[*jsonrpc.Error](e.resp.Error); ok {
		return wire.Code, true
	}
	return RejectCodeInternalError, true
}

// SetResult replaces the response with a successful one carrying result,
// clearing any error the remote server answered with. result must be a JSON
// object.
//
// Replacing an error also replaces a non-2xx HTTP status the remote server
// sent with it by 200 on the JSON path, so a client that checks the status
// first still reads the result.
func (e *ResponseEdit) SetResult(result json.RawMessage) {
	if e.resp.Error != nil {
		e.msg.recovered = true
	}
	e.resp.Result = result
	e.resp.Error = nil
	e.msg.dirty = true
}

// HTTPStatus returns the HTTP status the remote server answered with, or 0
// when it is unknown.
func (e *ResponseEdit) HTTPStatus() int {
	if e.msg.RemoteHTTPResponse == nil {
		return 0
	}
	return e.msg.RemoteHTTPResponse.StatusCode
}

// runResponseEditors runs every editor on msg when it is the response to
// rpcReq, returning the first rejection.
func (p *Proxy) runResponseEditors(ctx context.Context, rpcReq *jsonrpc.Request, msg *RemoteMessage) error {
	if rpcReq == nil || len(p.ResponseEditors) == 0 {
		return nil
	}
	resp, ok := msg.Message.(*jsonrpc.Response)
	if !ok || !jsonrpcIDsEqual(resp.ID, rpcReq.ID) {
		return nil
	}
	edit := &ResponseEdit{Request: rpcReq, msg: msg, resp: resp}
	for _, editor := range p.ResponseEditors {
		if err := editor.EditResponse(ctx, edit); err != nil {
			return p.wrapInterceptorRejection(ctx, "response_editor", editor.Name(), err)
		}
	}
	return nil
}
