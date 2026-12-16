package remotesessions_test

import (
	"context"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets/clientsecretstest"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// A limit change that cannot take a grant another transaction holds for the
// whole budget gives up with a retryable conflict, before it changes
// anything: the client keeps its limits and the grant its deadlines.
func TestUpdateRemoteSessionClient_BusyGrantsLeaveTheClientUnchanged(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-busy", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-busy")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "busy-client")
	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(8 * 3600)})
	require.NoError(t, err)
	grant := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("busy-grant"), userIssuerID.String(), clientID)
	before, err := q.GetRemoteSessionRowFixture(ctx, grant.ID)
	require.NoError(t, err)

	holder := testenv.BeginTx(t, ctx, ti.conn)
	_, err = sessiondeadlines.Lock(ctx, holder, uuid.MustParse(clientID), sessiondeadlines.LockOptions{})
	require.NoError(t, err)
	var busy atomic.Int32
	ti.service.SetLimitLockBudget(300*time.Millisecond, func() { busy.Add(1) })

	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(2 * 3600)})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "Some connections are busy. Try again in a moment.")
	require.Positive(t, busy.Load(), "it retried before giving up")
	require.NoError(t, holder.Rollback(ctx))

	got, err := ti.service.GetRemoteSessionClient(ctx, &clientsgen.GetRemoteSessionClientPayload{ID: clientID})
	require.NoError(t, err)
	require.Equal(t, new(8*3600), got.SessionMaximumDurationSeconds, "the client keeps its limits")
	after, err := q.GetRemoteSessionRowFixture(ctx, grant.ID)
	require.NoError(t, err)
	require.Equal(t, before.SessionExpiresAt, after.SessionExpiresAt, "the grant keeps its deadlines")
	require.False(t, after.Deleted)
}

// A sign-in revocation cascade that retires one subject's grant and then
// another's, in the reverse of grant-id order, does not deadlock with
// deadline maintenance: maintenance takes every grant of the client at once
// or none, so it never holds the lower grant while waiting for the higher.
func TestDeadlineMaintenanceDoesNotDeadlockWithARevocationCascade(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-cascade", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-cascade")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "cascade-client")
	clientUUID := uuid.MustParse(clientID)
	lowerSubject, higherSubject := urn.NewUserSubject("cascade-lower"), urn.NewUserSubject("cascade-higher")
	lower := insertRemoteSession(t, ctx, ti.conn, lowerSubject, userIssuerID.String(), clientID)
	mark := time.Now()
	require.Eventually(t, func() bool { return time.Since(mark) > 3*time.Millisecond }, time.Second, time.Millisecond)
	higher := insertRemoteSession(t, ctx, ti.conn, higherSubject, userIssuerID.String(), clientID)
	require.Less(t, lower.ID.String(), higher.ID.String())

	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)
	enc := testenv.NewEncryptionClient(t)
	revoker := remotesessions.NewUpstreamRevoker(testenv.NewLogger(t), testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), ti.conn, enc, clientsecretstest.New(t, ti.conn, enc), upstreamtokenstest.New(t, ti.conn, enc), policy, nil)

	// The cascade retires the higher grant first.
	cascade := testenv.BeginTx(t, ctx, ti.conn)
	creds, err := revoker.SoftDeleteSubjectSessionsForCredentials(ctx, cascade, higherSubject, userIssuerID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, []uuid.UUID{uuid.New()})
	require.NoError(t, err)
	require.Len(t, creds, 1)

	// Deadline maintenance runs now: the lower grant is free, the higher held.
	var busy atomic.Int32
	maintained := make(chan error, 1)
	go func() {
		tx, err := ti.conn.Begin(context.WithoutCancel(ctx)) //nolint:glint // notestingrawsql: transaction boundary only; the locks use generated SQLc methods.
		if err != nil {
			maintained <- err
			return
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := repo.New(tx).LockRemoteSessionClientForAuthMethodWrite(ctx, repo.LockRemoteSessionClientForAuthMethodWriteParams{ID: clientUUID, ProjectID: projectID}); err != nil {
			maintained <- err
			return
		}
		if _, err := sessiondeadlines.Recompute(ctx, tx, clientUUID, sessiondeadlines.LockOptions{Budget: 10 * time.Second, OnBusy: func() { busy.Add(1) }}); err != nil {
			maintained <- err
			return
		}
		maintained <- tx.Commit(ctx)
	}()
	require.Eventually(t, func() bool { return busy.Load() > 0 }, 5*time.Second, 10*time.Millisecond, "maintenance finds the higher grant held")

	// The cascade now retires the lower grant. Maintenance does not hold it.
	creds, err = revoker.SoftDeleteSubjectSessionsForCredentials(ctx, cascade, lowerSubject, userIssuerID, *authCtx.ProjectID, authCtx.ActiveOrganizationID, []uuid.UUID{uuid.New()})
	require.NoError(t, err, "no deadlock with maintenance")
	require.Len(t, creds, 1)
	require.NoError(t, cascade.Commit(ctx))
	require.NoError(t, <-maintained)
}

// contentionFixture is a project client with one inactivity limit and one
// grant whose last use leaves it idleIn from its inactivity deadline.
type contentionFixture struct {
	clientID   string
	clientUUID uuid.UUID
	projectID  uuid.NullUUID
	grant      repo.RemoteSession
	lastUse    time.Time
}

func newContentionFixture(t *testing.T, ctx context.Context, ti *testInstance, slug string, idleIn time.Duration) contentionFixture {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	f := contentionFixture{projectID: uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}}
	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-"+slug, "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-"+slug)
	f.clientID = createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), slug+"-client")
	f.clientUUID = uuid.MustParse(f.clientID)
	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: f.clientID, SessionInactivityTimeoutSeconds: new(3600)})
	require.NoError(t, err)
	f.grant = insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject(slug), userIssuerID.String(), f.clientID)
	f.lastUse = time.Now().Add(-time.Hour + idleIn).Truncate(time.Microsecond)
	require.NoError(t, repo.New(ti.conn).SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: f.lastUse, Valid: true, InfinityModifier: pgtype.Finite},
		ID:           f.grant.ID,
		ProjectID:    f.projectID,
	}))
	return f
}

func (f contentionFixture) token() remotesessions.UpstreamToken {
	return remotesessions.UpstreamToken{Token: "upstream-access-token", RemoteSessionClientID: f.clientUUID, RemoteSessionID: f.grant.ID, RemoteSessionGrantGeneration: f.grant.GrantGeneration}
}

// pausedUpdate starts a client update that stops in the hook after it stores
// the new deadlines, until release is called. release is idempotent and
// registered for cleanup, so a failing test never leaves the update blocked.
func pausedUpdate(t *testing.T, ctx context.Context, ti *testInstance, payload *clientsgen.UpdateRemoteSessionClientPayload) (release func(), result <-chan error) {
	t.Helper()
	inStore := make(chan struct{})
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	ti.service.SetAfterLimitStore(func(context.Context) {
		close(inStore)
		<-gate
	})
	updated := make(chan error, 1)
	go func() {
		_, err := ti.service.UpdateRemoteSessionClient(ctx, payload)
		updated <- err
	}()
	select {
	case <-inStore:
	case err := <-updated:
		t.Fatalf("the update returned before storing the deadlines: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the update never stored the deadlines")
	}
	return release, updated
}

// Raising or removing a limit does not revive a connection the old limits had
// already ended before the change began: a grant past its old deadline when
// the change takes the grants is retired. A grant still live then is judged
// by the new limits from the commit on, so one whose old inactivity deadline
// passes during the change's own lock-and-commit window continues under the
// longer timeout the administrator just set.
func TestUpdateRemoteSessionClient_GrantsLiveWhenTheChangeBeginsFollowTheNewLimit(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	f := newContentionFixture(t, ctx, ti, "expires-during", 3*time.Second)
	expired := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("expires-during-expired"), f.grant.UserSessionIssuerID.String(), f.clientID)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-3 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
		ID:           expired.ID,
		ProjectID:    f.projectID,
	}))

	release, updated := pausedUpdate(t, ctx, ti, &clientsgen.UpdateRemoteSessionClientPayload{ID: f.clientID, SessionInactivityTimeoutSeconds: new(2 * 3600)})
	require.Eventually(t, func() bool { return time.Now().After(f.lastUse.Add(time.Hour + 100*time.Millisecond)) }, 10*time.Second, 10*time.Millisecond)
	release()
	require.NoError(t, <-updated)

	got, err := q.GetRemoteSessionRowFixture(ctx, expired.ID)
	require.NoError(t, err)
	require.True(t, got.Deleted, "a grant the old limit had ended before the change is retired, not revived")
	_, err = q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: f.grant.SubjectUrn, RemoteSessionClientID: f.clientUUID})
	require.NoError(t, err, "a grant live when the change began continues under the new limit")
}

// A grant whose old inactivity deadline passed just before a limit change
// may have been used with its stamp still on the way, so the change cannot
// decide it: it fails as busy with nothing applied.
func TestUpdateRemoteSessionClient_BusyWhenAGrantJustReachedItsDeadline(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	f := newContentionFixture(t, ctx, ti, "just-reached", -2*time.Second)

	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: f.clientID, SessionInactivityTimeoutSeconds: new(2 * 3600)})
	requireOopsCode(t, err, oops.CodeConflict)
	got, err := ti.service.GetRemoteSessionClient(ctx, &clientsgen.GetRemoteSessionClientPayload{ID: f.clientID})
	require.NoError(t, err)
	require.Equal(t, new(3600), got.SessionInactivityTimeoutSeconds, "the client keeps its old limit")
	row, err := q.GetRemoteSessionRowFixture(ctx, f.grant.ID)
	require.NoError(t, err)
	require.False(t, row.Deleted)
}

// A use during a limit change waits for the change to commit instead of
// being lost, and a grant used during the change is never retired, even if
// its old inactivity deadline passes before the commit.
func TestUpdateRemoteSessionClient_NeverRetiresAGrantUsedDuringTheChange(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	f := newContentionFixture(t, ctx, ti, "used-during", 3*time.Second)

	release, updated := pausedUpdate(t, ctx, ti, &clientsgen.UpdateRemoteSessionClientPayload{ID: f.clientID, SessionInactivityTimeoutSeconds: new(2 * 3600)})
	stamped := make(chan error, 1)
	go func() { stamped <- f.token().RecordUse(context.WithoutCancel(ctx), ti.conn) }()
	require.Eventually(t, func() bool { return time.Now().After(f.lastUse.Add(time.Hour + 100*time.Millisecond)) }, 10*time.Second, 10*time.Millisecond)
	release()
	require.NoError(t, <-updated)

	err := <-stamped
	if err != nil {
		require.ErrorIs(t, err, remotesessions.ErrUseStampSkipped)
	}
	got, err := q.GetRemoteSessionRowFixture(ctx, f.grant.ID)
	require.NoError(t, err)
	require.False(t, got.Deleted, "a grant used during the change is never retired")
}

// A use while a limit change is still trying to take the client's grants is
// recorded at once: the change holds the client row but no grant, and the
// stamp does not lock the client. The change then sees the use and keeps the
// grant even though its previous inactivity deadline passed meanwhile.
func TestUpdateRemoteSessionClient_SeesAUseMadeWhileItWaitsForGrants(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	f := newContentionFixture(t, ctx, ti, "use-while-waiting", 2*time.Second)
	// Another grant of the client is held, so the change retries.
	other := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("use-while-waiting-other"), f.grant.UserSessionIssuerID.String(), f.clientID)
	holder := testenv.BeginTx(t, ctx, ti.conn)
	require.NoError(t, repo.New(holder).SetRemoteSessionDeadlines(ctx, repo.SetRemoteSessionDeadlinesParams{
		SessionExpiresAt: other.SessionExpiresAt, SessionIdleExpiresAt: other.SessionIdleExpiresAt, ID: other.ID, RemoteSessionClientID: f.clientUUID,
	}))
	var busy atomic.Int32
	ti.service.SetLimitLockBudget(30*time.Second, func() { busy.Add(1) })
	updated := make(chan error, 1)
	go func() {
		_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: f.clientID, SessionInactivityTimeoutSeconds: new(2 * 3600)})
		updated <- err
	}()
	require.Eventually(t, func() bool { return busy.Load() > 0 }, 10*time.Second, 10*time.Millisecond)

	sendCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	used := time.Now()
	require.NoError(t, f.token().RecordUse(sendCtx, ti.conn), "the stamp is not held up by the change")
	got, err := q.GetRemoteSessionRowFixture(ctx, f.grant.ID)
	require.NoError(t, err)
	require.WithinDuration(t, used, got.LastUsedAt.Time, time.Second, "the use is recorded at once")

	// The previous deadline passes before the change can take the grants.
	require.Eventually(t, func() bool { return time.Now().After(f.lastUse.Add(time.Hour + 100*time.Millisecond)) }, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, <-updated)

	got, err = q.GetRemoteSessionRowFixture(ctx, f.grant.ID)
	require.NoError(t, err)
	require.False(t, got.Deleted, "the used grant is kept")
	requireDeadline(t, got.LastUsedAt.Time.Add(2*time.Hour), got.SessionIdleExpiresAt, "and its deadline counts from the use under the new timeout")
}

// A use stamp that finds its grant held by a limit change waits for the
// change to commit, then moves the deadline the change stored: a timeout
// enabled by the change is not overwritten with none.
func TestRecordUseAfterALimitChangeUsesTheNewTimeout(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-stamp-after-change")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-stamp-after-change")
	session, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{SubjectUrn: urn.NewUserSubject("stamp-after-change"), UserSessionIssuerID: userIssuerID, RemoteSessionClientID: clientID, Scopes: []string{}})
	require.NoError(t, err)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: time.Now().Add(-30 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
		ID:           session.ID,
		ProjectID:    projectID,
	}))

	// A limit change that enables a one-hour timeout, holding the grant.
	change := testenv.BeginTx(t, ctx, ti.conn)
	_, err = repo.New(change).LockRemoteSessionClientForAuthMethodWrite(ctx, repo.LockRemoteSessionClientForAuthMethodWriteParams{ID: clientID, ProjectID: projectID})
	require.NoError(t, err)
	_, err = repo.New(change).UpdateRemoteSessionClient(ctx, repo.UpdateRemoteSessionClientParams{SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 3600, Valid: true}, ID: clientID, ProjectID: projectID})
	require.NoError(t, err)
	written, err := sessiondeadlines.Recompute(ctx, change, clientID, sessiondeadlines.LockOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, written)
	changePID, err := testrepo.New(change).BackendPIDFixture(ctx)
	require.NoError(t, err)

	token := remotesessions.UpstreamToken{Token: "upstream-access-token", RemoteSessionClientID: clientID, RemoteSessionID: session.ID, RemoteSessionGrantGeneration: session.GrantGeneration}
	used := time.Now()
	stamped := make(chan error, 1)
	go func() { stamped <- token.RecordUse(context.WithoutCancel(ctx), ti.conn) }()
	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(ti.conn).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: changePID, QueryPattern: "%TouchRemoteSessionLastUsed%"})
		return err == nil && blocked
	}, 5*time.Second, 5*time.Millisecond, "the stamp waits for the grant the change holds")
	require.NoError(t, change.Commit(ctx))
	require.NoError(t, <-stamped)

	got, err := q.GetRemoteSessionRowFixture(ctx, session.ID)
	require.NoError(t, err)
	require.WithinDuration(t, used, got.LastUsedAt.Time, time.Second)
	requireDeadline(t, got.LastUsedAt.Time.Add(time.Hour), got.SessionIdleExpiresAt, "the stamp moves the deadline the change stored")
}

// A use stamp never holds up a request for long: when its grant stays held
// past the stamp's lock timeout, it gives up and reports the skip.
func TestRecordUseGivesUpOnAGrantHeldTooLong(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	q := repo.New(ti.conn)
	f := newContentionFixture(t, ctx, ti, "stamp-timeout", 30*time.Minute)
	holder := testenv.BeginTx(t, ctx, ti.conn)
	require.NoError(t, repo.New(holder).SetRemoteSessionDeadlines(ctx, repo.SetRemoteSessionDeadlinesParams{
		SessionExpiresAt: pgtype.Timestamptz{}, SessionIdleExpiresAt: pgtype.Timestamptz{}, ID: f.grant.ID, RemoteSessionClientID: f.clientUUID,
	}))

	start := time.Now()
	err := f.token().RecordUse(ctx, ti.conn)
	require.ErrorIs(t, err, remotesessions.ErrUseStampSkipped)
	require.Less(t, time.Since(start), 3*time.Second, "the stamp gives up quickly")
	require.NoError(t, holder.Rollback(ctx))
	got, err := q.GetRemoteSessionRowFixture(ctx, f.grant.ID)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Time.Equal(f.lastUse), "nothing was stamped")
}
