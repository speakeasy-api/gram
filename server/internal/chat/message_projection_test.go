package chat_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// A Kit update can name a message that was never emitted. Build skips it, so
// it needs no transcript key and must still succeed when the key will not
// load. A stored row or a write still fails on the key.
func TestProjectMessage_SkipsAbsentMessageWithoutKey(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	keys := orgencryptiontest.New(t, ti.conn)
	require.NoError(t, keys.Provisioner.EnsureUseCase(t.Context(), ti.orgID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor()))
	store, err := transcriptstore.New(ti.conn, keys.Service, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, nil)
	t.Cleanup(func() { require.NoError(t, shutdown(context.Background())) })
	writer.WithTranscripts(transcriptstoretest.Shadow(t, ti.conn, store, ti.projectID))

	chatID := uuid.New()
	_, err = chatrepo.New(ti.conn).UpsertChat(t.Context(), chatrepo.UpsertChatParams{ID: chatID, ProjectID: ti.projectID, OrganizationID: ti.orgID})
	require.NoError(t, err)
	kitMessage := func(id uuid.UUID) chat.MessageWrite {
		return chat.MessageWrite{Params: chatrepo.CreateChatMessageParams{ID: id, ChatID: chatID, ProjectID: ti.projectID, Role: "assistant", Content: "EXAMPLE kit body", Source: conv.ToPGText("kit")}}
	}
	guard := func(context.Context, pgx.Tx) error { return nil }

	storedID := uuid.New()
	changed, err := writer.ProjectMessage(t.Context(), ti.projectID, storedID, guard, func(*chatrepo.ChatMessage) (chat.MessageWrite, bool, error) {
		return kitMessage(storedID), true, nil
	})
	require.NoError(t, err)
	require.True(t, changed)

	require.NoError(t, keys.Provisioner.Suspend(t.Context(), ti.orgID, "EXAMPLE suspended test key", orgencryption.SystemActor()))

	absentID := uuid.New()
	var sawPrevious *chatrepo.ChatMessage
	built := false
	changed, err = writer.ProjectMessage(t.Context(), ti.projectID, absentID, guard, func(previous *chatrepo.ChatMessage) (chat.MessageWrite, bool, error) {
		built = true
		sawPrevious = previous
		return kitMessage(absentID), false, nil
	})
	require.NoError(t, err, "an admitted no-op for an absent message needs no key")
	require.False(t, changed)
	require.True(t, built)
	require.Nil(t, sawPrevious)

	_, err = writer.ProjectMessage(t.Context(), ti.projectID, absentID, guard, func(*chatrepo.ChatMessage) (chat.MessageWrite, bool, error) {
		return kitMessage(absentID), true, nil
	})
	require.ErrorIs(t, err, orgencryption.ErrSuspended, "a write needs the key")

	built = false
	_, err = writer.ProjectMessage(t.Context(), ti.projectID, storedID, guard, func(*chatrepo.ChatMessage) (chat.MessageWrite, bool, error) {
		built = true
		return kitMessage(storedID), false, nil
	})
	require.ErrorIs(t, err, orgencryption.ErrSuspended, "a stored message needs the key")
	require.False(t, built, "build never sees a stored row it could not open")

	rejected := func(context.Context, pgx.Tx) error { return context.Canceled }
	_, err = writer.ProjectMessage(t.Context(), ti.projectID, uuid.New(), rejected, func(*chatrepo.ChatMessage) (chat.MessageWrite, bool, error) {
		return chat.MessageWrite{}, false, nil
	})
	require.ErrorIs(t, err, orgencryption.ErrSuspended, "an unadmitted projection reports the key error")
}
