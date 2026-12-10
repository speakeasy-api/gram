package remotesessions_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	clientsgen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func requireDeadline(t *testing.T, want time.Time, got pgtype.Timestamptz, msg string) {
	t.Helper()
	require.True(t, got.Valid, "%s: want %s, got no deadline", msg, want)
	require.WithinDuration(t, want, got.Time, time.Millisecond, msg)
}

func requireNoDeadline(t *testing.T, got pgtype.Timestamptz, msg string) {
	t.Helper()
	require.False(t, got.Valid, "%s: got %s", msg, got.Time)
}

// Authorizing a grant stores the deadlines its client's limits set from that
// moment: the maximum from the authorization, the inactivity deadline from it
// too but never past the maximum. A client without limits stores neither.
func TestUpsertRemoteSessionGrantStoresDeadlines(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-stored-deadlines")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-stored-deadlines")
	setLimits := func(inactivity, maximum time.Duration) {
		t.Helper()
		require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
			SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32(inactivity / time.Second), Valid: inactivity > 0},
			SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32(maximum / time.Second), Valid: maximum > 0},
			ID:                              clientID,
			ProjectID:                       projectID,
		}))
	}
	authorize := func() repo.RemoteSession {
		t.Helper()
		session, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{
			SubjectUrn:            urn.NewUserSubject("stored-deadlines-subject"),
			UserSessionIssuerID:   userIssuerID,
			RemoteSessionClientID: clientID,
			Scopes:                []string{},
		})
		require.NoError(t, err)
		require.True(t, session.AuthorizedAt.Valid)
		return session
	}

	unlimited := authorize()
	requireNoDeadline(t, unlimited.SessionExpiresAt, "a client without a maximum sets none")
	requireNoDeadline(t, unlimited.SessionIdleExpiresAt, "a client without an inactivity timeout sets none")

	setLimits(time.Hour, 8*time.Hour)
	limited := authorize()
	require.Greater(t, limited.GrantGeneration, unlimited.GrantGeneration, "the re-authorization replaced the grant")
	requireDeadline(t, limited.AuthorizedAt.Time.Add(8*time.Hour), limited.SessionExpiresAt, "the maximum counts from the authorization")
	requireDeadline(t, limited.AuthorizedAt.Time.Add(time.Hour), limited.SessionIdleExpiresAt, "a new grant counts its inactivity from the authorization")

	setLimits(2*time.Hour, time.Hour)
	capped := authorize()
	requireDeadline(t, capped.AuthorizedAt.Time.Add(time.Hour), capped.SessionExpiresAt, "the maximum counts from the authorization")
	requireDeadline(t, capped.AuthorizedAt.Time.Add(time.Hour), capped.SessionIdleExpiresAt, "the inactivity deadline never passes the maximum")

	setLimits(time.Hour, 0)
	idleOnly := authorize()
	requireNoDeadline(t, idleOnly.SessionExpiresAt, "no maximum")
	requireDeadline(t, idleOnly.AuthorizedAt.Time.Add(time.Hour), idleOnly.SessionIdleExpiresAt, "an inactivity timeout alone")

	// Stored before the one-hour floor was validated on save; the computed
	// checks enforce an hour, and so does the stored deadline.
	setLimits(30*time.Minute, 0)
	floored := authorize()
	requireDeadline(t, floored.AuthorizedAt.Time.Add(time.Hour), floored.SessionIdleExpiresAt, "a sub-hour timeout is floored at an hour")
}

// A use stamp moves the inactivity deadline to the stamp plus the client's
// timeout, never past the maximum, and sets none when the client has no
// timeout.
func TestTouchRemoteSessionLastUsedMovesIdleDeadline(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-idle-deadline")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-idle-deadline")
	setLimits := func(inactivity, maximum time.Duration) {
		t.Helper()
		require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
			SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: int32(inactivity / time.Second), Valid: inactivity > 0},
			SessionMaximumDurationSeconds:   pgtype.Int4{Int32: int32(maximum / time.Second), Valid: maximum > 0},
			ID:                              clientID,
			ProjectID:                       projectID,
		}))
	}
	setLimits(time.Hour, 8*time.Hour)
	session, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{
		SubjectUrn:            urn.NewUserSubject("idle-deadline-subject"),
		UserSessionIssuerID:   userIssuerID,
		RemoteSessionClientID: clientID,
		Scopes:                []string{},
	})
	require.NoError(t, err)
	authorizedAt := session.AuthorizedAt.Time

	touch := func(now time.Time) repo.RemoteSession {
		t.Helper()
		_, err := q.TouchRemoteSessionLastUsed(ctx, repo.TouchRemoteSessionLastUsedParams{
			ID:                    session.ID,
			NowTs:                 pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
			RemoteSessionClientID: clientID,
			GrantGeneration:       session.GrantGeneration,
			UsedCutoff:            pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
		})
		require.NoError(t, err)
		got, err := q.GetRemoteSessionRowFixture(ctx, session.ID)
		require.NoError(t, err)
		return got
	}

	used := authorizedAt.Add(30 * time.Minute)
	got := touch(used)
	requireDeadline(t, used.Add(time.Hour), got.SessionIdleExpiresAt, "use moves the inactivity deadline")
	requireDeadline(t, authorizedAt.Add(8*time.Hour), got.SessionExpiresAt, "use never moves the maximum")

	nearMaximum := authorizedAt.Add(7*time.Hour + 30*time.Minute)
	setLimits(time.Hour, 8*time.Hour)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: nearMaximum.Add(-10 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
		ID:           session.ID,
		ProjectID:    projectID,
	}))
	got = touch(nearMaximum)
	requireDeadline(t, authorizedAt.Add(8*time.Hour), got.SessionIdleExpiresAt, "the inactivity deadline never passes the maximum")

	setLimits(0, 8*time.Hour)
	got = touch(nearMaximum.Add(10 * time.Minute))
	requireNoDeadline(t, got.SessionIdleExpiresAt, "a client without an inactivity timeout sets none")
	require.True(t, got.LastUsedAt.Time.Equal(nearMaximum.Add(10*time.Minute).Truncate(time.Microsecond)), "the use is still recorded")
}

// Changing a client's limits recomputes the stored deadlines of its live
// grants in the same update: a new limit sets them from each grant's start and
// last use, a changed one moves them, a cleared one removes them. A grant
// from before authorized_at existed counts from created_at. A tighter limit
// can end a live grant at once.
func TestUpdateRemoteSessionClient_RecomputesStoredDeadlines(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-recompute", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-recompute")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "recompute-client")
	clientUUID := uuid.MustParse(clientID)

	used := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("recompute-used"), userIssuerID.String(), clientID)
	authorizedAt := time.Now().Add(-3 * time.Hour).Truncate(time.Microsecond)
	lastUsedAt := time.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: lastUsedAt, Valid: true, InfinityModifier: pgtype.Finite},
		ID:           used.ID,
		ProjectID:    projectID,
	}))
	legacy := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("recompute-legacy"), userIssuerID.String(), clientID)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: time.Time{}, Valid: false, InfinityModifier: pgtype.Finite},
		ID:           legacy.ID,
		ProjectID:    projectID,
	}))

	row := func(id uuid.UUID) repo.RemoteSession {
		t.Helper()
		got, err := q.GetRemoteSessionRowFixture(ctx, id)
		require.NoError(t, err)
		require.False(t, got.Deleted)
		return got
	}
	legacyCreatedAt := row(legacy.ID).CreatedAt.Time
	requireNoDeadline(t, row(used.ID).SessionExpiresAt, "no limits yet")
	requireNoDeadline(t, row(used.ID).SessionIdleExpiresAt, "no limits yet")

	// Set.
	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(3600),
		SessionMaximumDurationSeconds:   new(8 * 3600),
	})
	require.NoError(t, err)
	got := row(used.ID)
	requireDeadline(t, authorizedAt.Add(8*time.Hour), got.SessionExpiresAt, "the maximum counts from the authorization")
	requireDeadline(t, lastUsedAt.Add(time.Hour), got.SessionIdleExpiresAt, "the inactivity deadline counts from the last use")
	got = row(legacy.ID)
	requireDeadline(t, legacyCreatedAt.Add(8*time.Hour), got.SessionExpiresAt, "a legacy grant counts its maximum from created_at")
	requireDeadline(t, legacyCreatedAt.Add(time.Hour), got.SessionIdleExpiresAt, "a legacy grant never used counts its inactivity from created_at")

	// Changed, through the organization endpoint.
	_, err = ti.service.UpdateClient(ctx, &orgclientsgen.UpdateClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(2 * 3600),
		SessionMaximumDurationSeconds:   new(24 * 3600),
	})
	require.NoError(t, err)
	got = row(used.ID)
	requireDeadline(t, authorizedAt.Add(24*time.Hour), got.SessionExpiresAt, "a raised maximum moves the deadline")
	requireDeadline(t, lastUsedAt.Add(2*time.Hour), got.SessionIdleExpiresAt, "a raised timeout moves the deadline")

	// Cleared.
	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                              clientID,
		SessionInactivityTimeoutSeconds: new(0),
	})
	require.NoError(t, err)
	got = row(used.ID)
	requireDeadline(t, authorizedAt.Add(24*time.Hour), got.SessionExpiresAt, "the other limit is independent")
	requireNoDeadline(t, got.SessionIdleExpiresAt, "a cleared timeout removes the deadline")

	_, err = q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: used.SubjectUrn, RemoteSessionClientID: clientUUID})
	require.NoError(t, err, "the grant is live under the current limits")

	// Tightened below the grant's age: it ends at once, without a tombstone.
	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                            clientID,
		SessionMaximumDurationSeconds: new(2 * 3600),
	})
	require.NoError(t, err)
	got = row(used.ID)
	requireDeadline(t, authorizedAt.Add(2*time.Hour), got.SessionExpiresAt, "a tighter maximum moves the deadline back")
	_, err = q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: used.SubjectUrn, RemoteSessionClientID: clientUUID})
	require.ErrorIs(t, err, pgx.ErrNoRows, "a grant past its new maximum is not used")

	// Cleared entirely: a later change cannot revive a grant that already ended.
	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{
		ID:                            clientID,
		SessionMaximumDurationSeconds: new(0),
	})
	require.NoError(t, err)
	ended, err := q.GetRemoteSessionRowFixture(ctx, used.ID)
	require.NoError(t, err)
	require.True(t, ended.Deleted, "the grant that ended under the tighter maximum is retired, not revived")
	got = row(legacy.ID)
	requireNoDeadline(t, got.SessionExpiresAt, "a cleared maximum removes the deadline")
	requireNoDeadline(t, got.SessionIdleExpiresAt, "no timeout either")
}

// A due use stamp never waits for a limit change or the backfill: it runs
// before an upstream request is sent. While another transaction holds the
// client row, the stamp skips, so it cannot write the old "no timeout" over
// the inactivity deadline the change stores. The use stays due, and the next
// stamp after the change commits moves the deadline under the new limits.
func TestTouchRemoteSessionLastUsedSkipsWhileLimitsChange(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-stamp-race")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-stamp-race")
	session, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{
		SubjectUrn:            urn.NewUserSubject("stamp-race-subject"),
		UserSessionIssuerID:   userIssuerID,
		RemoteSessionClientID: clientID,
		Scopes:                []string{},
	})
	require.NoError(t, err)
	lastUsedAt := time.Now().Add(-30 * time.Minute).Truncate(time.Microsecond)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: lastUsedAt, Valid: true, InfinityModifier: pgtype.Finite},
		ID:           session.ID,
		ProjectID:    projectID,
	}))

	// A limit change that enables a one-hour timeout, as the update handlers
	// run it, left open.
	tx := testenv.BeginTx(t, ctx, ti.conn)
	txq := repo.New(tx)
	_, err = txq.LockRemoteSessionClientForAuthMethodWrite(ctx, repo.LockRemoteSessionClientForAuthMethodWriteParams{ID: clientID, ProjectID: projectID})
	require.NoError(t, err)
	_, err = txq.UpdateRemoteSessionClient(ctx, repo.UpdateRemoteSessionClientParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 3600, Valid: true},
		ID:                              clientID,
		ProjectID:                       projectID,
	})
	require.NoError(t, err)
	written, err := sessiondeadlines.Recompute(ctx, tx, clientID)
	require.NoError(t, err)
	require.EqualValues(t, 1, written)

	stamp := func(now time.Time) error {
		stampCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := q.TouchRemoteSessionLastUsed(stampCtx, repo.TouchRemoteSessionLastUsedParams{
			ID:                    session.ID,
			NowTs:                 pgtype.Timestamptz{Time: now, Valid: true, InfinityModifier: pgtype.Finite},
			RemoteSessionClientID: clientID,
			GrantGeneration:       session.GrantGeneration,
			UsedCutoff:            pgtype.Timestamptz{Time: now.Add(-5 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
		}); err != nil {
			return fmt.Errorf("stamp: %w", err)
		}
		return nil
	}
	require.NoError(t, stamp(time.Now()), "the stamp does not wait for the client row")
	got, err := q.GetRemoteSessionRowFixture(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Time.Equal(lastUsedAt), "the stamp skipped while the change held the client")

	require.NoError(t, tx.Commit(ctx))
	got, err = q.GetRemoteSessionRowFixture(ctx, session.ID)
	require.NoError(t, err)
	requireDeadline(t, lastUsedAt.Add(time.Hour), got.SessionIdleExpiresAt, "the change stored the new inactivity deadline")

	now := time.Now().Truncate(time.Microsecond)
	require.NoError(t, stamp(now))
	got, err = q.GetRemoteSessionRowFixture(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Time.Equal(now), "the next stamp records the use")
	requireDeadline(t, now.Add(time.Hour), got.SessionIdleExpiresAt, "and moves the deadline under the new timeout")
}

// A limit change that waits for a grant another writer holds evaluates the
// grant's expiry only once it owns the row. A grant that passed its old
// maximum during the wait is retired, and its credentials revoked, rather
// than revived by the removed limit.
func TestUpdateRemoteSessionClient_RetiresGrantThatExpiredWhileLocked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-locked-expiry", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-locked-expiry")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "locked-expiry-client")
	clientUUID := uuid.MustParse(clientID)
	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(3600)})
	require.NoError(t, err)

	grant := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("locked-expiry"), userIssuerID.String(), clientID)
	setAuthorized := func(db repo.DBTX, authorizedAt time.Time) {
		t.Helper()
		require.NoError(t, repo.New(db).SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
			AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite},
			LastUsedAt:   pgtype.Timestamptz{},
			ID:           grant.ID,
			ProjectID:    projectID,
		}))
	}
	setAuthorized(ti.conn, time.Now().Add(-10*time.Minute))

	// Another writer holds the grant.
	holder := testenv.BeginTx(t, ctx, ti.conn)
	_, err = sessiondeadlines.Lock(ctx, holder, clientUUID)
	require.NoError(t, err)
	holderPID, err := testrepo.New(holder).BackendPIDFixture(ctx)
	require.NoError(t, err)

	updated := make(chan error, 1)
	go func() {
		_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(0)})
		updated <- err
	}()
	require.Eventually(t, func() bool {
		blocked, err := testrepo.New(ti.conn).IsQueryBlockedByFixture(ctx, testrepo.IsQueryBlockedByFixtureParams{HolderPid: holderPID, QueryPattern: "%LockLiveRemoteSessionDeadlinesForClient%"})
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond, "the limit change waits for the held grant")

	// While the change waits, the grant passes its old maximum.
	setAuthorized(holder, time.Now().Add(-2*time.Hour))
	require.NoError(t, holder.Commit(ctx))
	require.NoError(t, <-updated)

	got, err := q.GetRemoteSessionRowFixture(ctx, grant.ID)
	require.NoError(t, err)
	require.True(t, got.Deleted, "the grant that expired while held is retired, not revived")
	require.Equal(t, pgtype.Text{String: string(remotesessions.EndedReasonSessionLimitReached), Valid: true}, got.EndedReason)
	_, err = q.GetActiveRemoteSession(ctx, repo.GetActiveRemoteSessionParams{SubjectUrn: grant.SubjectUrn, RemoteSessionClientID: clientUUID})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

// The egress checks enforce the old limits until a limit change commits. A
// grant whose old deadline passes after the change's first retirement check
// is retired by the final check, after the new deadlines are stored, rather
// than coming back under a looser limit.
func TestFinishClientLimitChangeRetiresGrantsThatExpiredDuringTheChange(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-late-expiry")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-late-expiry")
	q := repo.New(ti.conn)
	require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{},
		SessionMaximumDurationSeconds:   pgtype.Int4{Int32: 3600, Valid: true},
		ID:                              clientID,
		ProjectID:                       projectID,
	}))
	expiring, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{SubjectUrn: urn.NewUserSubject("late-expiring"), UserSessionIssuerID: userIssuerID, RemoteSessionClientID: clientID, Scopes: []string{}})
	require.NoError(t, err)
	live, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{SubjectUrn: urn.NewUserSubject("late-live"), UserSessionIssuerID: userIssuerID, RemoteSessionClientID: clientID, Scopes: []string{}})
	require.NoError(t, err)
	authorizedAt := time.Now().Add(-2 * time.Hour).Truncate(time.Microsecond)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{},
		ID:           expiring.ID,
		ProjectID:    projectID,
	}))

	tx := testenv.BeginTx(t, ctx, ti.conn)
	_, err = repo.New(tx).LockRemoteSessionClientForAuthMethodWrite(ctx, repo.LockRemoteSessionClientForAuthMethodWriteParams{ID: clientID, ProjectID: projectID})
	require.NoError(t, err)
	grants, err := sessiondeadlines.Lock(ctx, tx, clientID)
	require.NoError(t, err)
	require.Len(t, grants, 2, "both grants were live at the first check")
	_, err = repo.New(tx).UpdateRemoteSessionClient(ctx, repo.UpdateRemoteSessionClientParams{
		SessionMaximumDurationSeconds: pgtype.Int4{Int32: 0, Valid: true},
		ID:                            clientID,
		ProjectID:                     projectID,
	})
	require.NoError(t, err)

	// The old maximum of one hour has passed for one grant by the final check.
	old := sessiondeadlines.Limits{InactivitySeconds: pgtype.Int4{}, MaximumSeconds: pgtype.Int4{Int32: 3600, Valid: true}}
	revoked, err := ti.service.FinishClientLimitChange(ctx, tx, clientID, old, grants, authCtx, *authCtx.ProjectID)
	require.NoError(t, err)
	require.Len(t, revoked, 1, "the expired grant's credentials go to upstream revocation")
	require.NoError(t, tx.Commit(ctx))

	got, err := q.GetRemoteSessionRowFixture(ctx, expiring.ID)
	require.NoError(t, err)
	require.True(t, got.Deleted, "the grant that expired during the change is retired")
	require.True(t, authorizedAt.Add(time.Hour).Equal(got.EndedAt.Time), "it ended at its old maximum")
	got, err = q.GetRemoteSessionRowFixture(ctx, live.ID)
	require.NoError(t, err)
	require.False(t, got.Deleted, "a grant still inside the old limits stays")
	require.False(t, got.SessionExpiresAt.Valid, "and holds the new limits' deadlines")
}

// A use whose stamp found the client row held by a limit change or the
// backfill is not lost: RecordUse returns at once and retries the stamp in
// the background with the original use time. A request that arrives after
// the grant's previous inactivity deadline is still served, because that
// deadline moved with the use.
func TestRecordUseRetriesAStampSkippedWhileTheClientIsHeld(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-stamp-retry")
	clientID, _ := seedActiveClient(t, ctx, ti.conn, *authCtx.ProjectID, userIssuerID, authCtx.ActiveOrganizationID, "rsi-stamp-retry")
	require.NoError(t, q.SetRemoteSessionClientLifetimeFixture(ctx, repo.SetRemoteSessionClientLifetimeFixtureParams{
		SessionInactivityTimeoutSeconds: pgtype.Int4{Int32: 3600, Valid: true},
		SessionMaximumDurationSeconds:   pgtype.Int4{},
		ID:                              clientID,
		ProjectID:                       projectID,
	}))
	subject := urn.NewUserSubject("stamp-retry-subject")
	session, err := q.UpsertRemoteSessionGrant(ctx, repo.UpsertRemoteSessionGrantParams{SubjectUrn: subject, UserSessionIssuerID: userIssuerID, RemoteSessionClientID: clientID, Scopes: []string{}})
	require.NoError(t, err)
	// The previous use leaves the grant a minute before its inactivity deadline.
	previousUse := time.Now().Add(-59 * time.Minute).Truncate(time.Microsecond)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: time.Now().Add(-2 * time.Hour), Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{Time: previousUse, Valid: true, InfinityModifier: pgtype.Finite},
		ID:           session.ID,
		ProjectID:    projectID,
	}))

	holder := testenv.BeginTx(t, ctx, ti.conn)
	_, err = repo.New(holder).LockRemoteSessionClientForAuthMethodWrite(ctx, repo.LockRemoteSessionClientForAuthMethodWriteParams{ID: clientID, ProjectID: projectID})
	require.NoError(t, err)

	token := remotesessions.UpstreamToken{
		Token:                        "upstream-access-token",
		RemoteSessionClientID:        clientID,
		RemoteSessionID:              session.ID,
		RemoteSessionGrantGeneration: session.GrantGeneration,
	}
	sendCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	used := time.Now()
	require.NoError(t, token.RecordUse(sendCtx, ti.conn), "the stamp does not hold up the send")
	got, err := q.GetRemoteSessionRowFixture(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Time.Equal(previousUse), "nothing is written while the client is held")

	require.NoError(t, holder.Commit(ctx))
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := q.GetRemoteSessionRowFixture(ctx, session.ID)
		require.NoError(c, err)
		assert.WithinDuration(c, used, got.LastUsedAt.Time, time.Second, "the retry records the original use")
		assert.WithinDuration(c, used.Add(time.Hour), got.SessionIdleExpiresAt.Time, time.Second, "and moves the inactivity deadline from it")
	}, 10*time.Second, 50*time.Millisecond)

	// The next request comes after the previous deadline (previous use + 1h)
	// but before the one the retried use set: it is still served.
	nextRequest := used.Add(6 * time.Minute)
	require.True(t, nextRequest.After(previousUse.Add(time.Hour)))
	contended, err := q.TouchRemoteSessionLastUsed(ctx, repo.TouchRemoteSessionLastUsedParams{
		ID:                    session.ID,
		RemoteSessionClientID: clientID,
		GrantGeneration:       session.GrantGeneration,
		NowTs:                 pgtype.Timestamptz{Time: nextRequest, Valid: true, InfinityModifier: pgtype.Finite},
		UsedCutoff:            pgtype.Timestamptz{Time: nextRequest.Add(-5 * time.Minute), Valid: true, InfinityModifier: pgtype.Finite},
	})
	require.NoError(t, err)
	require.False(t, contended, "the stamp is not contended")
	got, err = q.GetRemoteSessionRowFixture(ctx, session.ID)
	require.NoError(t, err)
	require.True(t, got.LastUsedAt.Time.Equal(nextRequest.Truncate(time.Microsecond)), "a request after the previous deadline is still live and stamps the grant")
}

// Through the real update handler: a grant whose old maximum passes after
// the new deadlines are stored, while the rest of the update runs, is retired
// by the sweep just before the commit, audited as a revocation, and not
// revived by the removed limit.
func TestUpdateRemoteSessionClient_RetiresGrantThatExpiresLateInTheUpdate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true}
	q := repo.New(ti.conn)

	issuerID := createRemoteIssuer(t, ctx, ti, "rsc-late-sweep", "")
	userIssuerID := createUserSessionIssuer(t, ctx, ti.conn, "usi-late-sweep")
	clientID := createRemoteClient(t, ctx, ti, issuerID, userIssuerID.String(), "late-sweep-client")
	_, err := ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(3600)})
	require.NoError(t, err)

	grant := insertRemoteSession(t, ctx, ti.conn, urn.NewUserSubject("late-sweep"), userIssuerID.String(), clientID)
	// The old maximum passes a few seconds from now: after the update's first
	// check, while the hook below holds the update after it stores the new
	// deadlines.
	authorizedAt := time.Now().Add(-time.Hour + 3*time.Second).Truncate(time.Microsecond)
	require.NoError(t, q.SetRemoteSessionLifetimeFixture(ctx, repo.SetRemoteSessionLifetimeFixtureParams{
		AuthorizedAt: pgtype.Timestamptz{Time: authorizedAt, Valid: true, InfinityModifier: pgtype.Finite},
		LastUsedAt:   pgtype.Timestamptz{},
		ID:           grant.ID,
		ProjectID:    projectID,
	}))
	oldMaximum := authorizedAt.Add(time.Hour)
	ti.service.SetAfterLimitStore(func(context.Context) {
		<-time.After(time.Until(oldMaximum) + 100*time.Millisecond)
	})

	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionDelete)
	require.NoError(t, err)
	_, err = ti.service.UpdateRemoteSessionClient(ctx, &clientsgen.UpdateRemoteSessionClientPayload{ID: clientID, SessionMaximumDurationSeconds: new(0)})
	require.NoError(t, err)

	got, err := q.GetRemoteSessionRowFixture(ctx, grant.ID)
	require.NoError(t, err)
	require.True(t, got.Deleted, "the grant that expired during the update is retired, not revived")
	require.Equal(t, pgtype.Text{String: string(remotesessions.EndedReasonSessionLimitReached), Valid: true}, got.EndedReason)
	require.True(t, oldMaximum.Equal(got.EndedAt.Time), "it ended at its old maximum: want %s, got %s", oldMaximum, got.EndedAt.Time)
	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionRemoteSessionDelete)
	require.NoError(t, err)
	require.Equal(t, before+1, after, "the retirement is audited as a revocation")
}
