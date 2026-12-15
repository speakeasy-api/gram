package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// LocalAnswerer answers a user request in place of the remote MCP server, for
// methods Speakeasy serves itself in front of the upstream, such as the
// skills linked to a proxied server.
//
// It runs once per single-message POST, after every request interceptor and
// policy check has passed and before the request is forwarded. A request it
// declines (answered false) is forwarded as usual.
type LocalAnswerer interface {
	// AnswerLocally returns the encoded JSON-RPC response to req and true
	// when it answers the request itself. The response must carry the
	// request's id. A non-nil error is rendered as a JSON-RPC error envelope,
	// exactly as an interceptor rejection is.
	AnswerLocally(ctx context.Context, req *jsonrpc.Request) (response json.RawMessage, answered bool, err error)

	// Name returns a stable identifier for this answerer, used for tracing
	// span attributes and log correlation.
	Name() string
}

// singleUserRPC returns the one JSON-RPC request a POST carries, or nil for a
// notification, a response, or a body that is not exactly one message.
func singleUserRPC(req *UserRequest) *jsonrpc.Request {
	if req == nil || len(req.JSONRPCMessages) != 1 {
		return nil
	}
	rpcReq, ok := req.JSONRPCMessages[0].(*jsonrpc.Request)
	if !ok || !rpcReq.ID.IsValid() {
		return nil
	}
	return rpcReq
}

// answerLocally runs the local answerers in order and reports whether one of
// them answered rpcReq. The first answerer to answer wins.
func (p *Proxy) answerLocally(ctx context.Context, rpcReq *jsonrpc.Request) (json.RawMessage, bool, error) {
	if rpcReq == nil {
		return nil, false, nil
	}
	for _, answerer := range p.LocalAnswerers {
		response, answered, err := answerer.AnswerLocally(ctx, rpcReq)
		if err != nil {
			return nil, false, p.wrapInterceptorRejection(ctx, "local_answer", answerer.Name(), err)
		}
		if answered {
			return response, true, nil
		}
	}
	return nil, false, nil
}

// writeLocalAnswer writes a locally answered JSON-RPC response as a plain JSON
// reply, the shape the Streamable HTTP transport allows for any request.
func writeLocalAnswer(w http.ResponseWriter, response json.RawMessage) (int64, error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	n, err := w.Write(response)
	if err != nil {
		return int64(n), fmt.Errorf("write local answer: %w", &appWriteError{err: err})
	}
	return int64(n), nil
}
