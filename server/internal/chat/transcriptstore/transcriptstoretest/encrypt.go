// Package transcriptstoretest helps tests put chat messages in shadow or
// encrypted mode.
package transcriptstoretest

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption/orgencryptiontest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// NewStore provisions the organization's transcript key and returns a store
// with its key loaded.
func NewStore(t *testing.T, db *pgxpool.Pool, organizationID string) *transcriptstore.Store {
	t.Helper()
	ctx := t.Context()
	keys := orgencryptiontest.New(t, db)
	require.NoError(t, keys.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor()))
	store, err := transcriptstore.New(db, keys.Service, testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t))
	require.NoError(t, err)
	require.NoError(t, store.Prepare(ctx, organizationID))
	return store
}

// Shadow puts the projects in shadow mode and returns Transcripts that follow
// it.
func Shadow(t *testing.T, db *pgxpool.Pool, store *transcriptstore.Store, projectIDs ...uuid.UUID) *transcriptstore.Transcripts {
	t.Helper()
	return inMode(t, db, store, "shadow", projectIDs)
}

// Encrypted puts the projects in encrypted mode and returns Transcripts that
// follow it. It does not check that the projects are ready, so call it before
// writing plaintext messages to one, or seal those first (see EncryptExisting).
func Encrypted(t *testing.T, db *pgxpool.Pool, store *transcriptstore.Store, projectIDs ...uuid.UUID) *transcriptstore.Transcripts {
	t.Helper()
	return inMode(t, db, store, "encrypted", projectIDs)
}

func inMode(t *testing.T, db *pgxpool.Pool, store *transcriptstore.Store, mode string, projectIDs []uuid.UUID) *transcriptstore.Transcripts {
	t.Helper()
	for _, projectID := range projectIDs {
		stored, err := fixturerepo.New(db).SetTranscriptMode(t.Context(), mode, projectID)
		require.NoError(t, err)
		require.EqualValues(t, 1, stored, "project %s exists", projectID)
	}
	return transcriptstore.NewTranscripts(store)
}

// EncryptExisting seals messages a test wrote in plaintext and moves their
// project to encrypted mode, which empties the plaintext columns. It returns
// Transcripts that keep the project in encrypted mode.
func EncryptExisting(t *testing.T, db *pgxpool.Pool, store *transcriptstore.Store, organizationID string, projectID, chatID uuid.UUID, messageIDs []uuid.UUID) *transcriptstore.Transcripts {
	t.Helper()
	ctx := t.Context()
	tx, err := db.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	require.NoError(t, store.ResealChatMessages(ctx, tx, organizationID, projectID, messageIDs))
	require.NoError(t, tx.Commit(ctx))

	encrypted := Encrypted(t, db, store, projectID)
	for _, id := range messageIDs {
		tx, err := encrypted.Begin(ctx, db, organizationID, projectID)
		require.NoError(t, err)
		_, err = encrypted.UpdateChatMessage(ctx, tx, organizationID, projectID, chatID, id, func(*chatrepo.ChatMessage) error { return nil })
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
	}
	RequireEmptyColumns(t, db, projectID, messageIDs...)
	return encrypted
}

// RequireEmptyColumns checks that the messages' protected chat_messages
// columns are empty, as encrypted mode writes them.
func RequireEmptyColumns(t *testing.T, db *pgxpool.Pool, projectID uuid.UUID, messageIDs ...uuid.UUID) {
	t.Helper()
	for _, id := range messageIDs {
		snapshot, err := fixturerepo.New(db).MessageSnapshot(t.Context(), id, uuid.NullUUID{UUID: projectID, Valid: true})
		require.NoError(t, err)
		for _, want := range []string{`"content": ""`, `"content_raw": null`, `"tool_calls": null`, `"tool_outcome_notes": null`, `"tool_call_summaries": null`, `"storage_error": null`} {
			require.Contains(t, snapshot, want, "message %s: the protected columns are empty", id)
		}
	}
}
