package transcriptbackfill

import (
	"context"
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

// sealTime is how long one chunk takes on a clock that only the chunk moves.
func sealTime(t *testing.T, ctx context.Context, transcripts timedTranscripts) time.Duration {
	t.Helper()
	started := time.Now()
	page, err := NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), nil, transcripts).Seal(ctx, Chunk{OrganizationID: "org", ProjectID: uuid.New(), After: uuid.Nil, Until: uuid.Nil, Limit: ChunkSize})
	require.NoError(t, err)
	require.Equal(t, transcripts.page, page)
	return time.Since(started)
}

func TestSealKeepsToTheSpeedLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		takes  time.Duration
		sealed int
		want   time.Duration
	}{
		{name: "a fast chunk waits", takes: 300 * time.Millisecond, sealed: ChunkSize, want: pace(ChunkSize)},
		{name: "a small chunk waits less", takes: 0, sealed: ChunkSize / 4, want: pace(ChunkSize / 4)},
		{name: "a slow chunk does not wait", takes: pace(ChunkSize) + 2*time.Second, sealed: ChunkSize, want: pace(ChunkSize) + 2*time.Second},
		{name: "a chunk that wrote nothing does not wait", takes: time.Millisecond, sealed: 0, want: time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				took := sealTime(t, t.Context(), timedTranscripts{takes: tc.takes, page: transcriptstore.BackfillPage{Passed: ChunkSize, Sealed: tc.sealed}})
				require.Equal(t, tc.want, took)
			})
		})
	}
}

func TestSealReportsACommittedChunkWhenTheWorkerStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		took := sealTime(t, ctx, timedTranscripts{page: transcriptstore.BackfillPage{Passed: ChunkSize, Sealed: ChunkSize}})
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
