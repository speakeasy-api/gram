package channels

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/channels/messagebodies"
	"github.com/speakeasy-api/gram/server/internal/channels/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func requireSealed(t *testing.T, f *fixture, seq int64) {
	t.Helper()
	stored, err := repo.New(f.db).FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), Seq: seq,
	})
	require.NoError(t, err)
	require.False(t, stored.Body.Valid, "message %d still keeps a plaintext body", seq)
	require.True(t, stored.BodyOrgEncrypted.Valid, "message %d has no sealed body", seq)
}

func TestSealPlaintextMessagesSealsLiveAndRemovedMessages(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_seal_plaintext")
	alice, thread := threadWithMessage(t, f, "Already sealed")
	removed := insertPlaintextMessage(t, f, alice, thread, "Removed by retention")
	live := insertPlaintextMessage(t, f, alice, thread, "Still in the thread")

	// Retention soft-deletes the first two messages and leaves the rest.
	require.NoError(t, repo.New(f.db).FixtureAgeMessages(t.Context(), repo.FixtureAgeMessagesParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), AgeDays: 200, ThroughSeq: removed,
	}))
	swept, err := f.handler.RunRetention(t.Context(), time.Now())
	require.NoError(t, err)
	require.Equal(t, 2, swept.Messages)

	bodies := messagebodies.New(f.keys.Service, f.keys.Provisioner)
	result, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), "")
	require.NoError(t, err)
	require.Equal(t, 2, result.Messages)
	require.False(t, result.Pending)

	requireSealed(t, f, removed)
	requireSealed(t, f, live)
	read := f.post(t, "alice", "channels_read", map[string]any{"cursor": removed})
	require.Equal(t, "Still in the thread", onlyMessageText(t, read["messages"]))

	again, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), "")
	require.NoError(t, err)
	require.Equal(t, SealResult{Projects: 0, Messages: 0, Pending: false, Deferred: 0, Next: ""}, again, "a finished backfill finds nothing to seal")
}

func TestSealPlaintextMessagesRespectsItsBatch(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_seal_batch")
	alice, thread := threadWithMessage(t, f, "Already sealed")
	first := insertPlaintextMessage(t, f, alice, thread, "First")
	second := insertPlaintextMessage(t, f, alice, thread, "Second")

	bodies := messagebodies.New(f.keys.Service, f.keys.Provisioner)
	bounds := Retention{Batch: 1, Organizations: 100}
	result, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), bounds, "")
	require.NoError(t, err)
	require.Equal(t, 1, result.Messages)
	require.True(t, result.Pending, "a full batch must ask for another pass")

	result, err = SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), bounds, "")
	require.NoError(t, err)
	require.Equal(t, 1, result.Messages)

	requireSealed(t, f, first)
	requireSealed(t, f, second)
	read := f.post(t, "alice", "channels_read", map[string]any{"cursor": first - 1})
	items, ok := read["messages"].([]any)
	require.True(t, ok, "expected a message list, got %T", read["messages"])
	texts := []string{}
	for _, item := range items {
		texts = append(texts, stringOf(t, mapOf(t, item)["text"]))
	}
	require.Equal(t, []string{"First", "Second"}, texts)
}

func TestSealPlaintextMessagesLeavesLockedMessagesForALaterTick(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_seal_locked")
	alice, thread := threadWithMessage(t, f, "Already sealed")
	held := insertPlaintextMessage(t, f, alice, thread, "Held elsewhere")
	free := insertPlaintextMessage(t, f, alice, thread, "Free to seal")

	// Another transaction holds the first plaintext message.
	other, err := f.db.Begin(t.Context()) //nolint:glint // notestingrawsql: the row lock another transaction holds is the behavior under test.
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Rollback(context.Background()) })
	locked, err := repo.New(other).LockPlaintextMessages(t.Context(), repo.LockPlaintextMessagesParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), ResultLimit: 1,
	})
	require.NoError(t, err)
	require.Len(t, locked, 1)

	bodies := messagebodies.New(f.keys.Service, f.keys.Provisioner)
	result, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), "")
	require.NoError(t, err)
	require.Equal(t, 1, result.Messages)
	require.False(t, result.Pending, "a held message must not make the pass spin")

	stored, err := repo.New(f.db).FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), Seq: held,
	})
	require.NoError(t, err)
	require.True(t, stored.Body.Valid, "the held message was sealed")
	requireSealed(t, f, free)
}

func TestSealingStartPicksAProjectThatKeepsPlaintext(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_seal_start")
	alice, thread := threadWithMessage(t, f, "Already sealed")

	start, err := SealingStart(t.Context(), f.db)
	require.NoError(t, err)
	require.Empty(t, start, "no project keeps plaintext yet")

	plaintext := insertPlaintextMessage(t, f, alice, thread, "Written in plaintext")
	start, err = SealingStart(t.Context(), f.db)
	require.NoError(t, err)
	require.NotEmpty(t, start)

	// The only project is the start, so a pass from it reaches the end at once
	// and the wrap to the first project seals it.
	bodies := messagebodies.New(f.keys.Service, f.keys.Provisioner)
	fromStart, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), start)
	require.NoError(t, err)
	require.Equal(t, SealResult{Projects: 0, Messages: 0, Pending: false, Deferred: 0, Next: ""}, fromStart)
	wrapped, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), "")
	require.NoError(t, err)
	require.Equal(t, 1, wrapped.Messages)
	requireSealed(t, f, plaintext)

	start, err = SealingStart(t.Context(), f.db)
	require.NoError(t, err)
	require.Empty(t, start, "a finished backfill has no start")
}

func TestSealPlaintextMessagesSealsDisabledOrganizationsWithAKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_seal_disabled_org_key")
	// The sealed post provisions the organization's Channels key.
	alice, thread := threadWithMessage(t, f, "Already sealed")
	plaintext := insertPlaintextMessage(t, f, alice, thread, "Written in plaintext")
	require.NoError(t, repo.New(f.db).FixtureDisableOrganization(t.Context(), testOrg))

	bodies := messagebodies.New(f.keys.Service, f.keys.Provisioner)
	result, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), "")
	require.NoError(t, err)
	require.Equal(t, 1, result.Messages, "an existing key still seals a disabled organization's plaintext")
	requireSealed(t, f, plaintext)
}

func TestSealPlaintextMessagesSkipsDisabledOrganizationsWithoutAKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "channels_seal_disabled_org_no_key")
	alice, thread := threadWithMessage(t, f, "Already sealed")
	plaintext := insertPlaintextMessage(t, f, alice, thread, "Written in plaintext")

	// Without an active key, none can be provisioned for a disabled
	// organization, so the sweep leaves its plaintext alone instead of failing
	// on it every tick.
	q := repo.New(f.db)
	require.NoError(t, q.FixtureRetireChannelsDataKeys(t.Context(), testOrg))
	require.NoError(t, q.FixtureDisableOrganization(t.Context(), testOrg))

	start, err := SealingStart(t.Context(), f.db)
	require.NoError(t, err)
	require.Empty(t, start, "a disabled organization without a key is not a sealing start")

	bodies := messagebodies.New(f.keys.Service, f.keys.Provisioner)
	result, err := SealPlaintextMessages(t.Context(), f.db, bodies, testenv.NewLogger(t), DefaultRetention(), "")
	require.NoError(t, err)
	require.Equal(t, SealResult{Projects: 0, Messages: 0, Pending: false, Deferred: 0, Next: ""}, result)

	stored, err := q.FixtureGetMessageStorage(t.Context(), repo.FixtureGetMessageStorageParams{
		OrganizationID: testOrg, ProjectID: f.projectID(t, testOrg), Seq: plaintext,
	})
	require.NoError(t, err)
	require.True(t, stored.Body.Valid, "the disabled organization's plaintext is kept")
}
