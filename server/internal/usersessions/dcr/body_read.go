package dcr

import (
	"context"
	"errors"
	"net"
)

// ClientEndedBodyRead reports whether a registration request body read
// failed because the client stopped sending it, which records
// ReasonCanceled. Only a read that ran out of time is not: a request deadline
// or a server read timeout says nothing of the caller, and records
// ReasonInternal.
//
// Every other read failure is the client's. A server reading a request body
// sees errors only from the client's side of the connection: a reset or
// closed connection, a body that ended short of what was announced, malformed
// framing, or an HTTP/2 stream the client reset. The HTTP/2 server closes a
// reset stream's body with its own unexported error before it cancels the
// request context, so a list of known client errors cannot recognize every
// reset, while the timeouts are a closed set. An oversized body is refused
// before this is asked.
//
// err must be the body reader's own error, or the request context's error
// when the reader reported none. A JSON decoder's error must not be passed:
// the decoder reports a body that ended cleanly mid-value as
// io.ErrUnexpectedEOF, which would pass a deadline off as the client going
// away.
func ClientEndedBodyRead(ctx context.Context, err error) bool {
	if errors.Is(ctx.Err(), context.Canceled) {
		return true
	}
	// context.DeadlineExceeded and os.ErrDeadlineExceeded, which the HTTP/1
	// and HTTP/2 servers return for a read timeout, both report Timeout.
	timeout, ok := errors.AsType[net.Error](err)
	return !ok || !timeout.Timeout()
}
