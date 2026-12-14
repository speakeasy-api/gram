package proxy

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAnswerFault(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"app write":         {err: fmt.Errorf("relay: %w", &appWriteError{err: errors.New("broken pipe")}), want: nil},
		"upstream read":     {err: fmt.Errorf("read body: %w", &upstreamReadError{err: errors.New("connection reset")}), want: ErrUpstreamAnswerBroken},
		"body read timeout": {err: fmt.Errorf("read body: %w", &upstreamReadError{err: context.Canceled}), want: ErrUpstreamStreamIdle},
		"answer too large":  {err: fmt.Errorf("read body: %w", ErrBodyTooLarge), want: ErrUpstreamAnswerBroken},
		"own failure":       {err: errors.New("encode event"), want: ErrRelayFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := answerFault(tc.err)
			if tc.want == nil {
				require.NoError(t, got)
				return
			}
			require.ErrorIs(t, got, tc.want)
			require.ErrorIs(t, got, tc.err)
		})
	}
}

func TestStreamEndFault_SlowAppIsNotIdle(t *testing.T) {
	t.Parallel()

	end := StreamEnding{Owed: true, Relayed: false, Resumable: false, SlowApp: false, Err: &appWriteError{err: errors.New("write timeout")}}
	require.NoError(t, StreamEndFault(StreamEndIdleTimeout, end))
	end.Err = nil
	require.ErrorIs(t, StreamEndFault(StreamEndIdleTimeout, end), ErrUpstreamStreamIdle)

	// An idle deadline that straddled a write to the app is not the provider's.
	now := time.Now()
	relay := &sseRelay{bytes: 0, responseRelayed: atomic.Bool{}, resumable: false, method: "", served: false, age: streamAge{}, waitingSince: now.Add(-time.Second)}
	require.True(t, relay.waitedOnUpstream(now, time.Second), "waiting on the upstream for the whole bound")
	relay.waitingSince = now.Add(-400 * time.Millisecond)
	require.False(t, relay.waitedOnUpstream(now, time.Second), "a write finished partway through the window")
	relay.waitingSince = now
	require.False(t, relay.waitedOnUpstream(now, time.Second), "a write was in progress when the deadline passed")
	relay.waitingSince = time.Time{}
	require.True(t, relay.waitedOnUpstream(now, time.Second))
	end.SlowApp = true
	require.NoError(t, StreamEndFault(StreamEndIdleTimeout, end))
}
