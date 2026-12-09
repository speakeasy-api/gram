package transcriptstore

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
)

// insertExternalBatch stores params through InsertExternalChatMessages in its
// own transaction, as ChatMessageWriter does, and returns which it inserted.
func (f *fixture) insertExternalBatch(t *testing.T, transcripts *Transcripts, params []chatrepo.CreateExternalChatMessageParams) []bool {
	t.Helper()
	ctx := t.Context()
	tx, err := transcripts.Begin(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	inserted, err := transcripts.InsertExternalChatMessages(ctx, tx, f.org, f.project, params)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	return inserted
}

func externalMessages(f *fixture, count int) []chatrepo.CreateExternalChatMessageParams {
	base := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	params := make([]chatrepo.CreateExternalChatMessageParams, count)
	for i := range params {
		params[i] = chatrepo.CreateExternalChatMessageParams{
			ID: uuid.New(), ChatID: f.chat, Role: "user", ProjectID: f.project,
			Content:           fmt.Sprintf("imported example %d", i),
			ExternalMessageID: conv.ToPGText(fmt.Sprintf("external-%d", i)),
			CreatedAt:         pgtype.Timestamptz{Time: base.Add(time.Duration(i) * time.Second), InfinityModifier: pgtype.Finite, Valid: true},
		}
	}
	return params
}

// A batch seals only the rows it inserts, so a redelivery that overlaps stored
// history adds the new message and leaves the stored ones as they were.
func TestEncryptedModeInsertExternalChatMessagesSealsOnlyNewRows(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store).WithEncryptedProjects(f.project)
	require.Equal(t, ModeEncrypted, transcripts.Mode(t.Context(), f.project))

	first := externalMessages(f, 3)
	require.Equal(t, []bool{true, true}, f.insertExternalBatch(t, transcripts, first[:2]))
	// The redelivery carries new row IDs for the stored external IDs.
	redelivery := externalMessages(f, 3)
	require.Equal(t, []bool{false, false, true}, f.insertExternalBatch(t, transcripts, redelivery))

	stored := []uuid.UUID{first[0].ID, first[1].ID, redelivery[2].ID}
	for _, id := range stored {
		row, err := repo.New(f.db).LockChatMessage(t.Context(), repo.LockChatMessageParams{MessageID: id, ProjectID: project(f.project), OrganizationID: f.org})
		require.NoError(t, err)
		require.Empty(t, row.ChatMessage.Content, "encrypted mode keeps the body out of the plaintext columns")
	}
	messages, err := transcripts.ListLatestGenerationChatMessages(t.Context(), f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, messages, 3)
	for i, message := range messages {
		require.Equal(t, stored[i], message.ID)
		require.Equal(t, fmt.Sprintf("imported example %d", i), message.Content)
	}
}

// Like the single-row insert, a batch is sealed and measured under its own
// project, so a row naming another project is refused before anything is
// written.
func TestInsertExternalChatMessagesRefusesAnotherProjectsMessage(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store).WithEncryptedProjects(f.project)
	params := externalMessages(f, 2)
	params[1].ProjectID = uuid.New()
	tx, err := transcripts.Begin(t.Context(), f.db, f.org, f.project)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = transcripts.InsertExternalChatMessages(t.Context(), tx, f.org, f.project, params)
	require.ErrorIs(t, err, ErrInvalid)
}

func TestHasExponentNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		doc  string
		want bool
	}{
		{name: "empty", doc: ``, want: false},
		{name: "exponent", doc: `{"n":1e100000}`, want: true},
		{name: "signed upper-case exponent with fraction", doc: `[1.5E-3]`, want: true},
		{name: "plain numbers", doc: `[0.0015, 2000, -7]`, want: false},
		{name: "literals", doc: `[true, false, null]`, want: false},
		{name: "exponent inside a string", doc: `{"text":"1e100000"}`, want: false},
		{name: "escaped quote keeps the string open", doc: `["a\"1e5", 3]`, want: false},
		{name: "exponent after a string", doc: `["a\\", 2e3]`, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, hasExponentNumber([]byte(tc.doc)))
		})
	}
}

func TestCanonicalRuns(t *testing.T) {
	t.Parallel()
	plain := insertedFields("text", []byte(`[{"type":"text","text":"1e5"}]`), nil, pgtype.Text{})
	exponent := insertedFields("tool", nil, []byte(`[{"input":{"n":1e100000}}]`), pgtype.Text{})
	for _, tc := range []struct {
		name   string
		fields []transcriptcrypto.ProtectedFields
		want   [][2]int
	}{
		{name: "empty", fields: nil, want: nil},
		{name: "all plain share one run", fields: []transcriptcrypto.ProtectedFields{plain, plain, plain}, want: [][2]int{{0, 3}}},
		{name: "exponent row isolated", fields: []transcriptcrypto.ProtectedFields{plain, plain, exponent, plain}, want: [][2]int{{0, 2}, {2, 3}, {3, 4}}},
		{name: "adjacent exponent rows each alone", fields: []transcriptcrypto.ProtectedFields{exponent, exponent}, want: [][2]int{{0, 1}, {1, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, canonicalRuns(tc.fields))
		})
	}
}

// A batch mixing rows that hold exponent numbers with rows that do not still
// stores every row in the text form Postgres keeps for jsonb.
func TestEncryptedModeInsertExternalChatMessagesCanonicalizesMixedBatch(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store).WithEncryptedProjects(f.project)
	params := externalMessages(f, 3)
	params[0].ContentRaw = []byte(`{"text":"1e2"}`)
	params[1].ContentRaw = []byte(`{"n":1e2}`)
	params[2].ContentRaw = []byte(`{"n":2.5E-1}`)
	require.Equal(t, []bool{true, true, true}, f.insertExternalBatch(t, transcripts, params))

	messages, err := transcripts.ListLatestGenerationChatMessages(t.Context(), f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, messages, 3)
	require.JSONEq(t, `{"text":"1e2"}`, string(messages[0].ContentRaw))
	// Postgres renders numbers without an exponent; JSONEq would accept 1e2.
	require.Equal(t, `{"n":100}`, string(messages[1].ContentRaw))
	require.Equal(t, `{"n":0.25}`, string(messages[2].ContentRaw))
}
