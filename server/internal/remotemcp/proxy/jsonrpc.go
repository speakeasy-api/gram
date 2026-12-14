package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// jsonrpcIDsEqual compares two jsonrpc.ID values by their underlying
// representation. The ID type aliases an SDK-internal struct whose fields
// are unexported, so direct comparison isn't possible; we compare via the
// exposed Raw() value. The SDK's MakeID normalizes numeric IDs to int64
// regardless of source (decoded JSON or explicitly constructed), so types
// are stable across both sides of the comparison.
func jsonrpcIDsEqual(a, b jsonrpc.ID) bool {
	return reflect.DeepEqual(a.Raw(), b.Raw())
}

// readJSONRPCBody reads up to maxBytes from r, returning the raw body bytes
// and the decoded JSON-RPC message. Empty bodies return (nil, nil, nil) so
// callers can preserve status-only responses without invoking interceptors.
// Bodies exceeding maxBytes return [ErrBodyTooLarge].
func readJSONRPCBody(r io.Reader, maxBytes int64) ([]byte, jsonrpc.Message, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read body: %w", &upstreamReadError{err: err})
	}
	if int64(len(body)) > maxBytes {
		return nil, nil, ErrBodyTooLarge
	}
	if len(body) == 0 {
		return nil, nil, nil
	}
	msg, err := jsonrpc.DecodeMessage(body)
	if err != nil {
		// Return the raw body alongside the wrapped sentinel so the caller can
		// relay a non-JSON-RPC payload verbatim rather than failing the request.
		return body, nil, fmt.Errorf("%w: decode jsonrpc message: %w", ErrUndecodableJSONRPCBody, err)
	}
	return body, msg, nil
}

// notMCPAnswer reports whether an answer to a request owed a reply carries no
// MCP response: on a 2xx, an empty or undecodable body or a message that is not
// a response; on a 405, or a 404 to a request without a session, an empty or
// undecodable body. A JSON-RPC error with no id still comes from an MCP endpoint.
// body, msg and readErr are what [readJSONRPCBody] returned.
func notMCPAnswer(status int, sent http.Header, body []byte, msg jsonrpc.Message, readErr error) bool {
	if readErr != nil && !errors.Is(readErr, ErrUndecodableJSONRPCBody) {
		return false
	}
	success := status >= 200 && status < 300
	if msg != nil {
		_, response := msg.(*jsonrpc.Response)
		return success && !response
	}
	if _, ok := uncorrelatedJSONRPCError(body); ok {
		return false
	}
	switch {
	case success, status == http.StatusMethodNotAllowed:
		return true
	case status == http.StatusNotFound:
		return sent.Get(McpSessionIDHeader) == ""
	default:
		return false
	}
}

// uncorrelatedErrorMessage is a JSON-RPC 2.0 error response whose id is null or
// missing, which the SDK decoder rejects.
type uncorrelatedErrorMessage struct {
	// Version is the "jsonrpc" member, "2.0" for JSON-RPC 2.0.
	Version string `json:"jsonrpc"`

	// ID is the "id" member, null or absent here.
	ID json.RawMessage `json:"id"`

	// Method is the "method" member, absent from a response.
	Method json.RawMessage `json:"method"`

	// Error is the "error" member.
	Error *uncorrelatedErrorObject `json:"error"`
}

// uncorrelatedErrorObject is a JSON-RPC error object, with code and message required.
type uncorrelatedErrorObject struct {
	// Code is the "code" member, an integer.
	Code *int64 `json:"code"`

	// Message is the "message" member.
	Message *string `json:"message"`

	// Data is the optional "data" member.
	Data json.RawMessage `json:"data"`
}

// uncorrelatedJSONRPCError returns the error of body when it is a JSON-RPC error with a null or missing id.
func uncorrelatedJSONRPCError(body []byte) (*jsonrpc.Error, bool) {
	var msg uncorrelatedErrorMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, false
	}
	idNull := len(msg.ID) == 0 || string(msg.ID) == "null"
	if msg.Version != "2.0" || !idNull || len(msg.Method) != 0 || msg.Error == nil || msg.Error.Code == nil || msg.Error.Message == nil {
		return nil, false
	}
	return &jsonrpc.Error{Code: *msg.Error.Code, Message: *msg.Error.Message, Data: msg.Error.Data}, true
}
