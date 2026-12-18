package transcriptbackfill_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
)

// newSpeedLimit returns a speed limit in a Redis database of its own, since
// the key is global and the tests run in parallel.
func newSpeedLimit(t *testing.T, db int) *transcriptbackfill.SpeedLimit {
	t.Helper()
	client, err := infra.NewRedisClient(t, db)
	require.NoError(t, err)
	return transcriptbackfill.NewSpeedLimit(client)
}

func TestSpeedLimitIsTheDefaultUntilSet(t *testing.T) {
	t.Parallel()
	limit := newSpeedLimit(t, 1)

	got, err := limit.Get(t.Context())
	require.NoError(t, err)
	require.Equal(t, transcriptbackfill.DefaultMessagesPerSecond, got)

	require.NoError(t, limit.Set(t.Context(), 1200))
	got, err = limit.Get(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1200, got)
}

func TestSpeedLimitKeepsToItsRange(t *testing.T) {
	t.Parallel()
	limit := newSpeedLimit(t, 2)

	for _, outOfRange := range []int{0, transcriptbackfill.SlowestMessagesPerSecond - 1, transcriptbackfill.FastestMessagesPerSecond + 1} {
		require.ErrorIs(t, limit.Set(t.Context(), outOfRange), transcriptbackfill.ErrSpeedLimitOutOfRange)
	}
	got, err := limit.Get(t.Context())
	require.NoError(t, err)
	require.Equal(t, transcriptbackfill.DefaultMessagesPerSecond, got)

	for _, bound := range []int{transcriptbackfill.SlowestMessagesPerSecond, transcriptbackfill.FastestMessagesPerSecond} {
		require.NoError(t, limit.Set(t.Context(), bound))
		got, err := limit.Get(t.Context())
		require.NoError(t, err)
		require.Equal(t, bound, got)
	}
}
