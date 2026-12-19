package transcriptstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// MaxBackfillPage is the most messages one Backfill call passes, in one
// transaction. It bounds how long the messages and their chats stay locked.
const MaxBackfillPage = 1000

// ErrNotShadow means the project keeps no transcripts. Its writes would not
// keep a transcript sealed now current, so a backfill refuses it.
var ErrNotShadow = errors.New("project is not in chat transcript shadow mode")

// ErrNotOwned means the project does not belong to the organization, so nothing
// of it may be read or sealed with that organization's key.
var ErrNotOwned = errors.New("project does not belong to the organization")

// BackfillPage is the result of one Backfill call.
type BackfillPage struct {
	// After is the cursor to resume after.
	After uuid.UUID

	// Passed is how many messages the page covered. Those neither Sealed nor
	// Unsealable already had a transcript that matches their row, or keep
	// their body only in their transcript.
	Passed int

	// Sealed is how many transcripts the page wrote from their row.
	Sealed int

	// Unsealable is how many messages the page left alone because their chat
	// is not in their project. They need an ownership repair first.
	Unsealable int

	// More reports whether messages remain after the cursor.
	More bool
}

// Backfill seals the next page of a project's existing messages, as a
// backfill of a shadow-mode project does page by page. It first makes the
// organization's transcript key when there is none, since a backfill can be
// the first seal in an organization. A project in encrypted mode has nothing
// left to seal: it got there only once every message had a transcript. It
// fails with ErrNotShadow in plaintext mode. It stops at the message until, unless
// that is the zero ID.
func (t *Transcripts) Backfill(ctx context.Context, organizationID string, projectID, after, until uuid.UUID, limit int32) (BackfillPage, error) {
	if t == nil || t.store == nil {
		return BackfillPage{}, ErrInvalid
	}
	mode, err := t.CurrentMode(ctx, t.store.db, projectID)
	if err != nil {
		return BackfillPage{}, err
	}
	if mode == ModeEncrypted {
		return BackfillPage{After: after, Passed: 0, Sealed: 0, Unsealable: 0, More: false}, nil
	}
	if mode != ModeShadow {
		return BackfillPage{}, ErrNotShadow
	}
	if err := t.Prepare(ctx, organizationID, projectID); err != nil {
		return BackfillPage{}, err
	}
	page, err := t.store.Backfill(ctx, organizationID, projectID, after, until, limit)
	if err != nil {
		return BackfillPage{}, fmt.Errorf("backfill chat transcripts: %w", err)
	}
	return page, nil
}

// BackfillSlice is a range of a project's messages in ID order, which one
// cursor can pass on its own.
type BackfillSlice struct {
	// After is the message before the slice, or the zero ID for the first.
	After uuid.UUID

	// Until is the last message of the slice. The project's last slice has the
	// zero ID, so it also covers a message written after the slices were cut.
	Until uuid.UUID

	// Messages is how many messages the slice held when it was cut.
	Messages int64
}

// BackfillSlices cuts the project's messages into slices of at most size.
func (t *Transcripts) BackfillSlices(ctx context.Context, organizationID string, projectID uuid.UUID, size int64) ([]BackfillSlice, error) {
	if t == nil || t.store == nil || organizationID == "" || projectID == uuid.Nil || size < 1 {
		return nil, ErrInvalid
	}
	if err := t.store.requireOwned(ctx, organizationID, projectID); err != nil {
		return nil, err
	}
	rows, err := repo.New(t.store.db).ListBackfillSlices(ctx, repo.ListBackfillSlicesParams{ProjectID: projectID, OrganizationID: organizationID, SliceSize: size})
	if err != nil {
		return nil, safe(err)
	}

	backfill := make([]BackfillSlice, 0, len(rows))
	after, position := uuid.Nil, int64(0)
	for i, row := range rows {
		until := row.UntilID
		if i == len(rows)-1 {
			until = uuid.Nil
		}
		backfill = append(backfill, BackfillSlice{After: after, Until: until, Messages: row.Position - position})
		after, position = row.UntilID, row.Position
	}
	return backfill, nil
}

// Completion is how far an organization's messages are sealed.
type Completion struct {
	// Messages is how many messages the organization's projects hold.
	Messages int64

	// Transcripts is how many of them have a current transcript. One sealed
	// by an early version does not count: a backfill seals it again.
	Transcripts int64
}

// OrganizationCompletion counts the messages and transcripts of each
// organization. One without a project is left out. It reads no body, but it
// visits an index entry per message, so ask for a few organizations at a time.
func OrganizationCompletion(ctx context.Context, db repo.DBTX, organizationIDs []string) (map[string]Completion, error) {
	rows, err := repo.New(db).ListOrganizationCompletion(ctx, organizationIDs)
	if err != nil {
		return nil, safe(err)
	}
	completion := make(map[string]Completion, len(rows))
	for _, row := range rows {
		completion[row.OrganizationID] = Completion{Messages: row.Messages, Transcripts: row.Transcripts}
	}
	return completion, nil
}

// requireOwned fails with ErrNotOwned unless the project belongs to the
// organization. Every query of a backfill is scoped to both, so a wrong pair
// could touch nothing anyway, but it would report the project as finished.
func (s *Store) requireOwned(ctx context.Context, organizationID string, projectID uuid.UUID) error {
	owned, err := repo.New(s.db).OwnsProject(ctx, repo.OwnsProjectParams{ProjectID: projectID, OrganizationID: organizationID})
	if err != nil {
		return safe(err)
	}
	if !owned {
		return ErrNotOwned
	}
	return nil
}

// Backfill is for shadow-mode projects. It commits a whole bounded page or
// returns no progress. It passes messages in ID order and reseals from its
// plaintext row each one without a transcript that matches the row: that
// clears a legacy source_hash and repairs a transcript left stale by a write
// that bypassed the application, or that ran while the project was out of
// shadow mode. A message whose transcript already matches keeps it, and its row
// is written only to repair wrong metadata, so running it again over sealed
// messages writes nothing. Messages
// written meanwhile are sealed by their own write, so one sweep from the zero
// cursor covers the project. Sweeps over separate ID ranges can run at once:
// each page locks only its own messages.
func (s *Store) Backfill(ctx context.Context, organizationID string, projectID, after, until uuid.UUID, limit int32) (BackfillPage, error) {
	if organizationID == "" || projectID == uuid.Nil || limit < 1 || limit > MaxBackfillPage {
		return BackfillPage{}, ErrInvalid
	}
	if err := s.requireOwned(ctx, organizationID, projectID); err != nil {
		return BackfillPage{}, err
	}
	if err := s.Prepare(ctx, organizationID); err != nil {
		return BackfillPage{}, err
	}

	// Fetch one message more than the page holds, to learn whether any remain.
	listed, err := repo.New(s.db).ListBackfillPage(ctx, repo.ListBackfillPageParams{ProjectID: project(projectID), OrganizationID: organizationID, AfterID: after, UntilID: uuid.NullUUID{UUID: until, Valid: until != uuid.Nil}, PageLimit: limit + 1})
	if err != nil {
		return BackfillPage{}, safe(err)
	}
	page := BackfillPage{After: after, Passed: min(len(listed), int(limit)), Sealed: 0, Unsealable: 0, More: len(listed) > int(limit)}
	if page.Passed == 0 {
		return page, nil
	}
	listed = listed[:page.Passed]
	page.After = listed[page.Passed-1].ID

	ids := make([]uuid.UUID, 0, len(listed))
	for _, m := range listed {
		if !m.Attributed {
			page.Unsealable++
			continue
		}
		ids = append(ids, m.ID)
	}
	if len(ids) == 0 {
		return page, nil
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return BackfillPage{}, safe(err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	// A message deleted since it was listed needs no transcript.
	page.Sealed, err = s.reseal(ctx, tx, organizationID, projectID, ids, skipMissing, keepMatching)
	if err != nil {
		return BackfillPage{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return BackfillPage{}, safe(err)
	}
	return page, nil
}
