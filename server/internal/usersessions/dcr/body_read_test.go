package dcr_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

func TestClientEndedBodyRead(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		// ctxErr is the error the request context reports: nil while it is
		// live, context.Canceled or context.DeadlineExceeded once it is done.
		ctxErr error
		err    error
		want   bool
	}{
		{name: "request canceled", ctxErr: context.Canceled, err: context.Canceled, want: true},
		{name: "request canceled during a read timeout", ctxErr: context.Canceled, err: fmt.Errorf("%w", os.ErrDeadlineExceeded), want: true},
		{name: "body cut short", ctxErr: nil, err: io.ErrUnexpectedEOF, want: true},
		{name: "connection reset", ctxErr: nil, err: fmt.Errorf("read tcp: %w", syscall.ECONNRESET), want: true},
		{name: "broken pipe", ctxErr: nil, err: fmt.Errorf("read tcp: %w", syscall.EPIPE), want: true},
		{name: "connection closed", ctxErr: nil, err: fmt.Errorf("read tcp: %w", net.ErrClosed), want: true},
		{name: "body read after close", ctxErr: nil, err: http.ErrBodyReadAfterClose, want: true},
		{name: "http2 stream reset before cancellation", ctxErr: nil, err: errors.New("client disconnected"), want: true},
		{name: "request deadline exceeded", ctxErr: context.DeadlineExceeded, err: context.DeadlineExceeded, want: false},
		{name: "server read timeout", ctxErr: nil, err: fmt.Errorf("%w", os.ErrDeadlineExceeded), want: false},
		{name: "connection read timeout", ctxErr: nil, err: &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			switch {
			case errors.Is(tc.ctxErr, context.Canceled):
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			case errors.Is(tc.ctxErr, context.DeadlineExceeded):
				expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
				ctx = expired
			}

			require.Equal(t, tc.want, dcr.ClientEndedBodyRead(ctx, tc.err))
		})
	}
}
