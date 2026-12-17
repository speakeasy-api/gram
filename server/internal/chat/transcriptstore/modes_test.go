package transcriptstore

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// The rollout flags move a project forward only: a flag turned off never
// moves it back, and the encrypted flag waits until every message is sealed.
func TestFlagModesOnlyMoveForward(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	ctx := t.Context()
	flags := &feature.InMemory{}
	transcripts := NewTranscripts(f.store).WithModeFlags(testenv.NewLogger(t), flags)
	project := f.project.String()
	other := uuid.New()

	require.Equal(t, ModePlaintext, transcripts.Mode(ctx, f.project))

	flags.SetFlag(feature.FlagChatTranscriptShadow, project, true)
	require.Equal(t, ModeShadow, transcripts.Mode(ctx, f.project))
	require.Equal(t, ModePlaintext, transcripts.Mode(ctx, other), "the flag targets one project")

	flags.SetFlag(feature.FlagChatTranscriptShadow, project, false)
	require.Equal(t, ModeShadow, transcripts.Mode(ctx, f.project), "a flag turned off does not move the project back")

	unsealed := uuid.New()
	f.add(t, unsealed)
	flags.SetFlag(feature.FlagChatTranscriptEncrypted, project, true)
	require.Equal(t, ModeShadow, transcripts.Mode(ctx, f.project), "a message without a transcript holds the project in shadow mode")

	f.capture(t, unsealed)
	require.Equal(t, ModeShadow, transcripts.Mode(ctx, f.project), "the next check waits for encryptedRecheck")
	transcripts.unsealedAt.Delete(f.project)
	require.Equal(t, ModeEncrypted, transcripts.Mode(ctx, f.project), "every message is sealed")

	flags.SetFlag(feature.FlagChatTranscriptEncrypted, project, false)
	require.Equal(t, ModeEncrypted, transcripts.Mode(ctx, f.project), "a flag turned off does not move the project back")
}

// The lists stay a floor under the flags: a listed project keeps its mode
// with every flag off, which is what a process that has not read the flag
// definitions yet sees.
func TestListedModeIsAFloorUnderFlags(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store).WithEncryptedProjects(f.project).WithModeFlags(testenv.NewLogger(t), &feature.InMemory{})
	require.Equal(t, ModeEncrypted, transcripts.Mode(t.Context(), f.project))
}

// A flag can turn on a project whose organization has no transcript key yet:
// the first Prepare for it provisions one, and later ones do not.
func TestFlaggedProjectProvisionsItsOrganizationOnce(t *testing.T) {
	t.Parallel()
	f := setup(t, false)
	ctx := t.Context()
	flags := &feature.InMemory{}
	flags.SetFlag(feature.FlagChatTranscriptShadow, f.project.String(), true)
	var calls atomic.Int32
	transcripts := NewTranscripts(f.store).WithModeFlags(testenv.NewLogger(t), flags).WithProvisioner(func(ctx context.Context, organizationID string) error {
		calls.Add(1)
		return f.keys.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor())
	})

	require.NoError(t, transcripts.Prepare(ctx, f.org, uuid.New()), "a plaintext project needs no key")
	require.Zero(t, calls.Load())
	require.NoError(t, transcripts.Prepare(ctx, f.org, f.project))
	require.NoError(t, transcripts.Prepare(ctx, f.org, f.project))
	require.Equal(t, int32(1), calls.Load())

	inserted := uuid.New()
	f.insert(t, transcripts, inserted)
	opened, err := transcripts.GetKitProjectionMessage(ctx, f.db, f.project, inserted)
	require.NoError(t, err)
	require.Equal(t, inserted, opened.ID)
}

// A process without a store trusts the flags, so a read for a flagged project
// goes through the plaintext guard.
func TestReadOnlyTranscriptsKnowFlaggedProjects(t *testing.T) {
	t.Parallel()
	flags := &feature.InMemory{}
	shadow, encrypted := uuid.New(), uuid.New()
	flags.SetFlag(feature.FlagChatTranscriptShadow, shadow.String(), true)
	flags.SetFlag(feature.FlagChatTranscriptEncrypted, encrypted.String(), true)
	transcripts := NewReadOnlyTranscripts(nil, nil).WithModeFlags(testenv.NewLogger(t), flags)

	listed, isEncrypted := transcripts.listed(t.Context(), shadow)
	require.True(t, listed)
	require.False(t, isEncrypted)
	listed, isEncrypted = transcripts.listed(t.Context(), encrypted)
	require.True(t, listed)
	require.True(t, isEncrypted)
	require.ErrorIs(t, transcripts.checkOpenable(t.Context(), encrypted, "test"), ErrPlaintextRead)
}

// Concurrent callers never lower a project's mode.
func TestRaiseNeverLowersTheMode(t *testing.T) {
	t.Parallel()
	transcripts := NewTranscripts(nil)
	project := uuid.New()
	var wg sync.WaitGroup
	for i := range 64 {
		mode := ModeShadow
		if i%2 == 0 {
			mode = ModeEncrypted
		}
		wg.Go(func() { transcripts.raise(project, mode) })
	}
	wg.Wait()
	require.Equal(t, ModeEncrypted, transcripts.reachedMode(project))
}

// coldFlags is a provider whose definitions have not loaded: every flag is
// undecided until load is called.
type coldFlags struct {
	*feature.InMemory
	loaded atomic.Bool
}

func (c *coldFlags) load() { c.loaded.Store(true) }

func (c *coldFlags) FlagDefinitionsConfirmedAt() (time.Time, bool) {
	return time.Now(), c.loaded.Load()
}

func (c *coldFlags) EvaluateFlagLocal(ctx context.Context, flag feature.Flag, distinctID string, groups, properties map[string]string) (feature.Evaluation, error) {
	if !c.loaded.Load() {
		return feature.EvaluationIndeterminate, nil
	}
	evaluation, err := c.InMemory.EvaluateFlagLocal(ctx, flag, distinctID, groups, properties)
	if err != nil {
		return evaluation, fmt.Errorf("evaluate in-memory flag: %w", err)
	}
	return evaluation, nil
}

// A process that has just started waits for the first flag definitions, so
// it does not read or write a flagged project in a lower mode meanwhile.
func TestModeWaitsForTheFirstFlagDefinitions(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	flags := &coldFlags{InMemory: &feature.InMemory{}}
	flags.SetFlag(feature.FlagChatTranscriptShadow, f.project.String(), true)
	transcripts := NewTranscripts(f.store).WithModeFlags(testenv.NewLogger(t), flags)

	got := make(chan Mode, 1)
	go func() { got <- transcripts.Mode(t.Context(), f.project) }()
	select {
	case mode := <-got:
		t.Fatalf("Mode returned %v before the flags loaded", mode)
	case <-time.After(3 * flagsLoadPoll):
	}
	flags.load()
	require.Equal(t, ModeShadow, <-got)
}

// Flags that never load stop holding reads and writes after the wait.
func TestModeStopsWaitingForFlagsThatNeverLoad(t *testing.T) {
	t.Parallel()
	flags := &coldFlags{InMemory: &feature.InMemory{}}
	transcripts := NewTranscripts(nil)
	transcripts.flags = flags
	transcripts.flagsLoaded = make(chan struct{})
	transcripts.awaitFlagDefinitions(2 * flagsLoadPoll)
	require.Equal(t, ModePlaintext, transcripts.knownMode(t.Context(), uuid.New()))
}

// After WaitForModeFlags, a lookup does not wait for the flags, so a request
// whose deadline has passed still gets the flagged mode.
func TestWaitForModeFlagsKeepsTheWaitOutOfRequests(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	flags := &coldFlags{InMemory: &feature.InMemory{}}
	flags.SetFlag(feature.FlagChatTranscriptShadow, f.project.String(), true)
	transcripts := NewTranscripts(f.store).WithModeFlags(testenv.NewLogger(t), flags)

	waited := make(chan struct{})
	go func() {
		transcripts.WaitForModeFlags(t.Context())
		close(waited)
	}()
	select {
	case <-waited:
		t.Fatal("WaitForModeFlags returned before the flags loaded")
	case <-time.After(3 * flagsLoadPoll):
	}
	flags.load()
	<-waited

	expired, cancel := context.WithCancel(t.Context())
	cancel()
	require.Equal(t, ModeShadow, transcripts.Mode(expired, f.project))
}

// ConfirmedMode does not read a flag it cannot evaluate as off, so a caller
// that keeps the answer, like a backfill plan, never keeps a guess.
func TestConfirmedModeFailsWhileTheFlagsAreUndecided(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	flags := &coldFlags{InMemory: &feature.InMemory{}}
	flags.SetFlag(feature.FlagChatTranscriptShadow, f.project.String(), true)
	transcripts := NewTranscripts(f.store)
	transcripts.flags = flags
	transcripts.logger = testenv.NewLogger(t)
	transcripts.flagsLoaded = make(chan struct{})
	transcripts.awaitFlagDefinitions(2 * flagsLoadPoll)

	_, err := transcripts.ConfirmedMode(t.Context(), f.project)
	require.ErrorIs(t, err, ErrModeUndecided)

	flags.load()
	mode, err := transcripts.ConfirmedMode(t.Context(), f.project)
	require.NoError(t, err)
	require.Equal(t, ModeShadow, mode)
}

// A project already in shadow mode can be backfilled while the encrypted flag
// cannot be evaluated, as when PostHog has no such flag.
func TestConfirmedModeAcceptsAShadowProjectWithUndecidedFlags(t *testing.T) {
	t.Parallel()
	f := setup(t, true)
	transcripts := NewTranscripts(f.store, f.project)
	transcripts.flags = &coldFlags{InMemory: &feature.InMemory{}}

	mode, err := transcripts.ConfirmedMode(t.Context(), f.project)
	require.NoError(t, err)
	require.Equal(t, ModeShadow, mode)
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

	shadow := NewTranscripts(f.store, f.project)
	shadow.provision = func(ctx context.Context, organizationID string) error {
		return f.keys.Provisioner.EnsureUseCase(ctx, organizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor())
	}
	page, err := shadow.Backfill(t.Context(), f.org, f.project, uuid.Nil, uuid.Nil, 10)
	require.NoError(t, err)
	require.Equal(t, BackfillPage{After: id, Passed: 1, Sealed: 1}, page)

	page, err = NewTranscripts(f.store).WithEncryptedProjects(f.project).Backfill(t.Context(), f.org, f.project, uuid.Nil, uuid.Nil, 10)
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
	shadow := NewTranscripts(f.store, f.project)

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
	unsealed, err := f.store.HasUnsealedMessages(t.Context(), f.project)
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
