package transcriptstore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
)

func TestMetadataOf(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		toolCalls string
		count     int32
	}{
		{name: "none", toolCalls: "", count: 0},
		{name: "empty array", toolCalls: `[]`, count: 0},
		{name: "array", toolCalls: `[{"id":"call_a"},{"id":"call_b"}]`, count: 2},
		{name: "call without id", toolCalls: `[{"id":"call_a"},{"type":"function"}]`, count: 2},
		{name: "double encoded", toolCalls: `"[{\"id\":\"call_a\"}]"`, count: 1},
		{name: "double encoded empty", toolCalls: `"[]"`, count: 0},
		{name: "double encoded null", toolCalls: `"null"`, count: 0},
		{name: "unparseable string", toolCalls: `"not json"`, count: 1},
		{name: "double encoded tab-padded empty array", toolCalls: `"\t[]"`, count: 1},
		{name: "double encoded space-padded empty array", toolCalls: `" [] "`, count: 0},
		{name: "object", toolCalls: `{"id":"call_a"}`, count: 0},
		{name: "array of non-objects", toolCalls: `["call_a",1,{"id":"call_b"}]`, count: 3},
		{name: "id key is exact", toolCalls: `[{"ID":"call_a"},{"Id":"call_b"},{"id":"call_c"}]`, count: 3},
		{name: "non-string id", toolCalls: `[{"id":7},{"id":null},{"id":"call_a"}]`, count: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var raw []byte
			if tc.toolCalls != "" {
				raw = []byte(tc.toolCalls)
			}
			meta := metadataOf("héllo", []byte(`{"a":1}`), raw)
			require.Equal(t, tc.count, meta.toolCallCount)
			require.Equal(t, int32(6), meta.contentBytes, "bytes, not runes")
			require.Equal(t, int32(7), meta.contentRawBytes)
			require.Equal(t, conv.SafeInt32(len(tc.toolCalls)), meta.toolCallsBytes)
		})
	}
}

func TestSealStoresMetadata(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	id := uuid.New()
	f.add(t, id)
	f.capture(t, id)

	fixtures := fixturerepo.New(f.db)
	meta, err := fixtures.MessageMetadata(t.Context(), id)
	require.NoError(t, err)
	var lengths struct {
		Content, ContentRaw, ToolCalls int32
	}
	//nolint:glint // notestingrawsql: compares stored lengths with PostgreSQL's own octet_length.
	row := f.db.QueryRow(t.Context(), `SELECT octet_length(content), octet_length(content_raw::text), octet_length(tool_calls::text) FROM chat_messages WHERE id = $1`, id)
	require.NoError(t, row.Scan(&lengths.Content, &lengths.ContentRaw, &lengths.ToolCalls))
	require.Equal(t, pgtype.Int4{Int32: 1, Valid: true}, meta.ToolCallCount)
	require.Equal(t, pgtype.Int4{Int32: lengths.Content, Valid: true}, meta.ContentBytes)
	require.Equal(t, pgtype.Int4{Int32: lengths.ContentRaw, Valid: true}, meta.ContentRawBytes, "matches octet_length(content_raw::text)")
	require.Equal(t, pgtype.Int4{Int32: lengths.ToolCalls, Valid: true}, meta.ToolCallsBytes, "matches octet_length(tool_calls::text)")

	// A recapture remeasures the metadata.
	_, err = fixtures.SetToolCalls(t.Context(), []byte(`[{"id":"first"},{"id":"second"}]`), id, project(f.project))
	require.NoError(t, err)
	f.capture(t, id)
	meta, err = fixtures.MessageMetadata(t.Context(), id)
	require.NoError(t, err)
	require.Equal(t, pgtype.Int4{Int32: 2, Valid: true}, meta.ToolCallCount)
}

func TestTranscriptsGateByProject(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	var none *Transcripts
	require.False(t, none.KeepsTranscripts(t.Context(), f.project))
	unlisted := uuid.New()
	written := f.insert(t, none, unlisted)
	require.Equal(t, "sensitive example", written.Content, "plaintext mode writes the plaintext")

	other := NewTranscripts(f.store, uuid.New())
	require.False(t, other.KeepsTranscripts(t.Context(), f.project))
	offList := uuid.New()
	f.insert(t, other, offList)
	for _, id := range []uuid.UUID{unlisted, offList} {
		_, err := fixturerepo.New(f.db).MessageMetadata(t.Context(), id)
		require.NoError(t, err, "every mode writes the metadata")
		_, err = f.store.Load(t.Context(), f.org, f.project, id)
		require.ErrorIs(t, err, ErrNotFound, "a project off the list seals nothing")
	}

	enabled := NewTranscripts(f.store, f.project)
	require.True(t, enabled.KeepsTranscripts(t.Context(), f.project))
	sealed := uuid.New()
	written = f.insert(t, enabled, sealed)
	require.Equal(t, "sensitive example", written.Content, "shadow mode keeps the plaintext")
	_, err := fixturerepo.New(f.db).MessageMetadata(t.Context(), sealed)
	require.NoError(t, err)
	opened, err := f.store.Load(t.Context(), f.org, f.project, sealed)
	require.NoError(t, err)
	require.Equal(t, "sensitive example", opened.Content)
}

// updateBody runs one UpdateChatMessage in its own committed transaction.
func (f *fixture) updateBody(t *testing.T, transcripts *Transcripts, chatID, id uuid.UUID, apply func(*chatrepo.ChatMessage) error) (bool, error) {
	t.Helper()
	tx, err := f.db.Begin(t.Context()) //nolint:glint // notestingrawsql: caller-owned transaction boundary is the behavior under test.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	changed, err := transcripts.UpdateChatMessage(t.Context(), tx, f.org, f.project, chatID, id, apply)
	if err != nil {
		return false, err
	}
	require.NoError(t, tx.Commit(t.Context()))
	return changed, nil
}

func setNotes(v string) func(*chatrepo.ChatMessage) error {
	return func(m *chatrepo.ChatMessage) error {
		m.ToolOutcomeNotes = pgtype.Text{String: v, Valid: true}
		return nil
	}
}

// In shadow mode one change, made once in Go, lands in the plaintext row, the
// transcript and the metadata.
func TestUpdateChatMessageKeepsEveryCopyCurrent(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	id := uuid.New()
	f.add(t, id)
	f.capture(t, id)
	transcripts := NewTranscripts(f.store, f.project)

	changed, err := f.updateBody(t, transcripts, f.chat, id, setNotes("changed note"))
	require.NoError(t, err)
	require.True(t, changed)
	opened, err := f.store.Load(ctx, f.org, f.project, id)
	require.NoError(t, err, "plaintext and transcript agree")
	require.Equal(t, "changed note", *opened.ToolOutcomeNotes)

	changed, err = f.updateBody(t, transcripts, f.chat, id, func(m *chatrepo.ChatMessage) error {
		m.ToolCallSummaries = []byte(`{"example":"summary","other":"done"}`)
		return nil
	})
	require.NoError(t, err)
	require.True(t, changed)
	opened, err = f.store.Load(ctx, f.org, f.project, id)
	require.NoError(t, err)
	require.JSONEq(t, `{"example":"summary","other":"done"}`, string(opened.ToolCallSummaries))

	changed, err = f.updateBody(t, transcripts, f.chat, id, setNotes("changed note"))
	require.NoError(t, err)
	require.False(t, changed, "the same value is not written again")

	changed, err = f.updateBody(t, transcripts, f.chat, id, func(m *chatrepo.ChatMessage) error {
		m.Content, m.ToolCalls = "patched", []byte(`[{"id":"call_new"}]`)
		return nil
	})
	require.NoError(t, err)
	require.True(t, changed)
	opened, err = f.store.Load(ctx, f.org, f.project, id)
	require.NoError(t, err)
	require.Equal(t, "patched", opened.Content)

	_, err = f.updateBody(t, transcripts, uuid.New(), id, setNotes("other chat"))
	require.ErrorIs(t, err, ErrNotFound, "the message must belong to the named chat")
	progress, err := f.store.Progress(ctx, f.org, f.project)
	require.NoError(t, err)
	require.Equal(t, Progress{Current: 1}, progress)
}

// In plaintext mode UpdateChatMessage writes the plaintext row and the metadata, and
// no transcript.
func TestUpdateChatMessageInPlaintextMode(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	id := uuid.New()
	f.add(t, id)
	var none *Transcripts

	changed, err := f.updateBody(t, none, f.chat, id, func(m *chatrepo.ChatMessage) error {
		m.Content = "plain update"
		return nil
	})
	require.NoError(t, err)
	require.True(t, changed)
	snapshot, err := fixturerepo.New(f.db).MessageSnapshot(ctx, id, project(f.project))
	require.NoError(t, err)
	require.Contains(t, snapshot, `"content": "plain update"`)
	_, err = fixturerepo.New(f.db).MessageMetadata(ctx, id)
	require.NoError(t, err, "metadata is written in every mode")
	progress, err := f.store.Progress(ctx, f.org, f.project)
	require.NoError(t, err)
	require.Equal(t, Progress{Waiting: 1}, progress, "no transcript")
}

// In shadow mode the update starts from the decrypted transcript. When there
// is none, only a legacy one, or one that disagrees with the plaintext row,
// it starts from the plaintext row, which stays the source of truth, and the
// write seals a current transcript.
func TestUpdateChatMessageStartsFromTheTranscriptOrThePlaintext(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for _, tc := range []struct {
		name    string
		prepare func(*fixture, uuid.UUID)
		content string
	}{
		{name: "no transcript", prepare: func(*fixture, uuid.UUID) {}, content: "sensitive example"},
		{name: "legacy transcript", prepare: func(f *fixture, id uuid.UUID) {
			f.capture(t, id)
			_, err := fixturerepo.New(f.db).MakeLegacyCopy(ctx, id, project(f.project))
			require.NoError(t, err)
			_, err = fixturerepo.New(f.db).ChangeContent(ctx, id, project(f.project))
			require.NoError(t, err)
		}, content: "changed"},
		{name: "transcript disagrees with the plaintext", prepare: func(f *fixture, id uuid.UUID) {
			f.capture(t, id)
			// A write that bypassed UpdateChatMessage left the transcript behind.
			_, err := fixturerepo.New(f.db).ChangeContent(ctx, id, project(f.project))
			require.NoError(t, err)
		}, content: "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, true)
			id := uuid.New()
			f.add(t, id)
			tc.prepare(f, id)
			changed, err := f.updateBody(t, NewTranscripts(f.store, f.project), f.chat, id, setNotes("note"))
			require.NoError(t, err)
			require.True(t, changed)
			opened, err := f.store.Load(ctx, f.org, f.project, id)
			require.NoError(t, err)
			require.Equal(t, tc.content, opened.Content, "the plaintext row is kept")
			require.Equal(t, "note", *opened.ToolOutcomeNotes)
		})
	}
}

// Listed projects without a store would silently skip encryption, so building
// one fails fast. No projects and no store is a valid way to turn it off.
func TestNewTranscriptsNeedsAStoreForListedProjects(t *testing.T) {
	t.Parallel()
	require.Panics(t, func() { NewTranscripts(nil, uuid.New()) })
	require.NotPanics(t, func() { require.False(t, NewTranscripts(nil).KeepsTranscripts(t.Context(), uuid.New())) })
}

// In encrypted mode the transcript is the only copy of the body: updates start
// from it and write the plaintext columns empty, inserts never write them, reads serve the transcript without comparison, and a message
// without a transcript fails instead of falling back to the empty plaintext.
func TestEncryptedMode(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	encrypted := NewTranscripts(f.store).WithEncryptedProjects(f.project)
	require.Equal(t, ModeEncrypted, encrypted.Mode(t.Context(), f.project))
	require.True(t, encrypted.KeepsTranscripts(t.Context(), f.project))
	fixtures := fixturerepo.New(f.db)
	open := func(id uuid.UUID) (chatrepo.ChatMessage, error) {
		t.Helper()
		return encrypted.GetKitProjectionMessage(ctx, f.db, f.project, id)
	}
	emptied := func(id uuid.UUID) {
		t.Helper()
		snapshot, err := fixtures.MessageSnapshot(ctx, id, project(f.project))
		require.NoError(t, err)
		for _, want := range []string{`"content": ""`, `"content_raw": null`, `"tool_calls": null`, `"tool_outcome_notes": null`, `"tool_call_summaries": null`, `"storage_error": null`} {
			require.Contains(t, snapshot, want, "the plaintext body columns are empty")
		}
	}

	// A message sealed in shadow mode, then updated in encrypted mode.
	updated := uuid.New()
	f.add(t, updated)
	f.capture(t, updated)
	changed, err := f.updateBody(t, encrypted, f.chat, updated, setNotes("encrypted note"))
	require.NoError(t, err)
	require.True(t, changed)
	emptied(updated)
	row, err := open(updated)
	require.NoError(t, err)
	require.Equal(t, "sensitive example", row.Content, "the body comes from the transcript, served without comparison")
	require.True(t, sameJSON([]byte(`{"large":9007199254740993,"n":1e2}`), row.ContentRaw), "content_raw: %s", row.ContentRaw)
	require.JSONEq(t, `[{"id":"example"}]`, string(row.ToolCalls))
	require.Equal(t, pgtype.Text{String: "encrypted note", Valid: true}, row.ToolOutcomeNotes)
	require.JSONEq(t, `{"example":"summary"}`, string(row.ToolCallSummaries))
	require.False(t, row.StorageError.Valid, "no storage error, served as NULL")

	// A row sealed in shadow mode is emptied by an update that changes nothing.
	populated := uuid.New()
	f.add(t, populated)
	f.capture(t, populated)
	_, err = f.updateBody(t, encrypted, f.chat, populated, func(*chatrepo.ChatMessage) error { return nil })
	require.NoError(t, err)
	emptied(populated)
	for _, id := range []uuid.UUID{updated, populated} {
		meta, err := fixtures.MessageMetadata(ctx, id)
		require.NoError(t, err)
		require.Equal(t, pgtype.Int4{Int32: int32(len("sensitive example")), Valid: true}, meta.ContentBytes, "metadata describes the protected fields, not the empty columns")
	}

	// A new message: the INSERT itself never sees the plaintext, so it never
	// reaches chat_messages or its write-ahead log.
	inserted := uuid.New()
	written := f.insert(t, encrypted, inserted)
	require.Empty(t, written.Content, "the INSERT writes empty protected fields")
	require.Nil(t, written.ContentRaw)
	require.Nil(t, written.ToolCalls)
	require.False(t, written.StorageError.Valid)
	emptied(inserted)
	row, err = open(inserted)
	require.NoError(t, err)
	require.Equal(t, "sensitive example", row.Content, "an encrypted-only row is served from its transcript")
	require.True(t, sameJSON([]byte(`{"large":9007199254740993,"n":1e2}`), row.ContentRaw), "content_raw: %s", row.ContentRaw)
	require.JSONEq(t, `[{"id":"example"}]`, string(row.ToolCalls))
	require.Equal(t, pgtype.Text{String: "example storage error", Valid: true}, row.StorageError)
	meta, err := fixtures.MessageMetadata(ctx, inserted)
	require.NoError(t, err)
	require.Equal(t, pgtype.Int4{Int32: int32(len("sensitive example")), Valid: true}, meta.ContentBytes, "metadata describes the sealed fields")

	// No transcript: nothing to serve or change.
	missing := uuid.New()
	f.add(t, missing)
	_, err = f.updateBody(t, encrypted, f.chat, missing, setNotes("lost"))
	require.ErrorIs(t, err, ErrMissingTranscript)
	_, err = open(missing)
	require.ErrorIs(t, err, ErrMissingTranscript, "a read fails rather than serve the empty plaintext")
}

// A project is in one mode; only a store can seal, so encrypted mode needs one.
func TestModes(t *testing.T) {
	t.Parallel()
	f := setup(t, false)
	shadow, other := uuid.New(), uuid.New()
	transcripts := NewTranscripts(f.store, shadow)
	require.Equal(t, ModeShadow, transcripts.Mode(t.Context(), shadow))
	require.Equal(t, ModePlaintext, transcripts.Mode(t.Context(), other))
	var none *Transcripts
	require.Equal(t, ModePlaintext, none.Mode(t.Context(), shadow))
	require.Panics(t, func() { NewTranscripts(nil).WithEncryptedProjects(shadow) })
}

// insert stores one message through InsertChatMessages in its own
// transaction, as ChatMessageWriter does, and returns the row it stored in
// chat_messages.
func (f *fixture) insert(t *testing.T, transcripts *Transcripts, id uuid.UUID) repo.ChatMessage {
	t.Helper()
	ctx := t.Context()
	params := []chatrepo.CreateChatMessageParams{{
		ID: id, ChatID: f.chat, Role: "assistant", ProjectID: f.project,
		Content:      "sensitive example",
		ContentRaw:   []byte(`{"n":1e2,"large":9007199254740993}`),
		ToolCalls:    []byte(`[{"id":"example"}]`),
		StorageError: pgtype.Text{String: "example storage error", Valid: true},
		CreatedAt:    pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
	}}
	tx, err := transcripts.Begin(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	n, err := transcripts.InsertChatMessages(ctx, tx, f.org, f.project, params)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.NoError(t, tx.Commit(ctx))
	require.Equal(t, "sensitive example", params[0].Content, "the caller's params are never changed")
	row, err := repo.New(f.db).LockChatMessage(ctx, repo.LockChatMessageParams{MessageID: id, ProjectID: project(f.project), OrganizationID: f.org})
	require.NoError(t, err)
	return row.ChatMessage
}

// An insert seals and measures under its own project, so a row that names
// another project is refused before anything is written.
func TestInsertRefusesAnotherProjectsMessage(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store, f.project)
	other := chatrepo.CreateChatMessageParams{ID: uuid.New(), ChatID: f.chat, Role: "user", ProjectID: uuid.New(), Content: "EXAMPLE"}
	_, err := transcripts.InsertChatMessages(t.Context(), f.db, f.org, f.project, []chatrepo.CreateChatMessageParams{other})
	require.ErrorIs(t, err, ErrInvalid)
	_, err = transcripts.InsertExternalChatMessage(t.Context(), f.db, f.org, f.project, chatrepo.CreateExternalChatMessageParams{ID: uuid.New(), ChatID: f.chat, Role: "user", ProjectID: uuid.New(), Content: "EXAMPLE"})
	require.ErrorIs(t, err, ErrInvalid)
	_, _, err = transcripts.UpsertCorrelatedChatMessage(t.Context(), f.db, f.org, f.project, chatrepo.UpsertCorrelatedChatMessageParams{ID: uuid.New(), ChatID: f.chat, Role: "user", ProjectID: uuid.New(), Content: "EXAMPLE"})
	require.ErrorIs(t, err, ErrInvalid)
}

// statementLog records the generated queries a write sends, by name, and its
// COPYs. Not safe for concurrent use; each test owns its own.
type statementLog struct {
	chatrepo.DBTX
	names  []string
	copies int
}

func (s *statementLog) record(sql string) {
	name, _, _ := strings.Cut(strings.TrimPrefix(sql, "-- name: "), " ")
	s.names = append(s.names, name)
}

func (s *statementLog) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.record(sql)
	return s.DBTX.Exec(ctx, sql, args...) //nolint:glint,wrapcheck // notestingrawsql: forwards a generated query, unchanged, so the test can record it.
}

func (s *statementLog) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.record(sql)
	return s.DBTX.Query(ctx, sql, args...) //nolint:glint,wrapcheck // notestingrawsql: forwards a generated query, unchanged, so the test can record it.
}

func (s *statementLog) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.record(sql)
	return s.DBTX.QueryRow(ctx, sql, args...) //nolint:glint // notestingrawsql: forwards a generated query, unchanged, so the test can record it.
}

func (s *statementLog) CopyFrom(ctx context.Context, table pgx.Identifier, columns []string, rows pgx.CopyFromSource) (int64, error) {
	s.copies++
	return s.DBTX.CopyFrom(ctx, table, columns, rows) //nolint:wrapcheck // forwards the COPY, unchanged, so the test can count it.
}

// A batch of new messages is one COPY and no per-message statement, with or
// without tool calls.
func TestInsertChatMessagesIsOneCopyPerBatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		toolCalls []byte
		queries   []string
	}{
		{name: "without tool calls", toolCalls: nil, queries: []string{"CanonicalJSON"}},
		{name: "with tool calls", toolCalls: []byte(`[{"id":"first"},{"id":"second"}]`), queries: []string{"CanonicalJSON"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, true)
			ctx := t.Context()
			const batch = 50
			params := make([]chatrepo.CreateChatMessageParams, batch)
			for i := range params {
				params[i] = chatrepo.CreateChatMessageParams{ID: uuid.New(), ChatID: f.chat, Role: "user", ProjectID: f.project, Content: "example", CreatedAt: pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true}}
			}
			params[batch-1].Role, params[batch-1].ToolCalls = "assistant", tc.toolCalls

			transcripts := NewTranscripts(f.store)
			tx, err := transcripts.Begin(ctx, f.db, f.org, f.project)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			log := &statementLog{DBTX: tx, names: nil, copies: 0}
			n, err := transcripts.InsertChatMessages(ctx, log, f.org, f.project, params)
			require.NoError(t, err)
			require.EqualValues(t, batch, n)
			require.NoError(t, tx.Commit(ctx))

			require.Equal(t, 1, log.copies)
			require.Equal(t, tc.queries, log.names)
		})
	}
}
