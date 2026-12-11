// Package sessiondeadlines computes and stores the deadlines a remote session
// client's limits set on its grants (remote_sessions.session_expires_at and
// session_idle_expires_at). A limit change and the stored-deadlines backfill
// both store them through Store, so the two always agree.
//
// Grant authorization and the use stamp compute the same deadlines in SQL
// (UpsertRemoteSessionGrant, TouchRemoteSessionLastUsed), because they are
// single statements on the request path.
package sessiondeadlines

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// MinimumInactivity is the shortest inactivity timeout a grant is held to.
// Saving a shorter one is refused, but one stored before that check existed
// still counts as an hour, as the egress checks enforce.
const MinimumInactivity = time.Hour

// Limits are a client's session limits in seconds. An invalid value means no
// limit of that kind.
type Limits struct {
	InactivitySeconds pgtype.Int4
	MaximumSeconds    pgtype.Int4
}

// Grant is a live grant as a limit change or the backfill locked it.
type Grant = repo.LockLiveRemoteSessionDeadlinesForClientRow

// Deadlines are a grant's deadlines. An invalid value means none of that kind.
type Deadlines struct {
	Expires     pgtype.Timestamptz
	IdleExpires pgtype.Timestamptz
}

// Compute returns the deadlines limits set on a grant. The maximum counts from
// the start of the grant, or from its creation for a grant made before the
// start was recorded. The inactivity deadline counts from the last use, or
// from the start for a grant never used, and is never past the maximum.
func Compute(limits Limits, g Grant) Deadlines {
	start := g.CreatedAt.Time
	if g.AuthorizedAt.Valid {
		start = g.AuthorizedAt.Time
	}
	var d Deadlines
	if limits.MaximumSeconds.Valid {
		d.Expires = at(start.Add(seconds(limits.MaximumSeconds.Int32)))
	}
	if limits.InactivitySeconds.Valid {
		last := start
		if g.LastUsedAt.Valid {
			last = g.LastUsedAt.Time
		}
		idle := last.Add(max(seconds(limits.InactivitySeconds.Int32), MinimumInactivity))
		if d.Expires.Valid && d.Expires.Time.Before(idle) {
			idle = d.Expires.Time
		}
		d.IdleExpires = at(idle)
	}
	return d
}

// Stored returns the deadlines stored on a grant.
func Stored(g Grant) Deadlines {
	return Deadlines{Expires: g.SessionExpiresAt, IdleExpires: g.SessionIdleExpiresAt}
}

// Earliest is the earlier of the two deadlines, or invalid when there is none.
func (d Deadlines) Earliest() pgtype.Timestamptz {
	switch {
	case !d.IdleExpires.Valid:
		return d.Expires
	case !d.Expires.Valid || d.IdleExpires.Time.Before(d.Expires.Time):
		return d.IdleExpires
	default:
		return d.Expires
	}
}

// PassedBy reports whether either deadline is at or before now.
func (d Deadlines) PassedBy(now time.Time) bool {
	earliest := d.Earliest()
	return earliest.Valid && !earliest.Time.After(now)
}

// Equal reports whether two sets of deadlines are the same instants.
func (d Deadlines) Equal(o Deadlines) bool {
	return sameInstant(d.Expires, o.Expires) && sameInstant(d.IdleExpires, o.IdleExpires)
}

// ClientLimits reads a client's limits as the transaction sees them.
func ClientLimits(ctx context.Context, db repo.DBTX, clientID uuid.UUID) (Limits, error) {
	row, err := repo.New(db).GetRemoteSessionClientLimits(ctx, clientID)
	if err != nil {
		return Limits{}, fmt.Errorf("read client limits: %w", err)
	}
	return Limits{InactivitySeconds: row.SessionInactivityTimeoutSeconds, MaximumSeconds: row.SessionMaximumDurationSeconds}, nil
}

// ErrGrantsBusy reports that another transaction held one of the client's
// grants for the whole lock budget. Nothing was locked; the caller should
// give up its transaction and retry later.
var ErrGrantsBusy = errors.New("remote session grants are busy")

// LockOptions bound how long Lock keeps trying.
type LockOptions struct {
	// Budget is how long to keep retrying. Zero tries once.
	Budget time.Duration
	// OnBusy, when set, runs each time an attempt finds a grant held.
	OnBusy func()
}

const (
	lockRetryMin = 50 * time.Millisecond
	lockRetryMax = 200 * time.Millisecond
)

// Lock locks the client's live grants and returns them. The caller holds the
// client row lock. It takes every grant at once or none: when another
// transaction holds any of them, it rolls back to a savepoint, which releases
// the grants it did take, waits briefly and tries again until opts.Budget is
// spent, then returns ErrGrantsBusy. It never waits for a grant while holding
// another, so it cannot deadlock with a flow that locks grants in another
// order. Each attempt also runs under a lock_timeout of the budget left, so a
// table lock cannot hold it past the budget either.
func Lock(ctx context.Context, tx pgx.Tx, clientID uuid.UUID, opts LockOptions) ([]Grant, error) {
	deadline := time.Now().Add(opts.Budget)
	for {
		grants, err := lockOnce(ctx, tx, clientID, max(time.Until(deadline), lockAttemptMinimum))
		if err == nil {
			return grants, nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
			return nil, err
		}
		if opts.OnBusy != nil {
			opts.OnBusy()
		}
		wait := lockRetryMin + time.Duration(rand.Int64N(int64(lockRetryMax-lockRetryMin))) //nolint:gosec // jitter, not security
		if time.Now().Add(wait).After(deadline) {
			return nil, ErrGrantsBusy
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("lock remote sessions: %w", ctx.Err())
		case <-time.After(wait):
		}
	}
}

// lockAttemptMinimum is the shortest lock_timeout an attempt runs under.
const lockAttemptMinimum = 50 * time.Millisecond

// lockSavepoint is the one savepoint lockOnce uses. It is released after
// every attempt, so retries never stack savepoints.
const lockSavepoint = "remote_session_deadline_lock"

func lockOnce(ctx context.Context, tx pgx.Tx, clientID uuid.UUID, timeout time.Duration) ([]Grant, error) {
	q := repo.New(tx)
	previous, err := q.GetRemoteSessionLockTimeout(ctx)
	if err != nil {
		return nil, fmt.Errorf("read lock timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, "SAVEPOINT "+lockSavepoint); err != nil {
		return nil, fmt.Errorf("open lock savepoint: %w", err)
	}
	grants, lockErr := func() ([]Grant, error) {
		if _, err := q.SetRemoteSessionLockTimeout(ctx, strconv.FormatInt(timeout.Milliseconds(), 10)+"ms"); err != nil {
			return nil, fmt.Errorf("bound lock attempt: %w", err)
		}
		grants, err := q.LockLiveRemoteSessionDeadlinesForClient(ctx, clientID)
		if err != nil {
			return nil, fmt.Errorf("lock remote sessions: %w", err)
		}
		return grants, nil
	}()
	if lockErr != nil {
		// Rolling back also restores lock_timeout.
		if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+lockSavepoint); err != nil {
			return nil, fmt.Errorf("%w (rollback: %w)", lockErr, err)
		}
		if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT "+lockSavepoint); err != nil {
			return nil, fmt.Errorf("%w (release: %w)", lockErr, err)
		}
		return nil, lockErr
	}
	if _, err := q.SetRemoteSessionLockTimeout(ctx, previous); err != nil {
		return nil, fmt.Errorf("restore lock timeout: %w", err)
	}
	if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT "+lockSavepoint); err != nil {
		return nil, fmt.Errorf("release lock savepoint: %w", err)
	}
	return grants, nil
}

// Store writes the deadlines limits set on each locked grant whose stored
// deadlines differ, and returns how many it wrote. Grants already current are
// not written, so storing twice writes nothing the second time.
func Store(ctx context.Context, db repo.DBTX, clientID uuid.UUID, limits Limits, grants []Grant) (int64, error) {
	q := repo.New(db)
	var written int64
	for _, g := range grants {
		want := Compute(limits, g)
		if want.Equal(Stored(g)) {
			continue
		}
		if err := q.SetRemoteSessionDeadlines(ctx, repo.SetRemoteSessionDeadlinesParams{
			SessionExpiresAt:      want.Expires,
			SessionIdleExpiresAt:  want.IdleExpires,
			ID:                    g.ID,
			RemoteSessionClientID: clientID,
		}); err != nil {
			return written, fmt.Errorf("store remote session %s deadlines: %w", g.ID, err)
		}
		written++
	}
	return written, nil
}

// Recompute locks the client's live grants and stores the deadlines its
// current limits set on them. The caller holds the client row lock.
func Recompute(ctx context.Context, tx pgx.Tx, clientID uuid.UUID, opts LockOptions) (int64, error) {
	limits, err := ClientLimits(ctx, tx, clientID)
	if err != nil {
		return 0, err
	}
	grants, err := Lock(ctx, tx, clientID, opts)
	if err != nil {
		return 0, err
	}
	return Store(ctx, tx, clientID, limits, grants)
}

func seconds(n int32) time.Duration {
	return time.Duration(n) * time.Second
}

func at(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, InfinityModifier: pgtype.Finite, Valid: true}
}

func sameInstant(a, b pgtype.Timestamptz) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || (a.InfinityModifier == b.InfinityModifier && a.Time.Equal(b.Time))
}
