package transcriptbackfill

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// timedTranscripts seals every page in the time it is given.
type timedTranscripts struct {
	Transcripts
	takes time.Duration
	page  transcriptstore.BackfillPage
}

func (t timedTranscripts) Backfill(context.Context, string, uuid.UUID, uuid.UUID, uuid.UUID, int32) (transcriptstore.BackfillPage, error) {
	<-time.After(t.takes)
	return t.page, nil
}

// fullChunk seals a full chunk at once.
var fullChunk = timedTranscripts{page: transcriptstore.BackfillPage{Passed: ChunkSize, Sealed: ChunkSize}}

// settableSpeedLimit is a speed limit the test changes while chunks run.
// While it is down, it cannot be read.
type settableSpeedLimit struct {
	limit atomic.Int64
	down  atomic.Bool
}

func newSettableSpeedLimit(limit int) *settableSpeedLimit {
	s := &settableSpeedLimit{}
	s.limit.Store(int64(limit))
	return s
}

func (s *settableSpeedLimit) Get(context.Context) (int, error) {
	if s.down.Load() {
		return 0, errors.New("redis is down")
	}
	return int(s.limit.Load()), nil
}

// hungSpeedLimit is a speed limit whose reads never answer.
type hungSpeedLimit struct{}

func (hungSpeedLimit) Get(ctx context.Context) (int, error) {
	<-ctx.Done()
	return 0, fmt.Errorf("read speed limit: %w", ctx.Err())
}

func newTestSealer(t *testing.T, transcripts timedTranscripts, speedLimit SpeedLimitReader) *Sealer {
	t.Helper()
	return NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), nil, transcripts, speedLimit)
}

// seal seals one chunk and reports how long it took, on a clock that only the
// chunk moves.
func seal(ctx context.Context, sealer *Sealer) (transcriptstore.BackfillPage, time.Duration, error) {
	started := time.Now()
	page, err := sealer.Seal(ctx, Chunk{OrganizationID: "org", ProjectID: uuid.New(), After: uuid.Nil, Until: uuid.Nil, Limit: ChunkSize})
	return page, time.Since(started), err
}

// sealTime is how long one chunk takes.
func sealTime(t *testing.T, ctx context.Context, sealer *Sealer) time.Duration {
	t.Helper()
	page, took, err := seal(ctx, sealer)
	require.NoError(t, err)
	transcripts, ok := sealer.transcripts.(timedTranscripts)
	require.True(t, ok)
	require.Equal(t, transcripts.page, page)
	return took
}

func TestSealKeepsToTheSpeedLimit(t *testing.T) {
	t.Parallel()
	const limit = 500
	for _, tc := range []struct {
		name   string
		takes  time.Duration
		sealed int
		want   time.Duration
	}{
		{name: "a fast chunk waits", takes: 300 * time.Millisecond, sealed: ChunkSize, want: pace(ChunkSize, limit)},
		{name: "a small chunk waits less", takes: 0, sealed: ChunkSize / 4, want: pace(ChunkSize/4, limit)},
		{name: "a slow chunk does not wait", takes: pace(ChunkSize, limit) + 2*time.Second, sealed: ChunkSize, want: pace(ChunkSize, limit) + 2*time.Second},
		{name: "a chunk that wrote nothing does not wait", takes: time.Millisecond, sealed: 0, want: time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				sealer := newTestSealer(t, timedTranscripts{takes: tc.takes, page: transcriptstore.BackfillPage{Passed: ChunkSize, Sealed: tc.sealed}}, FixedSpeedLimit(limit))
				require.Equal(t, tc.want, sealTime(t, t.Context(), sealer))
			})
		})
	}
}

func TestPaceSpreadsTheSpeedLimitOverTheChunksAtOnce(t *testing.T) {
	t.Parallel()
	// Concurrency chunks of ChunkSize at 1,000 a second together seal
	// Concurrency*ChunkSize messages in Concurrency seconds.
	require.Equal(t, Concurrency*time.Second, pace(ChunkSize, 1000))
	require.Equal(t, 2*pace(ChunkSize, 1000), pace(ChunkSize, 500))
}

func TestSealUsesTheDefaultSpeedLimitBeforeItReadsOne(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		limit := newSettableSpeedLimit(1000)
		limit.down.Store(true)
		require.Equal(t, pace(ChunkSize, DefaultMessagesPerSecond), sealTime(t, t.Context(), newTestSealer(t, fullChunk, limit)))
	})
}

func TestSealKeepsTheLastSpeedLimitItReadWhenItCannotReadIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		limit := newSettableSpeedLimit(100)
		sealer := newTestSealer(t, fullChunk, limit)
		require.Equal(t, pace(ChunkSize, 100), sealTime(t, t.Context(), sealer))

		limit.down.Store(true)
		require.Equal(t, pace(ChunkSize, 100), sealTime(t, t.Context(), sealer))
	})
}

// A worker that cannot read the limit may have missed a slowdown, so a raised
// limit it read before falls back to the default.
func TestSealCapsTheLastSpeedLimitAtTheDefaultWhenItCannotReadIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		limit := newSettableSpeedLimit(FastestMessagesPerSecond)
		sealer := newTestSealer(t, fullChunk, limit)
		require.Equal(t, pace(ChunkSize, FastestMessagesPerSecond), sealTime(t, t.Context(), sealer))

		limit.down.Store(true)
		require.Equal(t, pace(ChunkSize, DefaultMessagesPerSecond), sealTime(t, t.Context(), sealer))
	})
}

// A read that hangs gives up after speedLimitReadTimeout, so it costs the
// committed chunk seconds of its activity's time, not all of it.
func TestSealGivesUpOnASpeedLimitThatHangs(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		took := sealTime(t, t.Context(), newTestSealer(t, fullChunk, hungSpeedLimit{}))
		// The read after the last wait still runs into the timeout.
		require.Equal(t, pace(ChunkSize, DefaultMessagesPerSecond)+speedLimitReadTimeout, took)
	})
}

func TestSealReadsTheSpeedLimitForEveryChunk(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		limit := newSettableSpeedLimit(200)
		sealer := newTestSealer(t, fullChunk, limit)
		require.Equal(t, pace(ChunkSize, 200), sealTime(t, t.Context(), sealer))
		limit.limit.Store(2000)
		require.Equal(t, pace(ChunkSize, 2000), sealTime(t, t.Context(), sealer))
	})
}

// A change saved while a chunk waits applies to that chunk within
// speedLimitRecheck.
func TestSealReadsTheSpeedLimitAgainWhileItWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		from, to int
		want     time.Duration
	}{
		{name: "a slowdown lengthens the wait", from: 500, to: 100, want: pace(ChunkSize, 100)},
		{name: "a speed-up ends the wait at the next read", from: 100, to: 1000, want: speedLimitRecheck},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				limit := newSettableSpeedLimit(tc.from)
				sealer := newTestSealer(t, fullChunk, limit)
				type result struct {
					took time.Duration
					err  error
				}
				done := make(chan result, 1)
				go func() {
					_, took, err := seal(t.Context(), sealer)
					done <- result{took: took, err: err}
				}()

				<-time.After(time.Second)
				limit.limit.Store(int64(tc.to))
				got := <-done
				require.NoError(t, got.err)
				require.Equal(t, tc.want, got.took)
			})
		})
	}
}

func TestSealReportsACommittedChunkWhenTheWorkerStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		took := sealTime(t, ctx, newTestSealer(t, fullChunk, FixedSpeedLimit(DefaultMessagesPerSecond)))
		require.Equal(t, time.Second, took)
	})
}

func TestAFailureHalvesTheChunkAndASuccessDoublesIt(t *testing.T) {
	t.Parallel()
	slice := &Slice{Left: 100 * ChunkSize}
	state := NewState([]string{"org"}, "")
	state.ApplyPlan(Plan{Organizations: []Organization{{ID: "org"}}, Slices: []*Slice{slice}})
	require.EqualValues(t, ChunkSize, slice.Limit())

	for _, want := range []int32{500, 250, 125, 62, 31, 15, 7, 3, 1, 1, 1} {
		state.Halve(slice)
		require.Equal(t, want, slice.Limit())
	}
	for _, want := range []int32{3, 7, 15, 31, 62, 125, 250, 500, ChunkSize, ChunkSize} {
		state.Advance(slice, transcriptstore.BackfillPage{Passed: 1, More: true}, time.Time{})
		require.Equal(t, want, slice.Limit())
	}
}
