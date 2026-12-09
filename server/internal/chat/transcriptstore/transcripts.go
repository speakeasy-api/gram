package transcriptstore

import (
	"context"
	"fmt"
	"log/slog"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/singleflight"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
	"github.com/speakeasy-api/gram/server/internal/feature"
)

// Transcripts is the one entry point for the protected fields of chat messages. It owns
// the decision a caller would otherwise repeat: whether a project has encrypted
// transcripts, so its messages are sealed on write and opened on read. A
// project's mode comes from GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS and
// GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS, and from the PostHog rollout
// flags when WithModeFlags sets them; see Mode. Every other project reads
// plaintext: inserts, updates and reads touch no transcript. A nil
// *Transcripts means no project has encrypted transcripts.
type Transcripts struct {
	store     *Store
	projects  map[uuid.UUID]struct{}
	encrypted map[uuid.UUID]struct{}

	// flags puts projects in shadow or encrypted mode at runtime, besides
	// the lists above. Nil leaves the lists alone.
	flags  feature.Provider
	logger *slog.Logger
	// flagsLoaded closes once the flag definitions first load, or once
	// waiting for them has timed out. Nil without flags.
	flagsLoaded chan struct{}

	// reached is the highest mode this process has used for each project,
	// so a flag that turns off, or flag definitions this process cannot
	// read, never moves a project back. See Mode.
	reached *sync.Map
	// unsealedAt is when a project its flag puts in encrypted mode last had
	// a message without a current transcript. It stays in shadow mode until
	// a check finds every message sealed.
	unsealedAt *sync.Map
	checks     *singleflight.Group

	// provision makes an organization's transcript key before its first
	// seal. provisioned holds the organizations it has made one for.
	provision   func(ctx context.Context, organizationID string) error
	provisioned *sync.Map

	// organizations caches each listed project's organization, which opening
	// a transcript needs and most readers do not have at hand.
	organizations *sync.Map

	// guard reports a read for a listed project that this process cannot
	// open, because it has no store. See plaintext_guard.go.
	guard *plaintextGuard
}

// NewTranscripts encrypts transcripts for the listed projects only. An empty list
// turns every method into a no-op; there is no implicit all-project mode. Listed
// projects without a store are a wiring mistake that would silently skip
// encryption, so it panics.
func NewTranscripts(store *Store, projectIDs ...uuid.UUID) *Transcripts {
	if store == nil && len(projectIDs) > 0 {
		panic("transcriptstore: NewTranscripts needs a store when projects are listed")
	}
	projects := make(map[uuid.UUID]struct{}, len(projectIDs))
	for _, projectID := range projectIDs {
		projects[projectID] = struct{}{}
	}
	return &Transcripts{
		store:         store,
		projects:      projects,
		encrypted:     map[uuid.UUID]struct{}{},
		flags:         nil,
		logger:        nil,
		flagsLoaded:   nil,
		reached:       &sync.Map{},
		unsealedAt:    &sync.Map{},
		checks:        &singleflight.Group{},
		provision:     nil,
		provisioned:   &sync.Map{},
		organizations: &sync.Map{},
		guard:         nil,
	}
}

// WithEncryptedProjects puts projects in encrypted mode: the transcript is the
// only copy of each message's protected fields, and the plaintext columns are
// written empty. GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS selects it. Reads
// open the transcript, search scans it in Go, and counts, sizes and tool-call
// lookups read the metadata every write stores beside the row. An encrypted
// project takes precedence over the same project listed for shadow mode, but
// configuration refuses that overlap.
func (t *Transcripts) WithEncryptedProjects(projectIDs ...uuid.UUID) *Transcripts {
	if t.store == nil && len(projectIDs) > 0 {
		panic("transcriptstore: WithEncryptedProjects needs a store")
	}
	for _, projectID := range projectIDs {
		t.encrypted[projectID] = struct{}{}
	}
	return t
}

// KeepsTranscripts reports whether the project has encrypted transcripts, in shadow or
// encrypted mode.
func (t *Transcripts) KeepsTranscripts(ctx context.Context, projectID uuid.UUID) bool {
	return t.Mode(ctx, projectID) != ModePlaintext
}

// Prepare loads the organization's transcript key into the process cache
// before the caller opens the transaction that an insert or UpdateChatMessage
// will use, so neither makes a KMS call while the transaction is open. An
// error means they would fail too. Begin calls it for you.
func (t *Transcripts) Prepare(ctx context.Context, organizationID string, projectID uuid.UUID) error {
	if !t.KeepsTranscripts(ctx, projectID) {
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
	// plaintext protected fields are empty. See WithEncryptedProjects.
	ModeEncrypted
)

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
)

// rules returns the mode's rules.
func (m Mode) rules() modeRules {
	if m == ModeEncrypted {
		return encryptedRules
	}
	if m == ModeShadow {
		return shadowRules
	}
	return plaintextRules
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
