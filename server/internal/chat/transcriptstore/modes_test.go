package transcriptstore

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// shadowTranscripts is Transcripts that see the projects in shadow mode and
// every other project in plaintext mode.
func shadowTranscripts(t *testing.T, store *Store, projectIDs ...uuid.UUID) *Transcripts {
	t.Helper()
	return fixedModeTranscripts(store, ModeShadow, projectIDs)
}

// encryptedTranscripts is Transcripts that see the projects in encrypted mode
// and every other project in plaintext mode.
func encryptedTranscripts(t *testing.T, store *Store, projectIDs ...uuid.UUID) *Transcripts {
	t.Helper()
	return fixedModeTranscripts(store, ModeEncrypted, projectIDs)
}

// fixedModeTranscripts do not read the stored mode, so one test can hold
// processes that see one project in different modes, as around a switch.
func fixedModeTranscripts(store *Store, mode Mode, projectIDs []uuid.UUID) *Transcripts {
	transcripts := NewTranscripts(store)
	transcripts.readMode = func(_ context.Context, _ DBTX, projectID uuid.UUID) (Mode, error) {
		if slices.Contains(projectIDs, projectID) {
			return mode, nil
		}
		return ModePlaintext, nil
	}
	return transcripts
}

// setMode stores a mode for the fixture's project without the checks a switch
// makes.
func (f *fixture) setMode(t *testing.T, mode string) {
	t.Helper()
	stored, err := fixturerepo.New(f.db).SetTranscriptMode(t.Context(), mode, f.project)
	require.NoError(t, err)
	require.EqualValues(t, 1, stored)
}

// expireModes makes the next read of every project's mode go to the database.
func (t *Transcripts) expireModes() {
	t.modes.Range(func(projectID, value any) bool {
		if cached, ok := value.(cachedMode); ok {
			t.modes.Store(projectID, cachedMode{mode: cached.mode, readAt: time.Time{}})
		}
		return true
	})
}

func TestReadsFollowTheStoredModeOnceTheCacheExpires(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	transcripts := NewTranscripts(f.store)
	require.Equal(t, ModePlaintext, transcripts.Mode(ctx, f.db, f.project))

	f.setMode(t, storedShadow)
	require.Equal(t, ModePlaintext, transcripts.Mode(ctx, f.db, f.project), "a read uses the cached mode")
	transcripts.expireModes()
	require.Equal(t, ModeShadow, transcripts.Mode(ctx, f.db, f.project))
	require.Equal(t, ModePlaintext, transcripts.Mode(ctx, f.db, uuid.New()), "the mode is per project")

	f.setMode(t, storedEncrypted)
	transcripts.expireModes()
	require.Equal(t, ModeEncrypted, transcripts.Mode(ctx, f.db, f.project))
}

// A write must not use a cached mode: after the switch to shadow mode, a
// message written in plaintext only would be one the backfill never sees.
func TestWritesUseTheStoredModeAtOnce(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store)
	require.Equal(t, ModePlaintext, transcripts.Mode(t.Context(), f.db, f.project))

	f.setMode(t, storedShadow)
	sealed := uuid.New()
	require.Equal(t, "sensitive example", f.insert(t, transcripts, sealed).Content)
	opened, err := f.store.Load(t.Context(), f.org, f.project, sealed)
	require.NoError(t, err)
	require.Equal(t, "sensitive example", opened.Content)
	require.Equal(t, ModeShadow, transcripts.Mode(t.Context(), f.db, f.project), "the write refreshed the cache")

	f.setMode(t, storedEncrypted)
	require.Empty(t, f.insert(t, transcripts, uuid.New()).Content, "an encrypted write leaves the columns empty")
}

// A mode that cannot be read never passes for plaintext: a write fails, and a
// read serves only what its transcript proves.
func TestAnUnreadableModeFailsClosed(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	sealed, plain := uuid.New(), uuid.New()
	f.insert(t, shadowTranscripts(t, f.store, f.project), sealed)
	f.add(t, plain)
	broken := errors.New("example database failure")
	transcripts := NewTranscripts(f.store)
	transcripts.readMode = func(context.Context, DBTX, uuid.UUID) (Mode, error) { return ModeUnknown, broken }

	_, err := transcripts.Begin(ctx, f.db, f.org, f.project)
	require.ErrorIs(t, err, ErrModeUnknown)
	require.ErrorIs(t, err, broken)
	_, err = f.updateBody(t, transcripts, f.chat, sealed, setNotes("lost"))
	require.ErrorIs(t, err, ErrModeUnknown)

	opened, err := transcripts.GetKitProjectionMessage(ctx, f.db, f.project, sealed)
	require.NoError(t, err)
	require.Equal(t, "sensitive example", opened.Content)
	_, err = transcripts.GetKitProjectionMessage(ctx, f.db, f.project, plain)
	require.ErrorIs(t, err, ErrModeUnknown, "its columns may be empty because the project is encrypted")
}

func TestAnUnexpectedStoredModeIsUnknown(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	f.setMode(t, "something-else")
	mode, err := NewTranscripts(f.store).CurrentMode(t.Context(), f.db, f.project)
	require.ErrorIs(t, err, ErrModeUnknown)
	require.Equal(t, ModeUnknown, mode)
}

// A switch can put a project in shadow mode whose organization has no
// transcript key yet: the first Prepare for it makes one, and later ones do not.
func TestShadowProjectProvisionsItsOrganizationOnce(t *testing.T) {
	t.Parallel()
	f := setup(t, false)
	ctx := t.Context()
	f.setMode(t, storedShadow)
	var calls atomic.Int32
	transcripts := NewTranscripts(f.store).WithProvisioner(func(ctx context.Context, organizationID string) error {
		calls.Add(1)
		return f.keys.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor())
	})

	require.NoError(t, transcripts.Prepare(ctx, f.org, uuid.New()), "a plaintext project needs no key")
	require.Zero(t, calls.Load())
	require.NoError(t, transcripts.Prepare(ctx, f.org, f.project))
	require.NoError(t, transcripts.Prepare(ctx, f.org, f.project))
	require.Equal(t, int32(1), calls.Load())
}

func TestSwitchToShadow(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()

	_, err := SwitchToShadow(ctx, f.db, "org_other", f.project)
	require.ErrorIs(t, err, ErrNotOwned)
	switched, err := SwitchToShadow(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	require.True(t, switched)
	switched, err = SwitchToShadow(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	require.False(t, switched)

	f.setMode(t, storedEncrypted)
	switched, err = SwitchToShadow(ctx, f.db, f.org, f.project)
	require.NoError(t, err)
	require.False(t, switched)
	require.Equal(t, ModeEncrypted, NewTranscripts(f.store).Mode(ctx, f.db, f.project), "a project never moves back")
}

func TestListProjectTranscriptsCountsCurrentTranscripts(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	other := uuid.New()
	_, err := fixturerepo.New(f.db).CreateOtherProject(ctx, other, f.org)
	require.NoError(t, err)
	current, oldFormat, unsealed := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{current, oldFormat, unsealed} {
		f.add(t, id)
	}
	f.capture(t, current)
	_, err = fixturerepo.New(f.db).InsertTranscript(ctx, oldFormat, f.project, f.org)
	require.NoError(t, err)
	f.setMode(t, storedShadow)

	projects, err := ListProjectTranscripts(ctx, f.db, f.org)
	require.NoError(t, err)
	require.Len(t, projects, 2)
	require.Equal(t, f.project, projects[0].ProjectID)
	require.Equal(t, ModeShadow, projects[0].Mode)
	require.False(t, projects[0].ModeChangedAt.IsZero())
	require.Equal(t, Completion{Messages: 3, Transcripts: 1}, projects[0].Completion, "encrypted mode refuses a transcript in the old format")
	require.Equal(t, other, projects[1].ProjectID)
	require.Equal(t, ModePlaintext, projects[1].Mode)
	require.True(t, projects[1].ModeChangedAt.IsZero())

	completion, err := OrganizationCompletion(ctx, f.db, []string{f.org})
	require.NoError(t, err)
	require.Equal(t, Completion{Messages: 3, Transcripts: 1}, completion[f.org])
}

func TestSeedShadowKeepsAStoredMode(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	other := uuid.New()
	_, err := fixturerepo.New(f.db).CreateOtherProject(ctx, other, f.org)
	require.NoError(t, err)
	f.setMode(t, storedEncrypted)

	require.NoError(t, SeedShadow(ctx, f.db, nil))
	require.NoError(t, SeedShadow(ctx, f.db, []uuid.UUID{f.project, other, uuid.New()}))
	transcripts := NewTranscripts(f.store)
	require.Equal(t, ModeEncrypted, transcripts.Mode(ctx, f.db, f.project))
	require.Equal(t, ModeShadow, transcripts.Mode(ctx, f.db, other))
}

// Transcripts.Backfill makes the key of an organization that never sealed
// anything, refuses a plaintext project, and leaves an encrypted one alone.
func TestBackfillFollowsTheProjectMode(t *testing.T) {
	t.Parallel()
	f := setup(t, false)
	id := uuid.New()
	f.add(t, id)

	_, err := NewTranscripts(f.store).Backfill(t.Context(), f.org, f.project, uuid.Nil, uuid.Nil, 10)
	require.ErrorIs(t, err, ErrNotShadow)

	shadow := shadowTranscripts(t, f.store, f.project)
	shadow.provision = func(ctx context.Context, organizationID string) error {
		return f.keys.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor())
	}
	page, err := shadow.Backfill(t.Context(), f.org, f.project, uuid.Nil, uuid.Nil, 10)
	require.NoError(t, err)
	require.Equal(t, BackfillPage{After: id, Passed: 1, Sealed: 1}, page)

	page, err = encryptedTranscripts(t, f.store, f.project).Backfill(t.Context(), f.org, f.project, uuid.Nil, uuid.Nil, 10)
	require.NoError(t, err)
	require.Equal(t, BackfillPage{}, page)
}

// The slices of a project cover it once: each can be passed on its own, and the
// last one has no end, so it also covers a later message.
func TestBackfillSlicesCoverTheProjectOnce(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	for range 5 {
		id, err := uuid.NewV7()
		require.NoError(t, err)
		f.add(t, id)
	}
	shadow := shadowTranscripts(t, f.store, f.project)

	cut, err := shadow.BackfillSlices(t.Context(), f.org, f.project, 2)
	require.NoError(t, err)
	require.Len(t, cut, 3)
	require.Equal(t, []int64{2, 2, 1}, []int64{cut[0].Messages, cut[1].Messages, cut[2].Messages})
	require.Equal(t, uuid.Nil, cut[0].After)
	require.Equal(t, cut[0].Until, cut[1].After)
	require.Equal(t, uuid.Nil, cut[2].Until)

	late, err := uuid.NewV7()
	require.NoError(t, err)
	f.add(t, late)
	for i, want := range []int{2, 2, 2} {
		page, err := shadow.Backfill(t.Context(), f.org, f.project, cut[i].After, cut[i].Until, 10)
		require.NoError(t, err)
		require.Equal(t, want, page.Sealed)
		require.False(t, page.More)
	}
	unsealed, err := HasUnsealedMessages(t.Context(), f.db, f.project)
	require.NoError(t, err)
	require.False(t, unsealed)

	whole, err := shadow.BackfillSlices(t.Context(), f.org, f.project, 6)
	require.NoError(t, err)
	require.Len(t, whole, 1, "an exact fit leaves no empty slice")
}

func TestOrganizationCompletionCountsTranscripts(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	for range 3 {
		f.add(t, uuid.New())
	}
	_, err := f.store.Backfill(t.Context(), f.org, f.project, uuid.Nil, uuid.Nil, 2)
	require.NoError(t, err)

	completion, err := OrganizationCompletion(t.Context(), f.store.db, []string{f.org, "org_missing"})
	require.NoError(t, err)
	require.Equal(t, map[string]Completion{f.org: {Messages: 3, Transcripts: 2}}, completion)
}
