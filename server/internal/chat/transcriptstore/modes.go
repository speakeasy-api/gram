package transcriptstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/moderepo"
)

// modeCacheTTL is how long reads reuse a project's mode before they read it
// again, so a chat read does not cost a second query each time. A read that
// still sees the mode before a switch stays correct: the columns hold every
// body in plaintext and shadow mode, and shadow mode opens a message whose body
// is only in its transcript. Writes never use the cache; see CurrentMode.
const modeCacheTTL = 10 * time.Second

// The modes project_chat_transcript_modes stores. A project in plaintext mode
// has no row.
const (
	storedShadow    = "shadow"
	storedEncrypted = "encrypted"
)

// ErrModeUnknown means the project's mode could not be read, so whether its
// columns hold the message bodies is not known.
var ErrModeUnknown = errors.New("chat transcript mode could not be read")

// cachedMode is a project's mode and when this process read it.
type cachedMode struct {
	mode   Mode
	readAt time.Time
}

// parseMode is the Mode of a stored mode.
func parseMode(stored string) (Mode, error) {
	switch stored {
	case storedShadow:
		return ModeShadow, nil
	case storedEncrypted:
		return ModeEncrypted, nil
	}
	return ModeUnknown, fmt.Errorf("unexpected stored chat transcript mode %q", stored)
}

// readStoredMode reads the project's mode from the database.
func readStoredMode(ctx context.Context, db DBTX, projectID uuid.UUID) (Mode, error) {
	stored, err := moderepo.New(db).GetMode(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ModePlaintext, nil
	}
	if err != nil {
		return ModeUnknown, safe(err)
	}
	return parseMode(stored)
}

// WithProvisioner makes an organization's transcript key before the first
// seal for one of its projects. A process that writes chat messages sets it.
func (t *Transcripts) WithProvisioner(provision func(ctx context.Context, organizationID string) error) *Transcripts {
	t.provision = provision
	return t
}

// CurrentMode reads the project's mode from the database, for a write or any
// other caller that acts on the answer. A write passes its own transaction, so
// it keeps to a switch that committed before it. One that began before the
// switch can still finish in the old mode. Encrypted mode is final, so it is not read again.
func (t *Transcripts) CurrentMode(ctx context.Context, db DBTX, projectID uuid.UUID) (Mode, error) {
	if t == nil {
		return ModePlaintext, nil
	}
	if cached, ok := t.cachedMode(projectID); ok && cached.mode == ModeEncrypted {
		return ModeEncrypted, nil
	}
	mode, err := t.readMode(ctx, db, projectID)
	if err != nil {
		return ModeUnknown, fmt.Errorf("%w: %w", ErrModeUnknown, err)
	}
	t.modes.Store(projectID, cachedMode{mode: mode, readAt: time.Now()})
	return mode, nil
}

func (t *Transcripts) cachedMode(projectID uuid.UUID) (cachedMode, bool) {
	value, ok := t.modes.Load(projectID)
	if !ok {
		return cachedMode{mode: ModeUnknown, readAt: time.Time{}}, false
	}
	cached, ok := value.(cachedMode)
	return cached, ok
}

// Mode reports how the project stores protected fields, for a read: the mode
// this process read at most modeCacheTTL ago. A cold cache is filled on db,
// the caller's own connection, so a read inside a transaction never waits for
// a second one. It is ModeUnknown when the mode cannot be read. A process
// without a store opens nothing, so it reads every project as plaintext; the
// plaintext guard then stops the reads that would be wrong.
func (t *Transcripts) Mode(ctx context.Context, db DBTX, projectID uuid.UUID) Mode {
	if t == nil || t.store == nil {
		return ModePlaintext
	}
	return t.knownMode(ctx, db, projectID)
}

// knownMode is Mode whether or not this process can open transcripts.
func (t *Transcripts) knownMode(ctx context.Context, db DBTX, projectID uuid.UUID) Mode {
	if t == nil {
		return ModePlaintext
	}
	if cached, ok := t.cachedMode(projectID); ok && time.Since(cached.readAt) < modeCacheTTL {
		return cached.mode
	}
	mode, err := t.CurrentMode(ctx, db, projectID)
	if err != nil && ctx.Err() == nil && t.logger != nil {
		t.logger.ErrorContext(ctx, "read chat transcript mode", attr.SlogError(err), attr.SlogProjectID(projectID.String()))
	}
	return mode
}

// provisionOnce makes the organization's transcript key the first time this
// process seals for it. Without a provisioner it does nothing: the key must
// already exist.
func (t *Transcripts) provisionOnce(ctx context.Context, organizationID string) error {
	if t.provision == nil {
		return nil
	}
	if _, ok := t.provisioned.Load(organizationID); ok {
		return nil
	}
	if err := t.provision(ctx, organizationID); err != nil {
		return fmt.Errorf("provision chat transcript encryption: %w", err)
	}
	t.provisioned.Store(organizationID, struct{}{})
	return nil
}
