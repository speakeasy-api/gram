package transcriptstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/plainrepo"
)

// Readers for signal evaluation.

// ListEvaluationMessagesParams selects persisted messages to evaluate.
// OpenTranscripts is set by the method; leave it false.
type ListEvaluationMessagesParams = plainrepo.ListEvaluationMessagesParams

// ListEvaluationMessagesRow is one message to evaluate.
type ListEvaluationMessagesRow = plainrepo.ListEvaluationMessagesRow

// UnreadableMessagesError reports evaluation messages whose transcripts could
// not be opened. ListEvaluationMessages returns it with the readable rows, so
// one unreadable message does not hold back the other messages of a batch.
type UnreadableMessagesError struct {
	Messages map[uuid.UUID]error
}

func (e *UnreadableMessagesError) Error() string {
	return fmt.Sprintf("%d evaluation messages cannot be opened: %v", len(e.Messages), errors.Join(e.Unwrap()...))
}

func (e *UnreadableMessagesError) Unwrap() []error {
	errs := make([]error, 0, len(e.Messages))
	for _, err := range e.Messages {
		errs = append(errs, err)
	}
	return errs
}

// For returns the error of the message id, or nil when it was readable. It
// is safe on a nil receiver.
func (e *UnreadableMessagesError) For(id uuid.UUID) error {
	if e == nil {
		return nil
	}
	return e.Messages[id]
}

// ListEvaluationMessages reads non-system messages and their attachment
// locators. A query failure, or the plaintext guard, fails the whole read. When some transcripts
// cannot be opened it returns the readable rows and an
// *UnreadableMessagesError that names the others.
func (t *Transcripts) ListEvaluationMessages(ctx context.Context, db DBTX, params ListEvaluationMessagesParams) ([]ListEvaluationMessagesRow, error) {
	params.OpenTranscripts = t.KeepsTranscripts(ctx, db, params.ProjectID)
	rows, err := plainrepo.New(db).ListEvaluationMessages(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("load evaluation messages: %w", err)
	}
	joined := make([]joinedRow, len(rows))
	for i := range rows {
		r := &rows[i]
		joined[i] = newJoinedRow(bodyOf(r.ID, contentField(&r.Content), contentRawField(&r.ContentRaw), toolCallsField(&r.ToolCalls)), r.ChatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody)
	}
	errs, err := t.openChatMessagesEach(ctx, db, params.ProjectID, "ListEvaluationMessages", joined, false)
	if err != nil {
		return nil, err
	}
	// A row that fails is not returned, so a partly opened row never leaves
	// this function.
	readable := make([]ListEvaluationMessagesRow, 0, len(rows))
	unreadable := make(map[uuid.UUID]error)
	for i := range rows {
		if errs[i] != nil {
			unreadable[rows[i].ID] = errs[i]
			continue
		}
		readable = append(readable, rows[i])
	}
	if len(unreadable) == 0 {
		return readable, nil
	}
	return readable, &UnreadableMessagesError{Messages: unreadable}
}

// ListEvaluationHistoryParams selects the history before an evaluated
// message. OpenTranscripts is set by the method; leave it false.
type ListEvaluationHistoryParams = plainrepo.ListEvaluationHistoryParams

// ListEvaluationHistoryRow is one history message; bodies past the content
// budget are blanked and marked ContentTooLarge. The budget sizes each body
// from its metadata, so it holds in encrypted mode. A blanked row carries no
// transcript and is not opened.
type ListEvaluationHistoryRow = plainrepo.ListEvaluationHistoryRow

// UnreadableHistoryError reports a history row whose transcript could not be
// opened. Readable is the number of newest rows before it, all opened, which
// ListEvaluationHistory returns with this error: a window that needs at most
// Readable history rows can still be evaluated.
type UnreadableHistoryError struct {
	Readable int
	Err      error
}

func (e *UnreadableHistoryError) Error() string { return e.Err.Error() }
func (e *UnreadableHistoryError) Unwrap() error { return e.Err }

// ListEvaluationHistory reads the history before an evaluated message,
// newest first. When a transcript cannot be opened it returns the readable
// newest rows and an *UnreadableHistoryError, so the failure affects only the
// windows that reach that row.
func (t *Transcripts) ListEvaluationHistory(ctx context.Context, db DBTX, params ListEvaluationHistoryParams) ([]ListEvaluationHistoryRow, error) {
	params.OpenTranscripts = t.KeepsTranscripts(ctx, db, params.ProjectID)
	rows, err := plainrepo.New(db).ListEvaluationHistory(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("load evaluation history: %w", err)
	}
	joined := make([]joinedRow, 0, len(rows))
	// positions[j] is the index in rows of joined[j].
	positions := make([]int, 0, len(rows))
	for i := range rows {
		r := &rows[i]
		if r.ContentTooLarge {
			continue
		}
		joined = append(joined, newJoinedRow(bodyOf(r.ID, contentField(&r.Content), contentRawField(&r.ContentRaw), toolCallsField(&r.ToolCalls)), params.ChatID, r.TranscriptCiphertext, r.TranscriptCurrent, r.TranscriptBody))
		positions = append(positions, i)
	}
	// The walk stops at the first row that cannot be opened: the older rows
	// are dropped, so opening them would be wasted.
	errs, err := t.openChatMessagesEach(ctx, db, params.ProjectID, "ListEvaluationHistory", joined, true)
	if err != nil {
		// The guard fails every row; the overflow markers newer than the
		// first opened row are still served.
		return rows[:positions[0]], &UnreadableHistoryError{Readable: positions[0], Err: err}
	}
	// Return the rows newer than the newest one that cannot be opened, so a
	// partly opened or unopened row never leaves this function.
	for j, err := range errs {
		if err != nil {
			return rows[:positions[j]], &UnreadableHistoryError{Readable: positions[j], Err: err}
		}
	}
	return rows, nil
}
