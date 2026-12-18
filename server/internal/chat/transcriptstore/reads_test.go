package transcriptstore

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/plainrepo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestOpenChatMessagesServesTranscriptsInOneQuery(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	sealed, unsealed := uuid.New(), uuid.New()
	f.add(t, sealed)
	f.add(t, unsealed)
	f.capture(t, sealed)

	transcripts := shadowTranscripts(t, f.store, f.project)
	db := &countingDB{DBTX: f.db, queries: 0}
	messages, err := transcripts.ListLatestGenerationChatMessages(t.Context(), db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, messages, 2)
	for _, m := range messages {
		require.Equal(t, "sensitive example", m.Content)
	}
	require.Equal(t, 2, db.queries, "a cold read adds the one organization lookup")

	// Warm, the rows and their transcripts come back in one query.
	db.queries = 0
	_, err = transcripts.ListLatestGenerationChatMessages(t.Context(), db, f.project, f.chat)
	require.NoError(t, err)
	require.Equal(t, 1, db.queries)

	// A project without a flag reads plaintext and joins no transcript.
	plain, err := shadowTranscripts(t, f.store, uuid.New()).ListLatestGenerationChatMessages(t.Context(), f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, plain, 2)

	// Plaintext edited behind the transcript is logged, and the plaintext served.
	_, err = fixturerepo.New(f.db).ChangeContent(t.Context(), sealed, project(f.project))
	require.NoError(t, err)
	edited, err := transcripts.ListLatestGenerationChatMessages(t.Context(), f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Contains(t, []string{edited[0].Content, edited[1].Content}, "changed")

	// The same read for a project without a flag still serves the edited plaintext.
	plain, err = shadowTranscripts(t, f.store, uuid.New()).ListLatestGenerationChatMessages(t.Context(), f.db, f.project, f.chat)
	require.NoError(t, err)
	contents := []string{plain[0].Content, plain[1].Content}
	require.Contains(t, contents, "changed")
}

func TestOpenChatMessagesRefusesTranscriptOfAnotherMessage(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	first, second := uuid.New(), uuid.New()
	f.add(t, first)
	f.add(t, second)
	f.capture(t, first, second)

	// Swap one message's ciphertext for another's. The source hash still
	// matches, but the ciphertext is bound to the other message's identity.
	var other string
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT ciphertext FROM chat_message_transcripts WHERE message_id = $1`, second).Scan(&other)) //nolint:glint // notestingrawsql: reads a fixture ciphertext to tamper with it.
	_, err := fixturerepo.New(f.db).ReplaceCiphertext(t.Context(), other, first, f.project, f.org)
	require.NoError(t, err)

	_, err = shadowTranscripts(t, f.store, f.project).ListLatestGenerationChatMessages(t.Context(), f.db, f.project, f.chat)
	require.Error(t, err)
}

// meteredStore is a store whose read metrics and logs the test can inspect.
func (f *fixture) meteredStore(t *testing.T) (*Store, *sdkmetric.ManualReader, *bytes.Buffer) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	store, err := New(f.db, f.keys.Service, logger, testenv.NewTracerProvider(t), sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	require.NoError(t, err)
	return store, reader, logs
}

// readCounts collects the read message counts by outcome.
func readCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var collected metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &collected))
	return countsByOutcome(t, collected, meterReadMessages)
}

// byID reads the chat's first generation through transcripts, keyed by message.
func (f *fixture) byID(t *testing.T, transcripts *Transcripts) map[uuid.UUID]chatrepo.ChatMessage {
	t.Helper()
	messages, err := transcripts.ListChatMessagesByGeneration(t.Context(), f.db, f.project, f.chat, 0)
	require.NoError(t, err)
	read := make(map[uuid.UUID]chatrepo.ChatMessage, len(messages))
	for _, m := range messages {
		read[m.ID] = m
	}
	return read
}

// In shadow mode a joined read serves each message's transcript when it
// agrees with the plaintext row, the plaintext row when there is none, and
// the plaintext row when they disagree, which is logged by size only. Each
// outcome is counted.
func TestOpenChatMessagesServesTranscriptsAndFallsBackToPlaintext(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	sealed, unsealed, stale := uuid.New(), uuid.New(), uuid.New()
	f.add(t, sealed)
	f.add(t, unsealed)
	f.add(t, stale)
	fixtures := fixturerepo.New(f.db)
	_, err := fixtures.SetStorageError(t.Context(), pgtype.Text{String: "example error", Valid: true}, sealed, project(f.project))
	require.NoError(t, err)
	f.capture(t, sealed, stale)
	_, err = fixtures.ChangeContent(t.Context(), stale, project(f.project))
	require.NoError(t, err)

	store, reader, logs := f.meteredStore(t)
	read := f.byID(t, shadowTranscripts(t, store, f.project))
	require.Len(t, read, 3)

	opened := read[sealed]
	require.Equal(t, "sensitive example", opened.Content, "a sealed message is served from its transcript")
	require.True(t, sameJSON([]byte(`{"large":9007199254740993,"n":1e2}`), opened.ContentRaw), "numbers survive exactly: %s", opened.ContentRaw)
	require.JSONEq(t, `[{"id":"example"}]`, string(opened.ToolCalls))
	require.Equal(t, pgtype.Text{String: "example note", Valid: true}, opened.ToolOutcomeNotes)
	require.JSONEq(t, `{"example":"summary"}`, string(opened.ToolCallSummaries))
	require.Equal(t, pgtype.Text{String: "example error", Valid: true}, opened.StorageError, "all six fields are served")

	require.Equal(t, "sensitive example", read[unsealed].Content, "a message with no transcript is served its plaintext")
	require.False(t, read[unsealed].StorageError.Valid)

	require.Equal(t, "changed", read[stale].Content, "a disagreeing transcript is logged and the plaintext is served")
	require.Contains(t, logs.String(), "encrypted transcript disagrees with the plaintext row")
	require.Contains(t, logs.String(), `"field":"content"`)
	require.NotContains(t, logs.String(), "sensitive example", "the log holds sizes, never contents")
	require.NotContains(t, logs.String(), "changed")

	require.Equal(t, map[string]int64{"success": 1, "plaintext_fallback": 1, "stale": 1}, readCounts(t, reader))
}

// In plaintext mode a read joins and opens no transcript: even one that
// cannot be decrypted is never looked at, and no read is counted.
func TestOpenChatMessagesInPlaintextModeOpensNothing(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	id := uuid.New()
	f.add(t, id)
	f.capture(t, id)
	_, err := fixturerepo.New(f.db).ReplaceCiphertext(t.Context(), "not a transcript", id, f.project, f.org)
	require.NoError(t, err)

	store, reader, _ := f.meteredStore(t)
	for _, transcripts := range []*Transcripts{nil, NewTranscripts(store), shadowTranscripts(t, store, uuid.New())} {
		read := f.byID(t, transcripts)
		require.Equal(t, "sensitive example", read[id].Content)
	}
	require.Empty(t, readCounts(t, reader))

	_, err = shadowTranscripts(t, store, f.project).ListChatMessagesByGeneration(t.Context(), f.db, f.project, f.chat, 0)
	require.Error(t, err, "the same transcript fails a shadow-mode read")
	require.Equal(t, map[string]int64{"error": 1}, readCounts(t, reader))
}

// A read serves only the project's own messages, and a transcript sealed for
// another project or organization cannot stand in for one of them.
func TestOpenChatMessagesRefusesAnotherProjectOrOrganization(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	id := uuid.New()
	f.add(t, id)
	f.capture(t, id)
	fixtures := fixturerepo.New(f.db)

	other := uuid.New()
	_, err := fixtures.CreateOtherProject(ctx, other, f.org)
	require.NoError(t, err)
	read, err := shadowTranscripts(t, f.store, other).ListChatMessagesByGeneration(ctx, f.db, other, f.chat, 0)
	require.NoError(t, err)
	require.Empty(t, read, "another project reads none of the chat's messages")

	otherOrg := "org_" + uuid.NewString()
	_, err = fixtures.CreateOrganization(ctx, otherOrg)
	require.NoError(t, err)
	otherOrgProject := uuid.New()
	_, err = fixtures.CreateProject(ctx, otherOrgProject, otherOrg)
	require.NoError(t, err)
	require.NoError(t, f.keys.Provisioner.EnsureUseCase(ctx, otherOrg, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor()))
	require.NoError(t, f.store.Prepare(ctx, otherOrg))

	for _, scope := range []struct {
		name    string
		org     string
		project uuid.UUID
	}{
		{name: "another project", org: f.org, project: other},
		{name: "another organization", org: otherOrg, project: otherOrgProject},
	} {
		foreign := f.sealElsewhere(t, scope.org, scope.project)
		_, err := fixtures.ReplaceCiphertext(ctx, foreign, id, f.project, f.org)
		require.NoError(t, err)
		_, err = shadowTranscripts(t, f.store, f.project).ListChatMessagesByGeneration(ctx, f.db, f.project, f.chat, 0)
		require.Error(t, err, "a transcript sealed for %s fails the read", scope.name)
	}
}

// sealElsewhere seals a new message in a chat of the given project and
// returns its ciphertext.
func (f *fixture) sealElsewhere(t *testing.T, organizationID string, projectID uuid.UUID) string {
	t.Helper()
	ctx := t.Context()
	fixtures := fixturerepo.New(f.db)
	chatID, id := uuid.New(), uuid.New()
	_, err := fixtures.CreateChat(ctx, chatID, projectID, organizationID)
	require.NoError(t, err)
	_, err = fixtures.CreateMessage(ctx, id, chatID, project(projectID))
	require.NoError(t, err)
	tx, err := f.db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary matches how the chat writer calls ResealChatMessages; fixture data uses generated queries.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	require.NoError(t, f.store.ResealChatMessages(ctx, tx, organizationID, projectID, []uuid.UUID{id}))
	require.NoError(t, tx.Commit(ctx))
	ciphertext, err := fixtures.Ciphertext(ctx, id, projectID, organizationID)
	require.NoError(t, err)
	return ciphertext
}

// countingDB counts the statements a reader sends. Not safe for concurrent
// use; each test owns its own.
type countingDB struct {
	DBTX
	queries int
}

func (c *countingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.queries++
	return c.DBTX.Exec(ctx, sql, args...) //nolint:glint,wrapcheck // notestingrawsql: forwards a generated query, unchanged, so the test can count it.
}

func (c *countingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.queries++
	return c.DBTX.Query(ctx, sql, args...) //nolint:glint,wrapcheck // notestingrawsql: forwards a generated query, unchanged, so the test can count it.
}

func (c *countingDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.queries++
	return c.DBTX.QueryRow(ctx, sql, args...) //nolint:glint // notestingrawsql: forwards a generated query, unchanged, so the test can count it.
}

func TestEvaluationReadsServeTranscriptsAndBlankOverBudget(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	earlier, target := uuid.New(), uuid.New()
	f.add(t, earlier)
	f.add(t, target)
	f.capture(t, earlier, target)
	transcripts := shadowTranscripts(t, f.store, f.project)

	messages, err := transcripts.ListEvaluationMessages(t.Context(), f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{target}})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	require.Equal(t, "sensitive example", messages[0].Content)

	history := func(budget int64) ([]ListEvaluationHistoryRow, error) {
		return transcripts.ListEvaluationHistory(t.Context(), f.db, ListEvaluationHistoryParams{
			OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, ChatID: f.chat,
			Generation: messages[0].Generation, TargetID: target, TargetCreatedAt: messages[0].CreatedAt,
			TargetSeq: messages[0].Seq, HistoryLimit: 10, ContentBudget: budget,
		})
	}
	rows, err := history(1 << 20)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, earlier, rows[0].ID)
	require.False(t, rows[0].ContentTooLarge)
	require.Equal(t, "sensitive example", rows[0].Content)
	require.NotEmpty(t, rows[0].ToolCalls)

	// Over budget SQL blanks the body, and the row carries no transcript, so
	// nothing is transferred or opened only to be discarded.
	store, reader, _ := f.meteredStore(t)
	transcripts = shadowTranscripts(t, store, f.project)
	rows, err = history(1)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].ContentTooLarge)
	require.Empty(t, rows[0].Content)
	require.Nil(t, rows[0].ContentRaw)
	require.Nil(t, rows[0].ToolCalls)
	require.False(t, rows[0].TranscriptCiphertext.Valid)
	require.False(t, rows[0].TranscriptCurrent)
	require.Empty(t, readCounts(t, reader), "no transcript is opened for an overflow marker")

	// Plaintext edited behind a transcript is served by both reads.
	_, err = fixturerepo.New(f.db).ChangeContent(t.Context(), earlier, project(f.project))
	require.NoError(t, err)
	rows, err = history(1 << 20)
	require.NoError(t, err)
	require.Equal(t, "changed", rows[0].Content)
	messages, err = transcripts.ListEvaluationMessages(t.Context(), f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{earlier}})
	require.NoError(t, err)
	require.Equal(t, "changed", messages[0].Content)
}

// One history row whose transcript cannot be opened fails only the windows
// that reach it: the newer rows come back opened, with a typed error.
func TestEvaluationHistoryReturnsTheReadableNewestRows(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	oldest, unreadable, newest, target := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{oldest, unreadable, newest, target} {
		f.add(t, id)
	}
	f.capture(t, oldest, unreadable, newest, target)
	fixtures := fixturerepo.New(f.db)
	// A ciphertext that authenticates but is bound to another message.
	other, err := fixtures.Ciphertext(t.Context(), oldest, f.project, f.org)
	require.NoError(t, err)
	_, err = fixtures.ReplaceCiphertext(t.Context(), other, unreadable, f.project, f.org)
	require.NoError(t, err)
	store, reader, _ := f.meteredStore(t)
	transcripts := shadowTranscripts(t, store, f.project)

	messages, err := transcripts.ListEvaluationMessages(t.Context(), f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{target}})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	rows, err := transcripts.ListEvaluationHistory(t.Context(), f.db, ListEvaluationHistoryParams{
		OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, ChatID: f.chat,
		Generation: messages[0].Generation, TargetID: target, TargetCreatedAt: messages[0].CreatedAt,
		TargetSeq: messages[0].Seq, HistoryLimit: 10, ContentBudget: 1 << 20,
	})
	var unreadableErr *UnreadableHistoryError
	require.ErrorAs(t, err, &unreadableErr)
	require.Equal(t, 1, unreadableErr.Readable)
	require.Len(t, rows, 1, "only the rows newer than the unreadable one are returned")
	require.Equal(t, newest, rows[0].ID)
	require.Equal(t, "sensitive example", rows[0].Content)
	// The target and the newest row open; the walk stops at the unreadable
	// row, so the oldest row is never opened.
	require.Equal(t, map[string]int64{"success": 2, "error": 1}, readCounts(t, reader))
}

// When the organization or codec cannot be prepared, only the rows with a
// transcript fail. A shadow-mode row that was never sealed needs neither, so
// it is still served by both evaluation reads.
func TestEvaluationReadsServeUnsealedRowsWhenOpenerSetupFails(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	sealed, unsealed, target := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{sealed, unsealed, target} {
		f.add(t, id)
	}
	f.capture(t, sealed)
	transcripts := shadowTranscripts(t, f.store, f.project)
	// A cached organization the codec refuses makes the setup fail without
	// failing the message query.
	transcripts.organizations.Store(f.project, " ")

	rows, err := transcripts.ListEvaluationMessages(t.Context(), f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{sealed, unsealed}})
	var unreadableMessages *UnreadableMessagesError
	require.ErrorAs(t, err, &unreadableMessages)
	require.Error(t, unreadableMessages.For(sealed))
	require.NoError(t, unreadableMessages.For(unsealed))
	require.Len(t, rows, 1)
	require.Equal(t, unsealed, rows[0].ID)
	require.Equal(t, "sensitive example", rows[0].Content)

	messages, err := transcripts.ListEvaluationMessages(t.Context(), f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{target}})
	require.NoError(t, err)
	require.Len(t, messages, 1)
	history, err := transcripts.ListEvaluationHistory(t.Context(), f.db, ListEvaluationHistoryParams{
		OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, ChatID: f.chat,
		Generation: messages[0].Generation, TargetID: target, TargetCreatedAt: messages[0].CreatedAt,
		TargetSeq: messages[0].Seq, HistoryLimit: 10, ContentBudget: 1 << 20,
	})
	var unreadableHistory *UnreadableHistoryError
	require.ErrorAs(t, err, &unreadableHistory)
	require.Equal(t, 1, unreadableHistory.Readable)
	require.Len(t, history, 1, "the unsealed row newer than the sealed one is served")
	require.Equal(t, unsealed, history[0].ID)
}

// One evaluation message whose transcript cannot be opened does not hold
// back the others: the readable rows come back opened, with a typed error
// that names the unreadable message. Each message's outcome is counted once.
func TestEvaluationMessagesReturnTheReadableRows(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	readable, unreadable := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{readable, unreadable} {
		f.add(t, id)
	}
	f.capture(t, readable, unreadable)
	fixtures := fixturerepo.New(f.db)
	// A ciphertext that authenticates but is bound to another message.
	other, err := fixtures.Ciphertext(t.Context(), readable, f.project, f.org)
	require.NoError(t, err)
	_, err = fixtures.ReplaceCiphertext(t.Context(), other, unreadable, f.project, f.org)
	require.NoError(t, err)

	store, reader, _ := f.meteredStore(t)
	rows, err := shadowTranscripts(t, store, f.project).ListEvaluationMessages(t.Context(), f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{readable, unreadable}})
	require.Equal(t, map[string]int64{"success": 1, "error": 1}, readCounts(t, reader), "each message is counted once")
	var unreadableErr *UnreadableMessagesError
	require.ErrorAs(t, err, &unreadableErr)
	require.Len(t, unreadableErr.Messages, 1)
	require.Error(t, unreadableErr.For(unreadable))
	require.NoError(t, unreadableErr.For(readable))
	require.Len(t, rows, 1, "only the readable row is returned")
	require.Equal(t, readable, rows[0].ID)
	require.Equal(t, "sensitive example", rows[0].Content)
}

func TestPlatformReadBlanksJSONOverTheCapLikeSQL(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	id := uuid.New()
	f.add(t, id)
	// jsonb text adds a space after every ":" and ",", so this array is over
	// the cap as jsonb text and under it as the compact JSON a transcript holds.
	calls := "[" + strings.TrimSuffix(strings.Repeat(`{"a":1},`, 14000), ",") + "]"
	require.Less(t, len(calls), 131072)
	_, err := fixturerepo.New(f.db).SetToolCalls(t.Context(), []byte(calls), id, project(f.project))
	require.NoError(t, err)
	f.capture(t, id)

	rows, err := shadowTranscripts(t, f.store, f.project).ListPlatformChatMessages(t.Context(), f.db, ListPlatformChatMessagesParams{
		ProjectID: f.project, OpenTranscripts: false, OrganizationID: f.org,
		MessageID: uuid.NullUUID{UUID: id, Valid: true}, ChatID: f.chat, ContextSize: 1, FollowingLimit: 2,
	})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].Oversized)
	require.True(t, rows[0].ToolCallsOversized)
	require.Nil(t, rows[0].ToolCalls)
	require.Equal(t, "sensitive example", rows[0].Content)
}

// A writer that predates the metadata can change a body after a newer writer
// measured it, leaving stale metadata behind. The caps and the history budget
// then measure the larger of the metadata and the column, so the stale
// metadata cannot let an oversized plaintext body through.
func TestSizeChecksMeasureColumnsChangedAfterTheMetadata(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	plaintext := NewTranscripts(f.store)
	stale, target := uuid.New(), uuid.New()
	f.insert(t, plaintext, stale)
	written := f.insert(t, plaintext, target)
	_, err := fixturerepo.New(f.db).SetContent(t.Context(), strings.Repeat("x", 131073), stale, project(f.project))
	require.NoError(t, err)
	meta, err := fixturerepo.New(f.db).MessageMetadata(t.Context(), stale)
	require.NoError(t, err)
	require.Less(t, meta.ContentBytes.Int32, int32(131072), "the metadata still measures the earlier body")

	platform, err := plaintext.ListPlatformChatMessages(t.Context(), f.db, ListPlatformChatMessagesParams{
		ProjectID: f.project, OpenTranscripts: false, OrganizationID: f.org,
		MessageID: uuid.NullUUID{UUID: stale, Valid: true}, ChatID: f.chat, ContextSize: 0, FollowingLimit: 1,
	})
	require.NoError(t, err)
	require.NotEmpty(t, platform)
	require.Equal(t, stale, platform[0].ID)
	require.True(t, platform[0].ContentOversized)
	require.Empty(t, platform[0].Content)

	history, err := plaintext.ListEvaluationHistory(t.Context(), f.db, ListEvaluationHistoryParams{
		OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, ChatID: f.chat,
		Generation: written.Generation, TargetID: target, TargetCreatedAt: written.CreatedAt,
		TargetSeq: written.Seq, HistoryLimit: 10, ContentBudget: 1 << 16,
	})
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, stale, history[0].ID)
	require.True(t, history[0].ContentTooLarge)
	require.Empty(t, history[0].Content)
}

// A body that shrank after its metadata was written is measured by its
// current size, so it is served instead of blanked.
func TestSizeChecksMeasureColumnsThatShrankAfterTheMetadata(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	plaintext := NewTranscripts(f.store)
	shrunk, target := uuid.New(), uuid.New()
	f.insert(t, plaintext, shrunk)
	_, err := f.updateBody(t, plaintext, f.chat, shrunk, func(m *chatrepo.ChatMessage) error {
		m.Content = strings.Repeat("x", 131073)
		return nil
	})
	require.NoError(t, err)
	written := f.insert(t, plaintext, target)
	_, err = fixturerepo.New(f.db).SetContent(t.Context(), "small", shrunk, project(f.project))
	require.NoError(t, err)
	meta, err := fixturerepo.New(f.db).MessageMetadata(t.Context(), shrunk)
	require.NoError(t, err)
	require.Greater(t, meta.ContentBytes.Int32, int32(131072), "the metadata still measures the earlier body")

	platform, err := plaintext.ListPlatformChatMessages(t.Context(), f.db, ListPlatformChatMessagesParams{
		ProjectID: f.project, OpenTranscripts: false, OrganizationID: f.org,
		MessageID: uuid.NullUUID{UUID: shrunk, Valid: true}, ChatID: f.chat, ContextSize: 0, FollowingLimit: 1,
	})
	require.NoError(t, err)
	require.NotEmpty(t, platform)
	require.Equal(t, shrunk, platform[0].ID)
	require.False(t, platform[0].ContentOversized)
	require.Equal(t, "small", platform[0].Content)

	history, err := plaintext.ListEvaluationHistory(t.Context(), f.db, ListEvaluationHistoryParams{
		OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, ChatID: f.chat,
		Generation: written.Generation, TargetID: target, TargetCreatedAt: written.CreatedAt,
		TargetSeq: written.Seq, HistoryLimit: 10, ContentBudget: 1 << 16,
	})
	require.NoError(t, err)
	require.Len(t, history, 1)
	require.Equal(t, shrunk, history[0].ID)
	require.False(t, history[0].ContentTooLarge)
	require.Equal(t, "small", history[0].Content)
}

func TestLeftRunesMatchesPostgresLeft(t *testing.T) {
	t.Parallel()
	require.Equal(t, "héll", leftRunes("héllo", 4))
	require.Equal(t, "héllo", leftRunes("héllo", 10))
	require.Empty(t, leftRunes("héllo", 0))
	require.Equal(t, strings.Repeat("界", 3), leftRunes(strings.Repeat("界", 5), 3))
}

func TestPlatformShapeBlanksOversizedFields(t *testing.T) {
	t.Parallel()
	m := transcriptcrypto.ProtectedFields{Content: "body", ContentRaw: []byte(`"raw"`), ToolCalls: []byte(`[]`)}
	platformShape(platformOversized{content: true, toolCalls: false, contentRaw: true})(&m)
	require.Empty(t, m.Content)
	require.Nil(t, m.ContentRaw)
	require.Equal(t, []byte(`[]`), []byte(m.ToolCalls))
}

func TestJudgeToolCallsOf(t *testing.T) {
	t.Parallel()
	require.Equal(t, "[]", judgeToolCallsOf(nil))
	require.Equal(t, "[]", judgeToolCallsOf([]byte(`not json`)))
	require.JSONEq(t, `[{"function":{"name":"lookup","arguments":"{\"q\":1}"}}]`,
		judgeToolCallsOf([]byte(`[{"id":"a","function":{"name":"lookup","arguments":"{\"q\":1}"}}]`)))
	require.JSONEq(t, `[{"function":{"name":"lookup","arguments":null}}]`,
		judgeToolCallsOf([]byte(`"[{\"function\":{\"name\":\"lookup\"}}]"`)), "double-encoded arrays are read")

	calls := make([]string, 12)
	for i := range calls {
		calls[i] = `{"function":{"name":"` + strings.Repeat("n", 300) + `","arguments":"` + strings.Repeat("a", 5000) + `"}}`
	}
	var out []struct {
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	require.NoError(t, json.Unmarshal([]byte(judgeToolCallsOf([]byte("["+strings.Join(calls, ",")+"]"))), &out))
	require.Len(t, out, judgeToolCalls)
	require.Len(t, out[0].Function.Name, judgeToolNameRunes)
	require.Len(t, out[0].Function.Arguments, judgeArgumentsRunes)
}

// A writer that predates the metadata can add tool calls to a message whose
// metadata counts none; the totals read the live column.
func TestGetChatEntryTotalsReadsLiveToolCalls(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	plaintext := NewTranscripts(f.store)
	id := uuid.New()
	f.insert(t, plaintext, id)
	_, err := f.updateBody(t, plaintext, f.chat, id, func(m *chatrepo.ChatMessage) error {
		m.ToolCalls = []byte(`[]`)
		return nil
	})
	require.NoError(t, err)
	meta, err := fixturerepo.New(f.db).MessageMetadata(ctx, id)
	require.NoError(t, err)
	require.Zero(t, meta.ToolCallCount.Int32)

	totals := func() GetChatEntryTotalsRow {
		t.Helper()
		row, err := plaintext.GetChatEntryTotals(ctx, f.db, GetChatEntryTotalsParams{RiskMessageIds: []uuid.UUID{}, ChatID: f.chat, ProjectID: f.project, Generation: 0, RiskContentPartIds: []uuid.UUID{}})
		require.NoError(t, err)
		return row
	}
	require.Zero(t, totals().ToolCalls)

	_, err = fixturerepo.New(f.db).SetToolCalls(ctx, []byte(`[{"id":"late"}]`), id, project(f.project))
	require.NoError(t, err)
	require.EqualValues(t, 1, totals().ToolCalls)
}

// A process with an outdated plaintext mode, while writers
// already keep it in encrypted mode, reads empty columns. It fails the read so the caller can
// retry, instead of serving an empty body; plaintext rows still read.
func TestReadsFailForTranscriptOnlyMessagesTheyDoNotOpen(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	plain, encrypted := uuid.New(), uuid.New()
	writer := encryptedTranscripts(t, f.store, f.project)
	f.insert(t, NewTranscripts(f.store), plain)
	f.insert(t, writer, encrypted)
	_, err := fixturerepo.New(f.db).SetContent(ctx, "", plain, project(f.project))
	require.NoError(t, err)
	_, err = fixturerepo.New(f.db).SetToolCalls(ctx, nil, plain, project(f.project))
	require.NoError(t, err)

	for name, transcripts := range map[string]*Transcripts{"plaintext": NewTranscripts(f.store), "no store": nil} {
		rows, err := transcripts.ListEvaluationMessages(ctx, f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{plain}})
		require.NoError(t, err, name)
		require.Len(t, rows, 1, name)

		rows, err = transcripts.ListEvaluationMessages(ctx, f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{plain, encrypted}})
		require.ErrorIs(t, err, ErrTranscriptNotOpened, name)
		// The refusal names only the transcript-only message; the plaintext
		// row is still served.
		var unreadable *UnreadableMessagesError
		require.ErrorAs(t, err, &unreadable, name)
		require.ErrorIs(t, unreadable.For(encrypted), ErrTranscriptNotOpened, name)
		require.Len(t, rows, 1, name)
		require.Equal(t, plain, rows[0].ID, name)
	}

	rows, err := writer.ListEvaluationMessages(ctx, f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{encrypted}})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "sensitive example", rows[0].Content)
}

// Only encrypted mode leaves a body in the transcript alone; plaintext and
// shadow mode keep it in the columns.
func TestHasTranscriptOnlyMessagesFindsEncryptedModeWrites(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	plain, shadow, encrypted := uuid.New(), uuid.New(), uuid.New()
	encryptedWriter := encryptedTranscripts(t, f.store, f.project)
	f.insert(t, NewTranscripts(f.store), plain)
	f.insert(t, shadowTranscripts(t, f.store, f.project), shadow)
	f.insert(t, encryptedWriter, encrypted)
	for id, want := range map[uuid.UUID]bool{plain: false, shadow: false, encrypted: true} {
		found, err := HasTranscriptOnlyMessages(ctx, f.db, f.project, []uuid.UUID{id})
		require.NoError(t, err)
		require.Equal(t, want, found, id)
	}
}

// A process that still keeps a project in shadow mode, while writers already
// keep it in encrypted mode, loads an empty row beside a sealed transcript.
// Reads and updates serve the transcript, the only copy of the body, instead
// of treating it as stale and serving the empty row.
func TestShadowServesTranscriptOfEncryptedWrites(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	id := uuid.New()
	f.insert(t, encryptedTranscripts(t, f.store, f.project), id)
	shadow := shadowTranscripts(t, f.store, f.project)
	require.Equal(t, ModeShadow, shadow.Mode(t.Context(), f.db, f.project))

	rows, err := shadow.ListEvaluationMessages(ctx, f.db, ListEvaluationMessagesParams{OpenTranscripts: true, ProjectID: f.project, OrganizationID: f.org, MessageIds: []uuid.UUID{id}})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "sensitive example", rows[0].Content)

	var seen string
	_, err = f.updateBody(t, shadow, f.chat, id, func(m *chatrepo.ChatMessage) error {
		seen = m.Content
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "sensitive example", seen)
}

// A read that loads only some fields decides whether a transcript is the only
// copy of a body from the whole stored row. A writer that bypasses the store
// and clears a sealed message's text, keeping content_raw, must not get the
// old text back from the judge window, while a genuinely transcript-only
// message still serves its transcript.
func TestProjectionsDecideTranscriptOnlyFromTheWholeRow(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	shadow := shadowTranscripts(t, f.store, f.project)
	cleared, encrypted := uuid.New(), uuid.New()
	f.insert(t, shadow, cleared)
	f.insert(t, encryptedTranscripts(t, f.store, f.project), encrypted)
	_, err := fixturerepo.New(f.db).SetContent(ctx, "", cleared, project(f.project))
	require.NoError(t, err)
	_, err = fixturerepo.New(f.db).SetJSONField(ctx, "content_raw", []byte("[]"), cleared, project(f.project))
	require.NoError(t, err)

	for id, want := range map[uuid.UUID]string{cleared: "", encrypted: "sensitive example"} {
		window, err := shadow.ListJudgeWindowMessages(ctx, f.db, JudgeWindowParams{AnchorID: id, ChatID: f.chat, ProjectID: f.project, OrganizationID: f.org})
		require.NoError(t, err)
		var got *JudgeWindowMessage
		for i := range window {
			if window[i].ID == id {
				got = &window[i]
			}
		}
		require.NotNil(t, got, id)
		require.Equal(t, want, got.Content, id)
	}
}

// An encrypted message whose only protected field is a storage error has no
// measured body. A shadow read still serves its transcript instead of the
// empty row. A reader that cannot open transcripts serves the empty row rather
// than refusing, because that row looks the same as a genuinely empty message
// sealed in shadow mode; refusing would fail such messages after a rollback to
// plaintext mode.
func TestStorageErrorOnlyEncryptedWrite(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	id := uuid.New()
	encrypted := encryptedTranscripts(t, f.store, f.project)
	tx, err := encrypted.Begin(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = encrypted.InsertChatMessages(ctx, tx, f.org, f.project, []chatrepo.CreateChatMessageParams{{
		ID: id, ChatID: f.chat, Role: "user", ProjectID: f.project,
		StorageError: pgtype.Text{String: "example upload failure", Valid: true},
		CreatedAt:    pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
	}})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))

	shadow := shadowTranscripts(t, f.store, f.project)
	rows, err := shadow.ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.True(t, rows[0].StorageError.Valid)
	require.Equal(t, "example upload failure", rows[0].StorageError.String)

	// A worker still in shadow mode keeps the only copy of the error.
	page, err := shadow.Backfill(ctx, f.org, f.project, uuid.Nil, uuid.Nil, 10)
	require.NoError(t, err)
	require.Equal(t, BackfillPage{After: id, Passed: 1}, page)
	rows, err = shadow.ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Equal(t, "example upload failure", rows[0].StorageError.String)

	rows, err = NewTranscripts(f.store).ListLatestGenerationChatMessages(ctx, f.db, f.project, f.chat)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.False(t, rows[0].StorageError.Valid)
}

// A judge read that opens no transcript caps each body and its tool calls in
// SQL, so a large message is never transferred whole, and still detects a
// transcript-only message.
func TestJudgeWindowBoundsPlaintextInSQL(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	plaintext := NewTranscripts(f.store)
	encryptedWriter := encryptedTranscripts(t, f.store, f.project)
	big := uuid.New()
	f.insert(t, plaintext, big)
	_, err := fixturerepo.New(f.db).SetContent(ctx, strings.Repeat("é", 100_000), big, project(f.project))
	require.NoError(t, err)
	calls := make([]string, 50)
	for i := range calls {
		calls[i] = `{"id":"c","function":{"name":"` + strings.Repeat("n", 1000) + `","arguments":"` + strings.Repeat("a", 10_000) + `"}}`
	}
	_, err = fixturerepo.New(f.db).SetToolCalls(ctx, []byte("["+strings.Join(calls, ",")+"]"), big, project(f.project))
	require.NoError(t, err)

	rows, err := plainrepo.New(f.db).ListJudgeWindowMessages(ctx, plainrepo.ListJudgeWindowMessagesParams{OpenTranscripts: false, AnchorID: big, ChatID: f.chat, ProjectID: f.project, OrganizationID: f.org})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, judgeContentRunes, utf8.RuneCountInString(rows[0].Content))
	require.Less(t, len(rows[0].ToolCalls), 9*(judgeToolNameRunes+judgeArgumentsRunes+64))

	window, err := plaintext.ListJudgeWindowMessages(ctx, f.db, JudgeWindowParams{AnchorID: big, ChatID: f.chat, ProjectID: f.project, OrganizationID: f.org})
	require.NoError(t, err)
	require.Len(t, window, 1)
	var got []judgeCall
	require.NoError(t, json.Unmarshal([]byte(window[0].ToolCalls), &got))
	require.Len(t, got, judgeToolCalls)

	encrypted := uuid.New()
	f.insert(t, encryptedWriter, encrypted)
	_, err = plaintext.ListJudgeWindowMessages(ctx, f.db, JudgeWindowParams{AnchorID: encrypted, ChatID: f.chat, ProjectID: f.project, OrganizationID: f.org})
	require.ErrorIs(t, err, ErrTranscriptNotOpened)
}

// A process with an outdated plaintext mode, while writers already
// keep it in encrypted mode, matches search text against empty columns. The match would
// drop the transcript-only message and the search would look complete, so a
// text search fails instead; plaintext projects still search.
func TestSearchesFailForTranscriptOnlyProjectsTheyDoNotOpen(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	plaintext := NewTranscripts(f.store)
	encryptedWriter := encryptedTranscripts(t, f.store, f.project)
	chatSearch := ChatSearchParams{ProjectID: f.project, ChatID: f.chat, Generation: 0, Query: "sensitive", Cursor: "", ContextSize: 0, MatchLimit: 5}
	from := pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true}
	to := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true}
	platformSearch := func(pattern string) PlatformChatSearchParams {
		return PlatformChatSearchParams{
			Params: SearchPlatformChatMessagesParams{
				OpenTranscripts: false, ProjectID: f.project, OrganizationID: f.org, FromTime: from, ToTime: to,
				ChatIds: []uuid.UUID{}, OwnUserID: "", OwnedAgentIds: []uuid.UUID{}, OwnerUserID: "", Source: "", Pattern: pattern,
				ParticipantID: "", ParticipantProvider: "", HasCursor: false, OldestFirst: true,
				CursorAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, CursorID: uuid.Nil, RowLimit: 0,
			},
			Limit: 10, ScanBudget: 1000,
		}
	}

	f.insert(t, plaintext, uuid.New())
	page, err := plaintext.SearchChat(ctx, f.db, chatSearch)
	require.NoError(t, err)
	require.NotEmpty(t, page.Rows)
	_, err = plaintext.SearchPlatformChats(ctx, f.db, platformSearch("sensitive"))
	require.NoError(t, err)

	// A shadow-sealed message a writer cleared only in part, keeping
	// content_raw, still holds its body in the row and blocks no search.
	cleared := uuid.New()
	f.insert(t, shadowTranscripts(t, f.store, f.project), cleared)
	_, err = fixturerepo.New(f.db).SetContent(ctx, "", cleared, project(f.project))
	require.NoError(t, err)
	_, err = fixturerepo.New(f.db).SetJSONField(ctx, "content_raw", []byte("[]"), cleared, project(f.project))
	require.NoError(t, err)
	for _, field := range []string{"tool_calls", "tool_call_summaries"} {
		_, err = fixturerepo.New(f.db).SetJSONField(ctx, field, nil, cleared, project(f.project))
		require.NoError(t, err)
	}
	_, err = fixturerepo.New(f.db).SetStorageError(ctx, pgtype.Text{String: "", Valid: false}, cleared, project(f.project))
	require.NoError(t, err)
	page, err = plaintext.SearchChat(ctx, f.db, chatSearch)
	require.NoError(t, err)
	require.NotEmpty(t, page.Rows)
	_, err = plaintext.SearchPlatformChats(ctx, f.db, platformSearch("sensitive"))
	require.NoError(t, err)

	// A transcript-only message in another chat does not block this chat's search.
	other := uuid.New()
	_, err = fixturerepo.New(f.db).CreateChat(ctx, other, f.project, f.org)
	require.NoError(t, err)
	tx, err := encryptedWriter.Begin(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	_, err = encryptedWriter.InsertChatMessages(ctx, tx, f.org, f.project, []chatrepo.CreateChatMessageParams{{ID: uuid.New(), ChatID: other, Role: "user", ProjectID: f.project, Content: "sensitive elsewhere", CreatedAt: pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true}}})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	page, err = plaintext.SearchChat(ctx, f.db, chatSearch)
	require.NoError(t, err)
	require.NotEmpty(t, page.Rows)

	f.insert(t, encryptedWriter, uuid.New())
	_, err = plaintext.SearchChat(ctx, f.db, chatSearch)
	require.ErrorIs(t, err, ErrTranscriptNotOpened)
	_, err = plaintext.SearchPlatformChats(ctx, f.db, platformSearch("sensitive"))
	require.ErrorIs(t, err, ErrTranscriptNotOpened)
	_, err = plaintext.SearchPlatformChats(ctx, f.db, platformSearch(""))
	require.ErrorIs(t, err, ErrTranscriptNotOpened, "a search without a pattern loads every row, so the read guard refuses it")
}
