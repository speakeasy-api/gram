package chat_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	telemetryv1 "github.com/speakeasy-api/gram/infra/gen/gram/telemetry/v1"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/metering"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// externalTranscript builds count imported messages for chatID, oldest first.
func externalTranscript(chatID, projectID uuid.UUID, count int) []chat.ExternalMessageWrite {
	base := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	writes := make([]chat.ExternalMessageWrite, count)
	for i := range writes {
		writes[i] = chat.ExternalMessageWrite{
			Params: repo.CreateExternalChatMessageParams{
				ID: uuid.New(), ChatID: chatID, ProjectID: projectID, Role: "user",
				Content:           fmt.Sprintf("message %d", i),
				ExternalMessageID: conv.ToPGText(fmt.Sprintf("transcript-message-%03d", i)),
				CreatedAt:         conv.ToPGTimestamptz(base.Add(time.Duration(i) * time.Second)),
			},
			BillingUserID:  "billing-user",
			WorkloadSource: metering.WorkloadSourceHook,
			Provider:       "anthropic",
		}
	}
	return writes
}

func sessionObservations(t *testing.T, ti *chatTestInstance) []*telemetryv1.SessionObserved {
	t.Helper()
	rows, err := testrepo.New(ti.conn).ListPublishOutboxRows(t.Context())
	require.NoError(t, err)
	var observations []*telemetryv1.SessionObserved
	for _, row := range rows {
		if row.Topic != string(proto.MessageName(&telemetryv1.SessionObserved{})) {
			continue
		}
		observation := &telemetryv1.SessionObserved{}
		require.NoError(t, proto.Unmarshal(row.Message, observation))
		observations = append(observations, observation)
	}
	return observations
}

func TestChatMessageWriterWritesLongExternalTranscriptAcrossChunks(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	chatID := seedChat(t, ctx, ti, "u", "", "long imported transcript")
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, ti.assets)
	t.Cleanup(func() { _ = shutdown(context.WithoutCancel(t.Context())) })

	// 250 messages span three chunks; the first 120 are already stored, so the
	// second write starts mid-chunk with a run of conflicts.
	writes := externalTranscript(chatID, ti.projectID, 250)
	assetURL, err := writer.WriteContentPartAsset(ctx, ti.projectID, chatID, []byte("attached content"))
	require.NoError(t, err)
	attached := make(map[uuid.UUID][]repo.CreateChatContentPartParams)
	for _, index := range []int{0, 150, 249} {
		parent := writes[index].Params.ID
		attached[parent] = []repo.CreateChatContentPartParams{{
			ChatID: chatID, ProjectID: ti.projectID, ParentChatMessageID: uuid.NullUUID{UUID: parent, Valid: true},
			ContentAssetUrl: assetURL, Kind: "text", ExternalID: conv.ToPGText(fmt.Sprintf("part-%d", index)),
			Metadata: []byte(`{}`), CreatedAt: writes[index].Params.CreatedAt,
		}}
	}

	written, err := writer.WriteExternalWithContentParts(ctx, ti.projectID, writes[:120], attached)
	require.NoError(t, err)
	require.Equal(t, int64(120), written)

	written, err = writer.WriteExternalWithContentParts(ctx, ti.projectID, writes, attached)
	require.NoError(t, err)
	require.Equal(t, int64(130), written)

	written, err = writer.WriteExternalWithContentParts(ctx, ti.projectID, writes, attached)
	require.NoError(t, err)
	require.Zero(t, written)

	stored := listAllMessages(t, ctx, ti.conn, chatID, ti.projectID)
	require.Len(t, stored, 250)
	for i, message := range stored {
		require.Equal(t, writes[i].Params.ID, message.ID)
		require.Equal(t, fmt.Sprintf("transcript-message-%03d", i), message.ExternalMessageID.String)
	}
	parts, err := repo.New(ti.conn).ListChatContentPartsByChatID(ctx, repo.ListChatContentPartsByChatIDParams{
		ChatID: chatID, ProjectID: ti.projectID,
		ParentChatMessageIds: []uuid.UUID{writes[0].Params.ID, writes[150].Params.ID, writes[249].Params.ID},
	})
	require.NoError(t, err)
	require.Len(t, parts, 3)

	// Every stored message is metered, observed, and published exactly once.
	require.Len(t, meterMessages(t, ti), 250)
	observed := make(map[string]struct{})
	for _, observation := range sessionObservations(t, ti) {
		observed[observation.GetMessageId()] = struct{}{}
	}
	require.Len(t, observed, 250)
	published := make(map[string]struct{})
	events := conversationMessages(t, ti)
	for _, event := range events {
		published[event.GetMessageId()] = struct{}{}
	}
	require.Len(t, events, 250)
	require.Len(t, published, 250)
}

func TestChatMessageWriterKeepsCommittedExternalChunksWhenALaterChunkFails(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	chatID := seedChat(t, ctx, ti, "u", "", "partially imported transcript")
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, ti.assets)
	t.Cleanup(func() { _ = shutdown(context.WithoutCancel(t.Context())) })

	writes := externalTranscript(chatID, ti.projectID, 150)
	// A part naming the wrong parent fails the second chunk.
	broken := writes[120].Params.ID
	attached := map[uuid.UUID][]repo.CreateChatContentPartParams{broken: {{
		ChatID: chatID, ProjectID: ti.projectID, ParentChatMessageID: uuid.NullUUID{UUID: uuid.New(), Valid: true},
		ContentAssetUrl: "blob://unused", Kind: "text", Metadata: []byte(`{}`), CreatedAt: writes[120].Params.CreatedAt,
	}}}

	written, err := writer.WriteExternalWithContentParts(ctx, ti.projectID, writes, attached)
	require.ErrorContains(t, err, "external content part does not match its parent message")
	require.Equal(t, int64(100), written)

	// The stored prefix is contiguous, so a redelivery resumes after it.
	stored := listAllMessages(t, ctx, ti.conn, chatID, ti.projectID)
	require.Len(t, stored, 100)
	require.Equal(t, writes[99].Params.ID, stored[99].ID)
	require.Len(t, meterMessages(t, ti), 100)
	require.Len(t, conversationMessages(t, ti), 100)
	require.Len(t, sessionObservations(t, ti), 100)
}

func TestChatMessageWriterSerializesOverlappingExternalChunksForAChat(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, ti.assets)
	t.Cleanup(func() { _ = shutdown(context.WithoutCancel(t.Context())) })

	// Opposite-order chunks that share unseen external ids would each hold one
	// unique-index entry while waiting on the other. Repeat to make the
	// interleaving that deadlocks without serialization likely.
	const attempts = 25
	for attempt := range attempts {
		chatID := seedChat(t, ctx, ti, "u", "", fmt.Sprintf("overlapping imports %d", attempt))
		forward := externalTranscript(chatID, ti.projectID, 2)
		backward := externalTranscript(chatID, ti.projectID, 2)
		slices.Reverse(backward)

		var (
			wg      sync.WaitGroup
			start   = make(chan struct{})
			written [2]int64
			errs    [2]error
		)
		for i, writes := range [][]chat.ExternalMessageWrite{forward, backward} {
			wg.Go(func() {
				<-start
				written[i], errs[i] = writer.WriteExternal(ctx, ti.projectID, writes)
			})
		}
		close(start)
		wg.Wait()

		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		require.Equal(t, int64(2), written[0]+written[1])
		require.Len(t, listAllMessages(t, ctx, ti.conn, chatID, ti.projectID), 2)
	}
}
