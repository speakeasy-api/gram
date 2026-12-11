package authclientbackfill

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/cmd/tools/migrations/remotesessiondeadlines"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// Attachment provisioning locks the connection after its client, the order
// grant authorization, client limit changes and the stored-deadlines backfill
// use. A deadline writer that holds the client and then locks the attached
// connection therefore never deadlocks with provisioning.
func TestLockAttachmentTakesTheClientBeforeTheConnection(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	registration := f.client("subject")
	owner := f.member()
	binding := f.attach(f.agent(owner), registration, "user:"+owner, owner, 0)

	// A deadline writer holds the client, as a limit change or the backfill
	// does before it locks the client's grants.
	writer := testenv.BeginTx(t, ctx, f.pool)
	_, err := remotesessionsrepo.New(writer).LockRemoteSessionClientForAuthMethodWrite(ctx, remotesessionsrepo.LockRemoteSessionClientForAuthMethodWriteParams{ID: registration, ProjectID: uuid.NullUUID{UUID: f.projectID, Valid: true}})
	require.NoError(t, err)
	writerPID, err := testrepo.New(writer).BackendPIDFixture(ctx)
	require.NoError(t, err)

	provisioned := make(chan error, 1)
	go func() {
		tx, err := f.pool.Begin(context.WithoutCancel(ctx)) //nolint:glint // notestingrawsql: transaction boundary only; the locks use generated SQLc methods.
		if err != nil {
			provisioned <- err
			return
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, _, err := lockAttachment(ctx, New(tx), f.orgID, binding); err != nil {
			provisioned <- err
			return
		}
		provisioned <- tx.Commit(ctx)
	}()
	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(f.pool).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: writerPID, QueryPattern: "%LockAttachmentConfiguration%"})
		return err == nil && blocked
	}, 10*time.Second, 10*time.Millisecond, "provisioning waits on the client before it holds the connection")

	// The writer now locks the attached connection; nothing to change.
	written, err := sessiondeadlines.Recompute(ctx, writer, registration, sessiondeadlines.LockOptions{})
	require.NoError(t, err, "the writer does not deadlock with provisioning")
	require.Zero(t, written)
	require.NoError(t, writer.Commit(ctx))
	require.NoError(t, <-provisioned)
}

// The stored-deadlines backfill, with nothing to change, waits for a
// provisioning transaction that already holds the attachment and then
// completes.
func TestStoredDeadlinesBackfillWaitsForAttachmentProvisioning(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	ctx := t.Context()
	registration := f.client("subject")
	owner := f.member()
	binding := f.attach(f.agent(owner), registration, "user:"+owner, owner, 0)
	// The client has limits and the connection already stores the deadlines
	// they set, so the backfill locks the client and the connection but has
	// nothing to change.
	require.NoError(t, remotesessionsrepo.New(f.pool).SetRemoteSessionClientLifetimeFixture(ctx, remotesessionsrepo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 3600, Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{},
		ID:                              registration,
		ProjectID:                       uuid.NullUUID{UUID: f.projectID, Valid: true},
	}))

	provisioning := testenv.BeginTx(t, ctx, f.pool)
	_, live, err := lockAttachment(ctx, New(provisioning), f.orgID, binding)
	require.NoError(t, err)
	require.True(t, live)
	provisioningPID, err := testrepo.New(provisioning).BackendPIDFixture(ctx)
	require.NoError(t, err)

	done := make(chan remotesessiondeadlines.Report, 1)
	go func() {
		report, err := remotesessiondeadlines.Run(ctx, f.pool, remotesessiondeadlines.Options{Apply: true, BatchSize: 10})
		assert.NoError(t, err)
		done <- report
	}()
	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(f.pool).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: provisioningPID, QueryPattern: "%"})
		return err == nil && blocked
	}, 10*time.Second, 10*time.Millisecond, "the backfill waits for provisioning")
	require.NoError(t, provisioning.Commit(ctx))
	report := <-done
	require.Zero(t, report.Updated, "nothing to change")
	require.Zero(t, report.After.LimitedPending)
}
