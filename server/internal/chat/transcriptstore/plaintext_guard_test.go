package transcriptstore

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func plaintextReadPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.DataPoint[int64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != meterPlaintextReads {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			return sum.DataPoints
		}
	}
	return nil
}

// A process without the store knows which projects keep transcripts: a read
// for one of them is reported, never served silently from plaintext.
func TestPlaintextGuardReportsListedProjectWithoutStore(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	id := uuid.New()
	f.add(t, id)
	other := uuid.New()
	shadowOnly := func(project uuid.UUID) *Transcripts { return NewReadOnlyTranscripts([]uuid.UUID{project}, nil) }
	encryptedOnly := func(project uuid.UUID) *Transcripts { return NewReadOnlyTranscripts(nil, []uuid.UUID{project}) }

	// No guard: a listed project's read fails rather than serve plaintext.
	_, err := shadowOnly(f.project).ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.ErrorIs(t, err, ErrPlaintextRead)

	// A project off the lists reads plaintext and reports nothing.
	messages, err := shadowOnly(other).ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, messages, 1)

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })

	// Strict (tests and local development): fails and counts.
	strict, err := shadowOnly(f.project).WithPlaintextGuard(testenv.NewLogger(t), provider, true)
	require.NoError(t, err)
	_, err = strict.ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.ErrorIs(t, err, ErrPlaintextRead)

	// Production, shadow mode: serves the plaintext row, counts and logs.
	lenient, err := shadowOnly(f.project).WithPlaintextGuard(testenv.NewLogger(t), provider, false)
	require.NoError(t, err)
	messages, err = lenient.ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, messages, 1)

	// Production, encrypted mode: the plaintext columns are empty, so the read
	// fails even when the guard is lenient.
	encrypted, err := encryptedOnly(f.project).WithPlaintextGuard(testenv.NewLogger(t), provider, false)
	require.NoError(t, err)
	_, err = encrypted.ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.ErrorIs(t, err, ErrPlaintextRead)

	points := plaintextReadPoints(t, reader)
	require.Len(t, points, 1)
	require.Equal(t, int64(3), points[0].Value)
	require.Equal(t, attribute.NewSet(
		attr.ProjectID(f.project.String()),
		attr.TranscriptShadowReader("ListLatestGenerationChatMessages"),
		attr.Outcome(outcomeUnopened),
	), points[0].Attributes)

	// An empty result reports nothing.
	_, err = strict.ListLatestGenerationChatMessages(ctx, f.db, f.project, uuid.New())
	require.NoError(t, err)

	// A write cannot seal without the store, so it is refused instead of
	// leaving the body in plaintext only.
	for _, transcripts := range []*Transcripts{shadowOnly(f.project), encryptedOnly(f.project)} {
		_, err = transcripts.InsertChatMessages(ctx, f.db, f.org, f.project, []chatrepo.CreateChatMessageParams{{ID: uuid.New(), ChatID: f.chat, Role: "user", ProjectID: f.project, Content: "example"}})
		require.ErrorIs(t, err, ErrInvalid)
	}
}
