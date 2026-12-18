package transcriptstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
)

// side is one project of the twin fixture: the same conversation is written
// to a plaintext project and to an encrypted one, so every reader can be
// checked to serve the same result in both.
type side struct {
	project, chat uuid.UUID
	ids           []uuid.UUID
}

// replacements maps the encrypted side's identifiers to the plaintext side's,
// so a result from one compares equal to a result from the other.
func (s side) replacements(plain side) []string {
	pairs := []string{s.project.String(), plain.project.String(), s.chat.String(), plain.chat.String()}
	for i, id := range s.ids {
		pairs = append(pairs, id.String(), plain.ids[i].String())
	}
	return pairs
}

// twinMessage is one message of the twin conversation.
type twinMessage struct {
	role, content  string
	toolCalls, raw string
	toolCallID     string
}

// bigContent is over the 128 KiB cap of the Platform MCP chat tools.
var bigContent = strings.Repeat("x", platformBodyBytes) + " needle"

var twinConversation = []twinMessage{
	{role: "user", content: "Please list the files in /tmp"},
	{role: "assistant", toolCalls: `[{"id":"call_ls","type":"function","function":{"name":"ls","arguments":"{\"path\":\"/tmp\"}"}}]`},
	{role: "tool", content: "a.txt\nb.txt", toolCallID: "call_ls"},
	{role: "assistant", content: "Here are the files: a.txt and b.txt", raw: `{"text":"Here are the files"}`},
	{role: "user", content: ""},
	{role: "assistant", content: bigContent},
	{role: "user", content: "find the needle"},
}

// writeTwin writes the twin conversation to one side through
// InsertChatMessages, as ChatMessageWriter does.
func writeTwin(t *testing.T, f *fixture, transcripts *Transcripts, s side, base time.Time) {
	t.Helper()
	ctx := t.Context()
	params := make([]chatrepo.CreateChatMessageParams, len(twinConversation))
	for i, m := range twinConversation {
		params[i] = chatrepo.CreateChatMessageParams{
			ID: s.ids[i], ChatID: s.chat, Role: m.role, ProjectID: s.project,
			Content:   m.content,
			CreatedAt: pgtype.Timestamptz{Time: base.Add(time.Duration(i) * time.Second), InfinityModifier: pgtype.Finite, Valid: true},
		}
		if m.toolCalls != "" {
			params[i].ToolCalls = []byte(m.toolCalls)
		}
		if m.raw != "" {
			params[i].ContentRaw = []byte(m.raw)
		}
		if m.toolCallID != "" {
			params[i].ToolCallID = pgtype.Text{String: m.toolCallID, Valid: true}
		}
	}
	tx, err := transcripts.Begin(ctx, f.db, f.org, s.project)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	_, err = transcripts.InsertChatMessages(ctx, tx, f.org, s.project, params)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	_, err = fixturerepo.New(f.db).SetChatOwner(ctx, pgtype.Text{String: "owner", Valid: true}, s.chat)
	require.NoError(t, err)
}

// twinFixture writes the conversation to a plaintext project and an
// encrypted project of one organization.
func twinFixture(t *testing.T) (*fixture, *Transcripts, side, side) {
	t.Helper()
	f := setup(t, true)
	ctx := t.Context()
	encrypted := side{project: uuid.New(), chat: uuid.New(), ids: nil}
	_, err := fixturerepo.New(f.db).CreateOtherProject(ctx, encrypted.project, f.org)
	require.NoError(t, err)
	_, err = fixturerepo.New(f.db).CreateChat(ctx, encrypted.chat, encrypted.project, f.org)
	require.NoError(t, err)
	plain := side{project: f.project, chat: f.chat, ids: nil}
	for range twinConversation {
		plain.ids = append(plain.ids, uuid.New())
		encrypted.ids = append(encrypted.ids, uuid.New())
	}
	transcripts := encryptedTranscripts(t, f.store, encrypted.project)
	require.Equal(t, ModePlaintext, transcripts.Mode(t.Context(), f.db, plain.project))
	require.Equal(t, ModeEncrypted, transcripts.Mode(t.Context(), f.db, encrypted.project))
	base := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	writeTwin(t, f, transcripts, plain, base)
	writeTwin(t, f, transcripts, encrypted, base)
	return f, transcripts, plain, encrypted
}

// normalize renders a reader's result for comparison across the twins: it
// maps the encrypted side's identifiers to the plaintext side's, compares JSON
// fields by value (a transcript holds compact JSON, the jsonb column its own
// text form), and drops what legitimately differs: seq, which is global, the
// joined transcript, and scan progress, which only a chunked search reports.
func normalize(t *testing.T, v any, replacements []string) string {
	t.Helper()
	out, err := json.Marshal(toTree(reflect.ValueOf(v)))
	require.NoError(t, err)
	return strings.NewReplacer(replacements...).Replace(string(out))
}

func volatileField(name string) bool {
	return name == "Seq" || name == "Scanned" || name == "NextCursor" || strings.HasSuffix(name, "TranscriptCiphertext") || strings.HasSuffix(name, "TranscriptCurrent") || strings.HasSuffix(name, "TranscriptBody")
}

func toTree(v reflect.Value) any {
	if !v.IsValid() {
		return nil
	}
	if v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil
		}
		return toTree(v.Elem())
	}
	if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
		if v.IsNil() {
			return nil
		}
		return jsonOrText(v.Bytes())
	}
	if v.CanInterface() {
		if s, ok := v.Interface().(fmt.Stringer); ok {
			return s.String()
		}
	}
	switch v.Kind() {
	case reflect.Struct:
		fields := map[string]any{}
		for i := range v.NumField() {
			name := v.Type().Field(i).Name
			if volatileField(name) {
				continue
			}
			fields[name] = toTree(v.Field(i))
		}
		return fields
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			return nil
		}
		items := make([]any, v.Len())
		for i := range v.Len() {
			items[i] = toTree(v.Index(i))
		}
		return items
	default:
		return fmt.Sprint(v)
	}
}

// jsonOrText compares JSON by value, keeping big numbers exact.
func jsonOrText(b []byte) string {
	if !json.Valid(b) {
		return "text:" + string(b)
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "text:" + string(b)
	}
	out, err := json.Marshal(value)
	if err != nil {
		return "text:" + string(b)
	}
	return "json:" + string(out)
}

// Every reader serves an encrypted project exactly what it serves a plaintext
// project holding the same conversation, although the encrypted project's
// plaintext columns are empty: bodies come from the transcript, and counts,
// sizes, size caps, empty-prompt filters and tool-call lookups come from the
// metadata every write stores.
func TestEncryptedModeReadsMatchPlaintext(t *testing.T) {
	t.Parallel()
	f, transcripts, plain, encrypted := twinFixture(t)
	ctx := t.Context()
	fixtures := fixturerepo.New(f.db)

	for i, id := range encrypted.ids {
		snapshot, err := fixtures.MessageSnapshot(ctx, id, project(encrypted.project))
		require.NoError(t, err)
		for _, want := range []string{`"content": ""`, `"content_raw": null`, `"tool_calls": null`, `"tool_outcome_notes": null`, `"tool_call_summaries": null`, `"storage_error": null`} {
			require.Contains(t, snapshot, want, "message %d: the plaintext body columns are empty", i)
		}
		plainMeta, err := fixtures.MessageMetadata(ctx, plain.ids[i])
		require.NoError(t, err)
		encryptedMeta, err := fixtures.MessageMetadata(ctx, id)
		require.NoError(t, err)
		require.Equal(t, plainMeta, encryptedMeta, "message %d: metadata measures the same body", i)
	}

	from := pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true}
	to := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true}
	platformSearch := func(s side, pattern string) (any, error) {
		return transcripts.SearchPlatformChats(ctx, f.db, PlatformChatSearchParams{
			Params: SearchPlatformChatMessagesParams{
				OpenTranscripts: false, ProjectID: s.project, OrganizationID: f.org, FromTime: from, ToTime: to,
				ChatIds: []uuid.UUID{}, OwnUserID: "", OwnedAgentIds: []uuid.UUID{}, OwnerUserID: "", Source: "", Pattern: pattern,
				ParticipantID: "", ParticipantProvider: "", HasCursor: false, OldestFirst: true,
				CursorAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, CursorID: uuid.Nil, RowLimit: 0,
			},
			Limit: 10, ScanBudget: 1000,
		})
	}
	evaluationHistory := func(s side, budget int64) (any, error) {
		targets, err := transcripts.ListEvaluationMessages(ctx, f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: s.project, OrganizationID: f.org, MessageIds: []uuid.UUID{s.ids[6]}})
		if err != nil {
			return nil, err
		}
		if len(targets) != 1 {
			return nil, fmt.Errorf("want one evaluation target, got %d", len(targets))
		}
		target := targets[0]
		return transcripts.ListEvaluationHistory(ctx, f.db, ListEvaluationHistoryParams{OpenTranscripts: false, ProjectID: s.project, OrganizationID: f.org, ChatID: s.chat, Generation: 0, TargetID: target.ID, TargetCreatedAt: target.CreatedAt, TargetSeq: target.Seq, HistoryLimit: 10, ContentBudget: budget})
	}

	readers := map[string]func(s side) (any, error){
		"ListLatestGenerationChatMessages": func(s side) (any, error) {
			return transcripts.ListLatestGenerationChatMessages(ctx, f.db, s.project, s.chat)
		},
		"ListChatMessagesByGeneration": func(s side) (any, error) {
			return transcripts.ListChatMessagesByGeneration(ctx, f.db, s.project, s.chat, 0)
		},
		"ListChatMessagesAfterPage": func(s side) (any, error) {
			return transcripts.ListChatMessagesAfterPage(ctx, f.db, ChatPageParams{ProjectID: s.project, ChatID: s.chat, Generation: 0, Cursor: pgtype.Int8{Int64: 0, Valid: false}, Limit: 3})
		},
		"ListChatMessagesBeforePage": func(s side) (any, error) {
			return transcripts.ListChatMessagesBeforePage(ctx, f.db, ChatPageParams{ProjectID: s.project, ChatID: s.chat, Generation: 0, Cursor: pgtype.Int8{Int64: 0, Valid: false}, Limit: 3})
		},
		"ListRiskWindowedMessages": func(s side) (any, error) {
			return transcripts.ListRiskWindowedMessages(ctx, f.db, RiskWindowParams{ProjectID: s.project, ChatID: s.chat, Generation: 0, ContextSize: 1, RiskMessageIDs: []uuid.UUID{s.ids[2]}, RiskContentPartIDs: []uuid.UUID{}})
		},
		"SearchChat": func(s side) (any, error) {
			return transcripts.SearchChat(ctx, f.db, ChatSearchParams{ProjectID: s.project, ChatID: s.chat, Generation: 0, Query: "needle", Cursor: "", ContextSize: 1, MatchLimit: 10})
		},
		"GetChatEntryTotals": func(s side) (any, error) {
			return transcripts.GetChatEntryTotals(ctx, f.db, GetChatEntryTotalsParams{RiskMessageIds: []uuid.UUID{s.ids[2]}, ChatID: s.chat, ProjectID: s.project, Generation: 0, RiskContentPartIds: []uuid.UUID{}})
		},
		"ListChatMessagesForMatch": func(s side) (any, error) {
			return transcripts.ListChatMessagesForMatch(ctx, f.db, s.project, s.chat, 0)
		},
		"GetKitProjectionMessage": func(s side) (any, error) {
			return transcripts.GetKitProjectionMessage(ctx, f.db, s.project, s.ids[3])
		},
		"GetToolCallSummaryContext": func(s side) (any, error) {
			return transcripts.GetToolCallSummaryContext(ctx, f.db, ToolCallSummaryContext{ProjectID: s.project, ChatID: s.chat, MessageID: s.ids[1], ToolCallID: "call_ls"})
		},
		"ListClaudeUserMessagesForPromptAttachmentParent": func(s side) (any, error) {
			return transcripts.ListClaudeUserMessagesForPromptAttachmentParent(ctx, f.db, s.project, s.chat)
		},
		"ListChatTranscriptMessagesPage": func(s side) (any, error) {
			return transcripts.ListChatTranscriptMessagesPage(ctx, f.db, TranscriptPageParams{ProjectID: s.project, ChatID: s.chat, CursorCreatedAt: pgtype.Timestamptz{Valid: false}, CursorSeq: pgtype.Int8{Valid: false}, CursorID: uuid.NullUUID{Valid: false}, Limit: 10})
		},
		"ListMessageContents": func(s side) (any, error) {
			rows, err := transcripts.ListMessageContents(ctx, f.db, s.project, s.ids)
			slices.SortFunc(rows, func(a, b ListMessageContentsRow) int { return a.CreatedAt.Time.Compare(b.CreatedAt.Time) })
			return rows, err
		},
		"GetChatMessageForUnmask": func(s side) (any, error) {
			return transcripts.GetChatMessageForUnmask(ctx, f.db, s.project, s.ids[1])
		},
		"ListJudgeWindowMessages": func(s side) (any, error) {
			return transcripts.ListJudgeWindowMessages(ctx, f.db, JudgeWindowParams{AnchorID: s.ids[3], ChatID: s.chat, ProjectID: s.project, OrganizationID: f.org})
		},
		"SearchPlatformChats with a pattern": func(s side) (any, error) {
			return platformSearch(s, "%needle%")
		},
		"SearchPlatformChats without a pattern": func(s side) (any, error) {
			return platformSearch(s, "")
		},
		"ListPlatformChatMessages": func(s side) (any, error) {
			return transcripts.ListPlatformChatMessages(ctx, f.db, ListPlatformChatMessagesParams{ProjectID: s.project, OpenTranscripts: false, OrganizationID: f.org, MessageID: uuid.NullUUID{Valid: false}, ChatID: s.chat, ContextSize: 10, FollowingLimit: 10})
		},
		"ListOwnedChatTranscriptMessagesForRecall": func(s side) (any, error) {
			return transcripts.ListOwnedChatTranscriptMessagesForRecall(ctx, f.db, ListOwnedChatTranscriptMessagesForRecallParams{OpenTranscripts: false, ChatID: s.chat, ProjectID: project(s.project), OrganizationID: f.org, UserID: "owner", RowLimit: 10})
		},
		"ListEvaluationMessages": func(s side) (any, error) {
			rows, err := transcripts.ListEvaluationMessages(ctx, f.db, ListEvaluationMessagesParams{OpenTranscripts: false, ProjectID: s.project, OrganizationID: f.org, MessageIds: s.ids})
			slices.SortFunc(rows, func(a, b ListEvaluationMessagesRow) int { return a.CreatedAt.Time.Compare(b.CreatedAt.Time) })
			return rows, err
		},
		"ListEvaluationHistory": func(s side) (any, error) {
			return evaluationHistory(s, 1<<30)
		},
		"ListEvaluationHistory over budget": func(s side) (any, error) {
			return evaluationHistory(s, 1000)
		},
	}
	replacements := encrypted.replacements(plain)
	for name, read := range readers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want, err := read(plain)
			require.NoError(t, err)
			got, err := read(encrypted)
			require.NoError(t, err)
			require.Equal(t, normalize(t, want, nil), normalize(t, got, replacements))
		})
	}

	// The derived results the comparison relies on are the expected ones, so
	// the plaintext side is not equally wrong.
	totals, err := transcripts.GetChatEntryTotals(ctx, f.db, GetChatEntryTotalsParams{RiskMessageIds: []uuid.UUID{encrypted.ids[2]}, ChatID: encrypted.chat, ProjectID: encrypted.project, Generation: 0, RiskContentPartIds: []uuid.UUID{}})
	require.NoError(t, err)
	require.Equal(t, GetChatEntryTotalsRow{Total: 7, UserMessages: 3, AssistantMessages: 2, ToolCalls: 1, ToolResults: 1, RiskFindings: 1}, totals)
	parents, err := transcripts.ListClaudeUserMessagesForPromptAttachmentParent(ctx, f.db, encrypted.project, encrypted.chat)
	require.NoError(t, err)
	require.Len(t, parents, 2, "the empty prompt is skipped")
	require.Equal(t, "find the needle", parents[0].Content)
	read, err := transcripts.ListPlatformChatMessages(ctx, f.db, ListPlatformChatMessagesParams{ProjectID: encrypted.project, OpenTranscripts: false, OrganizationID: f.org, MessageID: uuid.NullUUID{UUID: encrypted.ids[5], Valid: true}, ChatID: encrypted.chat, ContextSize: 0, FollowingLimit: 1})
	require.NoError(t, err)
	require.Len(t, read, 1)
	require.True(t, read[0].ContentOversized, "the cap comes from the metadata, not the empty column")
	require.Empty(t, read[0].Content, "and the opened transcript is blanked by it")
	found, err := transcripts.SearchPlatformChats(ctx, f.db, PlatformChatSearchParams{
		Params: SearchPlatformChatMessagesParams{
			OpenTranscripts: false, ProjectID: encrypted.project, OrganizationID: f.org, FromTime: from, ToTime: to,
			ChatIds: []uuid.UUID{}, OwnUserID: "", OwnedAgentIds: []uuid.UUID{}, OwnerUserID: "", Source: "", Pattern: "%needle%",
			ParticipantID: "", ParticipantProvider: "", HasCursor: false, OldestFirst: true,
			CursorAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, CursorID: uuid.Nil, RowLimit: 0,
		},
		Limit: 10, ScanBudget: 1000,
	})
	require.NoError(t, err)
	require.Len(t, found.Rows, 1, "the oversized message is neither matched nor returned")
	require.Equal(t, encrypted.ids[6], found.Rows[0].ID)
	history, err := evaluationHistory(encrypted, 1000)
	require.NoError(t, err)
	rows, ok := history.([]ListEvaluationHistoryRow)
	require.True(t, ok)
	tooLarge := 0
	for _, row := range rows {
		if row.ContentTooLarge {
			tooLarge++
			require.Empty(t, row.Content, "a body over budget is blanked")
		}
	}
	require.Positive(t, tooLarge, "the budget is measured from metadata, not the empty columns")
}

// The SQL text match reads the plaintext columns, so it refuses an encrypted
// project instead of finding nothing in the empty columns.
func TestEncryptedModeRefusesSQLTextMatch(t *testing.T) {
	t.Parallel()
	f, transcripts, _, encrypted := twinFixture(t)
	ctx := t.Context()
	_, err := transcripts.ListSearchWindowedMessages(ctx, f.db, SearchWindowParams{ProjectID: encrypted.project, ChatID: encrypted.chat, Generation: 0, Query: "needle", MatchLimit: 10, ContextSize: 1})
	require.ErrorIs(t, err, ErrUnsupported)
	_, err = transcripts.SearchPlatformChatMessages(ctx, f.db, SearchPlatformChatMessagesParams{
		OpenTranscripts: false, ProjectID: encrypted.project, OrganizationID: f.org,
		FromTime: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), InfinityModifier: pgtype.Finite, Valid: true}, ToTime: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), InfinityModifier: pgtype.Finite, Valid: true},
		ChatIds: []uuid.UUID{}, OwnUserID: "", OwnedAgentIds: []uuid.UUID{}, OwnerUserID: "", Source: "", Pattern: "%needle%",
		ParticipantID: "", ParticipantProvider: "", HasCursor: false, OldestFirst: true,
		CursorAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, CursorID: uuid.Nil, RowLimit: 10,
	})
	require.ErrorIs(t, err, ErrUnsupported)
}

// A correlated promotion returns the stored body in every mode: from the
// columns in plaintext mode, from the transcript in encrypted mode.
func TestEncryptedModeCorrelatedPromotionServesTheTranscript(t *testing.T) {
	t.Parallel()
	f, transcripts, plain, encrypted := twinFixture(t)
	ctx := t.Context()
	upsert := func(s side, source string) chatrepo.UpsertCorrelatedChatMessageRow {
		t.Helper()
		params := chatrepo.UpsertCorrelatedChatMessageParams{
			ID: uuid.New(), ChatID: s.chat, Role: "user", ProjectID: s.project,
			Content: "first turn", ToolCalls: []byte(`[{"id":"call_a"}]`),
			ExternalMessageID: pgtype.Text{String: "turn-1", Valid: true},
			Source:            pgtype.Text{String: source, Valid: true},
			CreatedAt:         pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
		}
		tx, err := transcripts.Begin(ctx, f.db, f.org, s.project)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(context.Background()) }()
		stored, found, err := transcripts.UpsertCorrelatedChatMessage(ctx, tx, f.org, s.project, params)
		require.NoError(t, err)
		require.True(t, found)
		require.NoError(t, tx.Commit(ctx))
		return stored
	}
	for _, s := range []side{plain, encrypted} {
		inserted := upsert(s, "litellm")
		require.True(t, inserted.Inserted)
		promoted := upsert(s, "codex")
		require.False(t, promoted.Inserted)
		require.Equal(t, inserted.ID, promoted.ID)
		require.Equal(t, "first turn", promoted.Content)
		require.JSONEq(t, `[{"id":"call_a"}]`, string(promoted.ToolCalls))
	}
}

// A process with an outdated mode sees the project as
// plaintext. A promotion of a message whose body is only in its transcript
// fails there, instead of returning the empty columns as the body.
func TestPlaintextCorrelatedPromotionRefusesTranscriptOnlyBody(t *testing.T) {
	t.Parallel()
	f, transcripts, _, encrypted := twinFixture(t)
	ctx := t.Context()
	outdated := NewTranscripts(f.store)
	upsert := func(transcripts *Transcripts, source string) (chatrepo.UpsertCorrelatedChatMessageRow, error) {
		t.Helper()
		params := chatrepo.UpsertCorrelatedChatMessageParams{
			ID: uuid.New(), ChatID: encrypted.chat, Role: "user", ProjectID: encrypted.project,
			Content: "first turn", ToolCalls: []byte(`[{"id":"call_a"}]`),
			ExternalMessageID: pgtype.Text{String: "turn-1", Valid: true},
			Source:            pgtype.Text{String: source, Valid: true},
			CreatedAt:         pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
		}
		tx, err := transcripts.Begin(ctx, f.db, f.org, encrypted.project)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(context.Background()) }()
		stored, _, err := transcripts.UpsertCorrelatedChatMessage(ctx, tx, f.org, encrypted.project, params)
		if err != nil {
			return stored, err
		}
		require.NoError(t, tx.Commit(ctx))
		return stored, nil
	}
	inserted, err := upsert(transcripts, "litellm")
	require.NoError(t, err)
	require.True(t, inserted.Inserted)

	_, err = upsert(outdated, "codex")
	require.ErrorIs(t, err, ErrTranscriptNotOpened)

	promoted, err := upsert(transcripts, "codex")
	require.NoError(t, err, "the failed promotion rolled back")
	require.Equal(t, "first turn", promoted.Content)
}

// A process with an outdated mode sees the project as
// plaintext. An update of a message whose body is only in its transcript fails
// there: it would hand apply an empty body and rewrite the metadata from it,
// so every later read would serve the message as empty.
func TestPlaintextUpdateRefusesTranscriptOnlyBody(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	encrypted := encryptedTranscripts(t, f.store, f.project)
	outdated := NewTranscripts(f.store)
	id := uuid.New()
	f.insert(t, encrypted, id)

	applied := false
	_, err := f.updateBody(t, outdated, f.chat, id, func(m *chatrepo.ChatMessage) error {
		applied = true
		return summaryChange("new summary")(m)
	})
	require.ErrorIs(t, err, ErrTranscriptNotOpened)
	require.False(t, applied, "apply never sees the empty columns")

	_, err = outdated.GetKitProjectionMessage(ctx, f.db, f.project, id)
	require.ErrorIs(t, err, ErrTranscriptNotOpened, "the metadata still marks the body as transcript-only")
	opened, err := encrypted.GetKitProjectionMessage(ctx, f.db, f.project, id)
	require.NoError(t, err)
	require.Equal(t, "sensitive example", opened.Content)

	// A plaintext message still updates.
	plain := uuid.New()
	f.insert(t, outdated, plain)
	changed, err := f.updateBody(t, outdated, f.chat, plain, setNotes("note"))
	require.NoError(t, err)
	require.True(t, changed)
}
