package transcriptstore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
)

// Transcripts is the one entry point for the protected fields of chat messages. It owns
// the decision a caller would otherwise repeat: whether a project has encrypted
// transcripts, so its messages are sealed on write and opened on read. A
// project's mode is stored in project_chat_transcript_modes, where staff change
// it; see Mode and CurrentMode. Every other project reads plaintext: inserts, updates and
// reads touch no transcript, and a read or update that meets a body kept only
// in a transcript fails with ErrTranscriptNotOpened. A nil *Transcripts means
// no project has encrypted transcripts.
type Transcripts struct {
	store *Store

	// logger reports a mode that could not be read. Nil in a process without
	// a store or a guard.
	logger *slog.Logger

	// readMode reads a project's mode on the given connection, and modes
	// caches what it returned for reads.
	readMode func(ctx context.Context, db DBTX, projectID uuid.UUID) (Mode, error)
	modes    *sync.Map

	// provision makes an organization's transcript key before its first
	// seal. provisioned holds the organizations it has made one for.
	provision   func(ctx context.Context, organizationID string) error
	provisioned *sync.Map

	// organizations caches each project's organization, which opening a
	// transcript needs and most readers do not have at hand.
	organizations *sync.Map

	// guard reports a read for a project in a transcript mode that this
	// process cannot open, because it has no store. See plaintext_guard.go.
	guard *plaintextGuard
}

// NewTranscripts returns Transcripts that follow each project's stored mode.
func NewTranscripts(store *Store) *Transcripts {
	var logger *slog.Logger
	if store != nil {
		logger = store.logger
	}
	return &Transcripts{
		store:         store,
		logger:        logger,
		readMode:      readStoredMode,
		modes:         &sync.Map{},
		provision:     nil,
		provisioned:   &sync.Map{},
		organizations: &sync.Map{},
		guard:         nil,
	}
}

// KeepsTranscripts reports, for a read, whether the project has encrypted
// transcripts, in shadow or encrypted mode. It is true when the mode is
// unknown, so the read opens what it can and fails for the rest.
func (t *Transcripts) KeepsTranscripts(ctx context.Context, db DBTX, projectID uuid.UUID) bool {
	return t.Mode(ctx, db, projectID) != ModePlaintext
}

// Prepare loads the organization's transcript key into the process cache
// before the caller opens the transaction that an insert or UpdateChatMessage
// will use, so neither makes a KMS call while the transaction is open. An
// error means they would fail too. Begin calls it for you. A project that enters
// shadow mode between Prepare and the write can find its key not loaded, which
// fails that write with orgencryption.ErrKeyNotWarm.
func (t *Transcripts) Prepare(ctx context.Context, organizationID string, projectID uuid.UUID) error {
	if t == nil || t.store == nil {
		return nil
	}
	return t.prepare(ctx, t.store.db, organizationID, projectID)
}

// prepare is Prepare with the mode read on db, so a caller that holds a
// connection does not wait for a second one from the pool.
func (t *Transcripts) prepare(ctx context.Context, db DBTX, organizationID string, projectID uuid.UUID) error {
	if t == nil || t.store == nil {
		return nil
	}
	mode, err := t.CurrentMode(ctx, db, projectID)
	if err != nil {
		return err
	}
	if mode == ModePlaintext {
		return nil
	}
	if err := t.provisionOnce(ctx, organizationID); err != nil {
		return err
	}
	if err := t.store.Prepare(ctx, organizationID); err != nil {
		return fmt.Errorf("prepare encrypted chat transcript: %w", err)
	}
	return nil
}

// Mode is how a project stores protected fields.
type Mode int

const (
	// ModePlaintext keeps protected fields in the plaintext columns only.
	ModePlaintext Mode = iota
	// ModeShadow keeps the plaintext columns and an encrypted transcript of
	// the same protected fields. Reads open the transcript; writes keep both current.
	ModeShadow
	// ModeEncrypted keeps the protected fields only in the encrypted transcript; the
	// plaintext protected fields are empty. Reads open the transcript, search
	// scans it in Go, and counts, sizes and tool-call lookups read the
	// metadata every write stores beside the row.
	ModeEncrypted
	// ModeUnknown is a mode a read could not learn. It opens transcripts as
	// shadow mode does, but a message without one fails, since its columns
	// may be empty. Writes never use it: they fail instead.
	ModeUnknown
)

// String is the mode's name, which for a stored mode is the stored value.
func (m Mode) String() string {
	switch m {
	case ModePlaintext:
		return "plaintext"
	case ModeShadow:
		return storedShadow
	case ModeEncrypted:
		return storedEncrypted
	case ModeUnknown:
		return "unknown"
	}
	return "unknown"
}

// modeRules is everything that depends on a project's mode, in one place, so
// a new mode is one new value and no call site changes. Inserts, updates,
// reads and reseals ask these questions instead of checking the mode.
type modeRules struct {
	// sealsTranscript: every write also stores an encrypted transcript, and
	// reads and updates open it.
	sealsTranscript bool
	// writesPlaintextColumns: the protected fields are also written to the
	// chat_messages columns. When false the columns are written empty.
	writesPlaintextColumns bool
	// comparesTranscriptToPlaintext: an opened transcript is checked against
	// the plaintext row, and the plaintext row is served when they disagree.
	comparesTranscriptToPlaintext bool
	// missingTranscriptError is returned when a message has no current
	// transcript. Nil serves the plaintext row instead.
	missingTranscriptError error
}

var (
	plaintextRules = modeRules{sealsTranscript: false, writesPlaintextColumns: true, comparesTranscriptToPlaintext: false, missingTranscriptError: nil}
	shadowRules    = modeRules{sealsTranscript: true, writesPlaintextColumns: true, comparesTranscriptToPlaintext: true, missingTranscriptError: nil}
	encryptedRules = modeRules{sealsTranscript: true, writesPlaintextColumns: false, comparesTranscriptToPlaintext: false, missingTranscriptError: ErrMissingTranscript}
	unknownRules   = modeRules{sealsTranscript: true, writesPlaintextColumns: true, comparesTranscriptToPlaintext: true, missingTranscriptError: ErrModeUnknown}
)

// rules returns the mode's rules.
func (m Mode) rules() modeRules {
	switch m {
	case ModePlaintext:
		return plaintextRules
	case ModeShadow:
		return shadowRules
	case ModeEncrypted:
		return encryptedRules
	case ModeUnknown:
	}
	return unknownRules
}

// UpdateChatMessage is the one way to change an existing message's protected fields: content,
// content_raw, tool_calls, tool_outcome_notes, tool_call_summaries and
// storage_error. Inside the caller's transaction it locks the row and its
// transcript, hands apply the whole row with its protected fields filled in (from the
// decrypted transcript outside plaintext mode), and writes what apply changed
// to every copy the project keeps. Besides the protected fields, apply may change only
// tool_outcome, finish_reason, content_hash and risk_analyzed_at; any other
// change fails. It reports whether anything changed. Call Prepare before
// beginning the transaction, and roll back on error.
func (t *Transcripts) UpdateChatMessage(ctx context.Context, db repo.DBTX, organizationID string, projectID, chatID, messageID uuid.UUID, apply func(*chatrepo.ChatMessage) error) (bool, error) {
	p, err := t.protector(ctx, db, organizationID, projectID)
	if err != nil {
		return false, fmt.Errorf("update chat message: %w", err)
	}
	changed, err := p.update(ctx, chatID, messageID, apply)
	if err != nil {
		return false, fmt.Errorf("update chat message: %w", err)
	}
	return changed, nil
}

// WithProtectedFields returns the row with its six protected fields set from
// fields.
func WithProtectedFields(m chatrepo.ChatMessage, fields transcriptcrypto.ProtectedFields) chatrepo.ChatMessage {
	m.Content = fields.Content
	m.ContentRaw = fields.ContentRaw
	m.ToolCalls = fields.ToolCalls
	m.ToolOutcomeNotes = optionalText(fields.ToolOutcomeNotes)
	m.ToolCallSummaries = fields.ToolCallSummaries
	m.StorageError = optionalText(fields.StorageError)
	return m
}

func optionalText(v *string) pgtype.Text {
	if v == nil {
		return pgtype.Text{String: "", Valid: false}
	}
	return pgtype.Text{String: *v, Valid: true}
}
