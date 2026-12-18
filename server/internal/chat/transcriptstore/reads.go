package transcriptstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/plainrepo"
)

// DBTX is what every read accepts: a pool, a connection or a transaction.
type DBTX = plainrepo.DBTX

// The methods below are the only way to read the plaintext transcript columns
// of chat_messages. Each one runs its query from internal/plainrepo, then opens
// the transcripts that came back with it for projects that keep them. A nil
// *Transcripts reads plaintext for every project.

func chatMessageBody(m *chatrepo.ChatMessage) bodyRefs {
	return bodyOf(m.ID, contentField(&m.Content), contentRawField(&m.ContentRaw), toolCallsField(&m.ToolCalls), toolOutcomeNotesField(&m.ToolOutcomeNotes), toolCallSummariesField(&m.ToolCallSummaries), storageErrorField(&m.StorageError))
}

// chatMessages converts embedded rows to the chat repo model and opens them.
// row returns the i-th message with the transcript its query joined.
func (t *Transcripts) chatMessages(ctx context.Context, db DBTX, projectID uuid.UUID, reader string, n int, row func(int) (plainrepo.ChatMessage, pgtype.Text, bool, int32)) ([]chatrepo.ChatMessage, error) {
	messages := make([]chatrepo.ChatMessage, n)
	joined := make([]joinedRow, n)
	for i := range n {
		m, ciphertext, current, transcriptBody := row(i)
		messages[i] = chatrepo.ChatMessage(m)
		joined[i] = newJoinedRow(chatMessageBody(&messages[i]), messages[i].ChatID, ciphertext, current, transcriptBody)
	}
	if err := t.openChatMessages(ctx, db, projectID, reader, joined); err != nil {
		return nil, err
	}
	return messages, nil
}

// ListLatestGenerationChatMessages returns a chat's latest-generation
// messages, oldest first.
func (t *Transcripts) ListLatestGenerationChatMessages(ctx context.Context, db DBTX, projectID, chatID uuid.UUID) ([]chatrepo.ChatMessage, error) {
	rows, err := plainrepo.New(db).ListLatestGenerationChatMessages(ctx, plainrepo.ListLatestGenerationChatMessagesParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, projectID), ChatID: chatID, ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list latest generation chat messages: %w", err)
	}
	return t.chatMessages(ctx, db, projectID, "ListLatestGenerationChatMessages", len(rows), func(i int) (plainrepo.ChatMessage, pgtype.Text, bool, int32) {
		return rows[i].ChatMessage, rows[i].TranscriptCiphertext, rows[i].TranscriptCurrent, rows[i].TranscriptBody
	})
}

// ListChatMessagesByGeneration returns one pinned generation's messages,
// oldest first.
func (t *Transcripts) ListChatMessagesByGeneration(ctx context.Context, db DBTX, projectID, chatID uuid.UUID, generation int32) ([]chatrepo.ChatMessage, error) {
	rows, err := plainrepo.New(db).ListChatMessagesByGeneration(ctx, plainrepo.ListChatMessagesByGenerationParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, projectID), ChatID: chatID, ProjectID: projectID, Generation: generation})
	if err != nil {
		return nil, fmt.Errorf("list chat messages by generation: %w", err)
	}
	return t.chatMessages(ctx, db, projectID, "ListChatMessagesByGeneration", len(rows), func(i int) (plainrepo.ChatMessage, pgtype.Text, bool, int32) {
		return rows[i].ChatMessage, rows[i].TranscriptCiphertext, rows[i].TranscriptCurrent, rows[i].TranscriptBody
	})
}

// ChatPageParams selects one keyset page of a chat generation for
// ListChatMessagesAfterPage and ListChatMessagesBeforePage. A NULL Cursor
// returns the oldest (after) or newest (before) page.
type ChatPageParams struct {
	ProjectID  uuid.UUID
	ChatID     uuid.UUID
	Generation int32
	Cursor     pgtype.Int8
	Limit      int32
}

// ListChatMessagesAfterPage returns messages after the cursor, oldest first.
func (t *Transcripts) ListChatMessagesAfterPage(ctx context.Context, db DBTX, page ChatPageParams) ([]chatrepo.ChatMessage, error) {
	rows, err := plainrepo.New(db).ListChatMessagesAfterPage(ctx, plainrepo.ListChatMessagesAfterPageParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, page.ProjectID), ChatID: page.ChatID, ProjectID: page.ProjectID, Generation: page.Generation, AfterSeq: page.Cursor, Lim: page.Limit})
	if err != nil {
		return nil, fmt.Errorf("list chat messages after page: %w", err)
	}
	return t.chatMessages(ctx, db, page.ProjectID, "ListChatMessagesAfterPage", len(rows), func(i int) (plainrepo.ChatMessage, pgtype.Text, bool, int32) {
		return rows[i].ChatMessage, rows[i].TranscriptCiphertext, rows[i].TranscriptCurrent, rows[i].TranscriptBody
	})
}

// ListChatMessagesBeforePage returns messages before the cursor, newest first.
func (t *Transcripts) ListChatMessagesBeforePage(ctx context.Context, db DBTX, page ChatPageParams) ([]chatrepo.ChatMessage, error) {
	rows, err := plainrepo.New(db).ListChatMessagesBeforePage(ctx, plainrepo.ListChatMessagesBeforePageParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, page.ProjectID), ChatID: page.ChatID, ProjectID: page.ProjectID, Generation: page.Generation, BeforeSeq: page.Cursor, Lim: page.Limit})
	if err != nil {
		return nil, fmt.Errorf("list chat messages before page: %w", err)
	}
	return t.chatMessages(ctx, db, page.ProjectID, "ListChatMessagesBeforePage", len(rows), func(i int) (plainrepo.ChatMessage, pgtype.Text, bool, int32) {
		return rows[i].ChatMessage, rows[i].TranscriptCiphertext, rows[i].TranscriptCurrent, rows[i].TranscriptBody
	})
}

// ListRiskWindowedMessagesRow is one message of the risk-only chat view.
type ListRiskWindowedMessagesRow = plainrepo.ListRiskWindowedMessagesRow

// RiskWindowParams selects the risk-only view: every message within ContextSize
// positions of a flagged message or of a prompt whose attachment is flagged.
type RiskWindowParams struct {
	ProjectID          uuid.UUID
	ChatID             uuid.UUID
	Generation         int32
	ContextSize        int64
	RiskMessageIDs     []uuid.UUID
	RiskContentPartIDs []uuid.UUID
}

// ListRiskWindowedMessages returns the risk-only view, oldest first.
func (t *Transcripts) ListRiskWindowedMessages(ctx context.Context, db DBTX, w RiskWindowParams) ([]ListRiskWindowedMessagesRow, error) {
	rows, err := plainrepo.New(db).ListRiskWindowedMessages(ctx, plainrepo.ListRiskWindowedMessagesParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, w.ProjectID), ContextSize: w.ContextSize, ChatID: w.ChatID, ProjectID: w.ProjectID, Generation: w.Generation, RiskContentPartIds: w.RiskContentPartIDs, RiskMessageIds: w.RiskMessageIDs})
	if err != nil {
		return nil, fmt.Errorf("list risk windowed messages: %w", err)
	}
	joined := make([]joinedRow, len(rows))
	for i := range rows {
		r := &rows[i]
		joined[i] = newJoinedRow(bodyOf(r.ID, contentField(&r.Content), contentRawField(&r.ContentRaw), toolCallsField(&r.ToolCalls), toolOutcomeNotesField(&r.ToolOutcomeNotes), toolCallSummariesField(&r.ToolCallSummaries), storageErrorField(&r.StorageError)), r.ChatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody)
	}
	if err := t.openChatMessages(ctx, db, w.ProjectID, "ListRiskWindowedMessages", joined); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListSearchWindowedMessagesRow is one message of the chat search view.
type ListSearchWindowedMessagesRow = plainrepo.ListSearchWindowedMessagesRow

// SearchWindowParams selects the search view: messages whose text matches Query,
// up to MatchLimit matches, each with ContextSize messages around it.
type SearchWindowParams struct {
	ProjectID   uuid.UUID
	ChatID      uuid.UUID
	Generation  int32
	Query       string
	MatchLimit  int32
	ContextSize int64
}

// ListSearchWindowedMessages returns the search view, oldest first. Its query
// matches the plaintext columns, which are empty in encrypted mode, so it
// refuses an encrypted project; SearchChat scans those in Go.
func (t *Transcripts) ListSearchWindowedMessages(ctx context.Context, db DBTX, w SearchWindowParams) ([]ListSearchWindowedMessagesRow, error) {
	if !t.bodiesInColumns(ctx, db, w.ProjectID) {
		return nil, fmt.Errorf("list search windowed messages: %w: search an encrypted project with SearchChat", ErrUnsupported)
	}
	rows, err := plainrepo.New(db).ListSearchWindowedMessages(ctx, plainrepo.ListSearchWindowedMessagesParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, w.ProjectID), ContextSize: w.ContextSize, ChatID: w.ChatID, ProjectID: w.ProjectID, Generation: w.Generation, Query: w.Query, MatchLimit: w.MatchLimit})
	if err != nil {
		return nil, fmt.Errorf("list search windowed messages: %w", err)
	}
	joined := make([]joinedRow, len(rows))
	for i := range rows {
		r := &rows[i]
		joined[i] = newJoinedRow(bodyOf(r.ID, contentField(&r.Content), contentRawField(&r.ContentRaw), toolCallsField(&r.ToolCalls), toolOutcomeNotesField(&r.ToolOutcomeNotes), toolCallSummariesField(&r.ToolCallSummaries), storageErrorField(&r.StorageError)), r.ChatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody)
	}
	if err := t.openChatMessages(ctx, db, w.ProjectID, "ListSearchWindowedMessages", joined); err != nil {
		return nil, err
	}
	return rows, nil
}

// GetChatEntryTotalsParams selects a generation and its risk anchors.
type GetChatEntryTotalsParams = plainrepo.GetChatEntryTotalsParams

// GetChatEntryTotalsRow counts a generation's trace entries by kind.
type GetChatEntryTotalsRow = plainrepo.GetChatEntryTotalsRow

// GetChatEntryTotals counts a generation's trace entries. It returns no
// message body. Whether a message carries tool calls comes from its metadata,
// not its plaintext, so the totals hold in encrypted mode.
func (t *Transcripts) GetChatEntryTotals(ctx context.Context, db DBTX, params GetChatEntryTotalsParams) (GetChatEntryTotalsRow, error) {
	row, err := plainrepo.New(db).GetChatEntryTotals(ctx, params)
	if err != nil {
		return row, fmt.Errorf("get chat entry totals: %w", err)
	}
	return row, nil
}

// ListChatMessagesForMatchRow is one stored message the capture matcher
// compares an incoming transcript against.
type ListChatMessagesForMatchRow = plainrepo.ListChatMessagesForMatchRow

// ListChatMessagesForMatch returns a generation's messages for transcript
// matching, oldest first.
func (t *Transcripts) ListChatMessagesForMatch(ctx context.Context, db DBTX, projectID, chatID uuid.UUID, generation int32) ([]ListChatMessagesForMatchRow, error) {
	rows, err := plainrepo.New(db).ListChatMessagesForMatch(ctx, plainrepo.ListChatMessagesForMatchParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, projectID), ChatID: chatID, ProjectID: projectID, Generation: generation})
	if err != nil {
		return nil, fmt.Errorf("list chat messages for match: %w", err)
	}
	joined := make([]joinedRow, len(rows))
	for i := range rows {
		r := &rows[i]
		joined[i] = newJoinedRow(bodyOf(r.ID, contentField(&r.Content), toolCallsField(&r.ToolCalls)), chatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody)
	}
	if err := t.openChatMessages(ctx, db, projectID, "ListChatMessagesForMatch", joined); err != nil {
		return nil, err
	}
	return rows, nil
}

// GetKitProjectionMessage returns one message of a project, or
// pgx.ErrNoRows (wrapped) when it does not exist.
func (t *Transcripts) GetKitProjectionMessage(ctx context.Context, db DBTX, projectID, messageID uuid.UUID) (chatrepo.ChatMessage, error) {
	row, err := plainrepo.New(db).GetKitProjectionMessage(ctx, plainrepo.GetKitProjectionMessageParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, projectID), ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, ID: messageID})
	if err != nil {
		return chatrepo.ChatMessage{}, fmt.Errorf("get kit projection message: %w", err)
	}
	messages, err := t.chatMessages(ctx, db, projectID, "GetKitProjectionMessage", 1, func(int) (plainrepo.ChatMessage, pgtype.Text, bool, int32) {
		return row.ChatMessage, row.TranscriptCiphertext, row.TranscriptCurrent, row.TranscriptBody
	})
	if err != nil {
		return chatrepo.ChatMessage{}, err
	}
	return messages[0], nil
}

// ToolCallSummaryContext selects an assistant message and one of its tool
// calls, by provider tool-call ID.
type ToolCallSummaryContext struct {
	ProjectID  uuid.UUID
	ChatID     uuid.UUID
	MessageID  uuid.UUID
	ToolCallID string
}

// GetToolCallSummaryContextRow is an assistant message's tool calls and
// summaries with the body of the first matching tool result.
type GetToolCallSummaryContextRow = plainrepo.GetToolCallSummaryContextRow

// GetToolCallSummaryContext loads what summarizing one tool call needs.
func (t *Transcripts) GetToolCallSummaryContext(ctx context.Context, db DBTX, c ToolCallSummaryContext) (GetToolCallSummaryContextRow, error) {
	row, err := plainrepo.New(db).GetToolCallSummaryContext(ctx, plainrepo.GetToolCallSummaryContextParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, c.ProjectID), ToolCallID: pgtype.Text{String: c.ToolCallID, Valid: true}, MessageID: c.MessageID, ChatID: c.ChatID, ProjectID: c.ProjectID})
	if err != nil {
		return GetToolCallSummaryContextRow{}, fmt.Errorf("get tool call summary context: %w", err)
	}
	joined := []joinedRow{
		newJoinedRow(bodyOf(c.MessageID, toolCallsField(&row.ToolCalls), toolCallSummariesField(&row.ToolCallSummaries)), row.ChatID, row.CallsTranscriptCiphertext, row.CallsTranscriptCurrent, row.CallsTranscriptBody),
		newJoinedRow(bodyOf(row.ResultMessageID, contentField(&row.ResultContent)), row.ChatID, row.ResultTranscriptCiphertext, row.ResultTranscriptCurrent, row.ResultTranscriptBody),
	}
	if err := t.openChatMessages(ctx, db, c.ProjectID, "GetToolCallSummaryContext", joined); err != nil {
		// Never hand back the plaintext that failed the check.
		return GetToolCallSummaryContextRow{}, err
	}
	return row, nil
}

// ListClaudeUserMessagesForPromptAttachmentParentRow is one non-empty user
// prompt of a chat.
type ListClaudeUserMessagesForPromptAttachmentParentRow = plainrepo.ListClaudeUserMessagesForPromptAttachmentParentRow

// ListClaudeUserMessagesForPromptAttachmentParent returns a chat's non-empty
// user prompts, newest first. Whether a prompt is empty comes from its
// metadata, not its plaintext, so it holds in encrypted mode.
func (t *Transcripts) ListClaudeUserMessagesForPromptAttachmentParent(ctx context.Context, db DBTX, projectID, chatID uuid.UUID) ([]ListClaudeUserMessagesForPromptAttachmentParentRow, error) {
	rows, err := plainrepo.New(db).ListClaudeUserMessagesForPromptAttachmentParent(ctx, plainrepo.ListClaudeUserMessagesForPromptAttachmentParentParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, projectID), ChatID: chatID, ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list claude user messages for prompt attachment parent: %w", err)
	}
	joined := make([]joinedRow, len(rows))
	for i := range rows {
		r := &rows[i]
		joined[i] = newJoinedRow(bodyOf(r.ID, contentField(&r.Content)), chatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody)
	}
	if err := t.openChatMessages(ctx, db, projectID, "ListClaudeUserMessagesForPromptAttachmentParent", joined); err != nil {
		return nil, err
	}
	return rows, nil
}

// TranscriptPageParams selects one keyset page of a chat, newest first. A NULL
// CursorCreatedAt returns the newest page.
type TranscriptPageParams struct {
	ProjectID       uuid.UUID
	ChatID          uuid.UUID
	CursorCreatedAt pgtype.Timestamptz
	CursorSeq       pgtype.Int8
	CursorID        uuid.NullUUID
	Limit           int32
}

// ListChatTranscriptMessagesPageRow is one message of a transcript page.
type ListChatTranscriptMessagesPageRow = plainrepo.ListChatTranscriptMessagesPageRow

// ListChatTranscriptMessagesPage returns one page of a chat, newest first.
func (t *Transcripts) ListChatTranscriptMessagesPage(ctx context.Context, db DBTX, page TranscriptPageParams) ([]ListChatTranscriptMessagesPageRow, error) {
	rows, err := plainrepo.New(db).ListChatTranscriptMessagesPage(ctx, plainrepo.ListChatTranscriptMessagesPageParams{OpenTranscripts: t.KeepsTranscripts(ctx, db, page.ProjectID), ChatID: page.ChatID, ProjectID: page.ProjectID, CursorCreatedAt: page.CursorCreatedAt, CursorSeq: page.CursorSeq, CursorID: page.CursorID, Lim: page.Limit})
	if err != nil {
		return nil, fmt.Errorf("list chat transcript messages page: %w", err)
	}
	joined := make([]joinedRow, len(rows))
	for i := range rows {
		r := &rows[i]
		joined[i] = newJoinedRow(bodyOf(r.ID, contentField(&r.Content), toolCallsField(&r.ToolCalls), toolOutcomeNotesField(&r.ToolOutcomeNotes)), page.ChatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody)
	}
	if err := t.openChatMessages(ctx, db, page.ProjectID, "ListChatTranscriptMessagesPage", joined); err != nil {
		return nil, err
	}
	return rows, nil
}

// TranscriptPageReader reads transcript pages through Transcripts over one
// database handle, for readers that take the page reader as an interface.
type TranscriptPageReader struct {
	transcripts *Transcripts
	db          DBTX
}

// TranscriptPageReader binds the transcript page reader to db.
func (t *Transcripts) TranscriptPageReader(db DBTX) TranscriptPageReader {
	return TranscriptPageReader{transcripts: t, db: db}
}

// ListChatTranscriptMessagesPage returns one page of a chat, newest first.
func (p TranscriptPageReader) ListChatTranscriptMessagesPage(ctx context.Context, page TranscriptPageParams) ([]ListChatTranscriptMessagesPageRow, error) {
	return p.transcripts.ListChatTranscriptMessagesPage(ctx, p.db, page)
}

// bodiesInColumns reports whether the project's plaintext columns hold the
// message bodies, so SQL can match them. They do not in encrypted mode,
// whether or not this process can open transcripts.
func (t *Transcripts) bodiesInColumns(ctx context.Context, db DBTX, projectID uuid.UUID) bool {
	_, emptyColumns := t.inTranscriptMode(ctx, db, projectID)
	return !emptyColumns
}
