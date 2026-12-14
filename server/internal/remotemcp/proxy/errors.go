package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/shutdowndrain"
)

// ErrBodyTooLarge is returned when a buffered JSON body (either the inbound
// user request or the upstream response) exceeds [Proxy.MaxBufferedBodyBytes]
// during parse. It signals a parse-time allocation guard trip, not a stream
// truncation — streamed responses are not subject to this cap.
var ErrBodyTooLarge = errors.New("body exceeded max size")

// ErrUndecodableJSONRPCBody is returned by [readJSONRPCBody] when the upstream
// returned a non-empty body on the buffered (non-SSE) path that does not decode
// as a single JSON-RPC message — e.g. a bare heartbeat scalar emitted by a
// non-spec-compliant remote. The proxy relays such bodies to the client
// verbatim instead of surfacing a 5xx, mirroring the SSE relay path which skips
// interception for events that fail to decode.
var ErrUndecodableJSONRPCBody = errors.New("upstream response is not a json-rpc message")

// ErrBatchRequest is returned by [UserRequest.ParseJSONRPCMessages] when the
// inbound POST body is a JSON array. MCP Streamable HTTP § Sending Messages to
// the Server disallows batched (array) request bodies in the current spec
// revision, so the proxy rejects them ahead of the JSON-RPC decoder to surface
// a clean envelope (JSON-RPC error code -32600, "batch requests are not
// supported") rather than a generic decode failure.
var ErrBatchRequest = errors.New("batch requests are not supported")

// ErrNotMCPResponse marks an answer from the MCP server that is not a usable MCP response to the request.
var ErrNotMCPResponse = errors.New("MCP server answered, but not with an MCP response")

// ErrUpstreamStreamClosed marks a response stream the MCP server closed before it replied.
var ErrUpstreamStreamClosed = errors.New("MCP server closed its response stream before responding")

// ErrUpstreamStreamIdle marks an answer the MCP server stopped sending before it replied.
var ErrUpstreamStreamIdle = errors.New("MCP server went idle before responding")

// ErrUpstreamAnswerBroken marks an answer that failed to read from the MCP server before it replied.
var ErrUpstreamAnswerBroken = errors.New("MCP server's answer broke off before responding")

// ErrRelayFailed marks an answer Speakeasy failed to relay for a reason of its own.
var ErrRelayFailed = errors.New("relaying the MCP server's answer failed")

// appWriteError is a failed write to the app, which says nothing about the server.
type appWriteError struct{ err error }

func (e *appWriteError) Error() string { return e.err.Error() }
func (e *appWriteError) Unwrap() error { return e.err }

// upstreamReadError is a failed read of the MCP server's answer.
type upstreamReadError struct{ err error }

func (e *upstreamReadError) Error() string { return e.err.Error() }
func (e *upstreamReadError) Unwrap() error { return e.err }

// answerFault is why a 2xx answer failed before its reply reached the app; nil when the app's side failed.
func answerFault(err error) error {
	if _, app := errors.AsType[*appWriteError](err); app {
		return nil
	}
	if _, read := errors.AsType[*upstreamReadError](err); read {
		// With the app still waiting and no shutdown, only the body-read timer cancels a read.
		if errors.Is(err, context.Canceled) {
			return fmt.Errorf("%w: %w", ErrUpstreamStreamIdle, err)
		}
		return fmt.Errorf("%w: %w", ErrUpstreamAnswerBroken, err)
	}
	if errors.Is(err, ErrBodyTooLarge) {
		return fmt.Errorf("%w: %w", ErrUpstreamAnswerBroken, err)
	}
	return fmt.Errorf("%w: %w", ErrRelayFailed, err)
}

// joinFault is cause marked with fault, or fault alone when there is no cause.
func joinFault(fault, cause error) error {
	if cause == nil {
		return fault
	}
	return fmt.Errorf("%w: %w", fault, cause)
}

// NotMCPResponseError is an answer that was not a usable MCP response, with its HTTP status.
type NotMCPResponseError struct {
	// StatusCode is the server's HTTP status.
	StatusCode int
}

func (e *NotMCPResponseError) Error() string {
	return fmt.Sprintf("%s: HTTP %d", ErrNotMCPResponse.Error(), e.StatusCode)
}

func (e *NotMCPResponseError) Unwrap() error {
	return ErrNotMCPResponse
}

// UpstreamAnswerError is an answer that failed the request as the server's fault: one that is not MCP, or a 429 or 5xx.
type UpstreamAnswerError struct {
	// StatusCode is the server's HTTP status.
	StatusCode int

	// Header is the server's response header.
	Header http.Header

	// Data is the answer's excerpt, from [nonJSONRPCUpstreamData].
	Data map[string]any

	// Cause is a [NotMCPResponseError] for an answer that is not MCP, nil for a 429 or 5xx.
	Cause error
}

func (e *UpstreamAnswerError) Error() string {
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return fmt.Sprintf("MCP server answered with HTTP %d", e.StatusCode)
}

func (e *UpstreamAnswerError) Unwrap() error {
	return e.Cause
}

// notMCPAnswerMessage is what the app is told when the server answered with something other than MCP.
const notMCPAnswerMessage = "The MCP server answered, but not with an MCP response."

// notMCPAnswerStatus is the HTTP status the app gets for such an answer: 200 for a
// 2xx, as for any JSON-RPC error, and the server's own error status otherwise.
func notMCPAnswerStatus(status int) int {
	if status >= 200 && status < 300 {
		return http.StatusOK
	}
	return status
}

// ErrUpstreamTimedOut marks a forwarded call the proxy's own phase timer gave up on. Its chain
// otherwise reads as context.Canceled.
var ErrUpstreamTimedOut = errors.New("upstream timed out")

// classifyForwardError maps a [http.Client.Do] failure into a typed proxy
// error. timedOut is true when the failure was caused by the proxy's own
// phase-1 timer firing (vs. a parent-context cancellation from the user
// disconnecting); both surface the same context.Canceled in the http
// error chain so the caller distinguishes via the timer's Stop() return.
func (p *Proxy) classifyForwardError(ctx context.Context, err error, timedOut bool) error {
	switch {
	case shutdowndrain.Interrupted(ctx):
		// The shutdown drain gave up on this call. The caller answers the
		// request itself, so this is not logged as a failure here.
		return fmt.Errorf("forward request: %w", shutdowndrain.ErrInterrupted)
	case timedOut:
		return oops.E(oops.CodeGatewayError, fmt.Errorf("%w: %w", ErrUpstreamTimedOut, err), "remote mcp server timed out").LogError(ctx, p.Logger)
	case errors.Is(err, context.DeadlineExceeded):
		// Backstop in case any transport-level deadline (e.g.
		// TLSHandshakeTimeout) fires before our phase timer.
		return oops.E(oops.CodeGatewayError, err, "remote mcp server timed out").LogError(ctx, p.Logger)
	case errors.Is(err, context.Canceled):
		return oops.E(oops.CodeBadRequest, err, "client cancelled request").LogError(ctx, p.Logger)
	default:
		if address := guardian.AddressFailureOf(err, p.Identity.TunneledMCPServerID != ""); address != guardian.AddressFine {
			return oops.E(oops.CodeGatewayError, err, "%s", address.EndUserMessage("This server", guardian.OwnAddress)).LogError(ctx, p.Logger)
		}
		return oops.E(oops.CodeGatewayError, err, "remote mcp server unreachable").LogError(ctx, p.Logger)
	}
}
