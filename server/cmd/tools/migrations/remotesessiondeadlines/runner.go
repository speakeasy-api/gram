// Package remotesessiondeadlines stores the deadlines each remote session
// client's limits set on its live grants (remote_sessions.session_expires_at
// and session_idle_expires_at) for grants made before the application began
// writing them. See REMOTE_SESSION_DEADLINES_BACKFILL.md.
package remotesessiondeadlines

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
)

// Options bound one run.
type Options struct {
	// Apply writes; without it the run only counts.
	Apply bool

	// BatchSize is how many clients one listing returns. Each client is still
	// recomputed in its own transaction.
	BatchSize int32

	// LockBudget bounds how long one client keeps retrying grants another
	// transaction holds. A client still busy after it is skipped and listed
	// in Report.BusyClients; run again to cover it.
	LockBudget time.Duration
}

// Counts classifies the live grants of live clients without naming any.
type Counts struct {
	// LimitedClients is how many live clients have an inactivity timeout or a
	// maximum.
	LimitedClients int64
	// LimitedCurrent are grants on those clients whose stored deadlines match
	// the client's limits.
	LimitedCurrent int64
	// LimitedPending are grants on those clients whose stored deadlines do not
	// match: what an apply recomputes.
	LimitedPending int64
	// LimitedPendingLegacy is the part of LimitedPending with no authorized_at,
	// which counts from created_at.
	LimitedPendingLegacy int64
	// Unlimited are grants on clients without limits, correctly storing none.
	Unlimited int64
	// UnlimitedWithDeadlines are grants on clients without limits that store a
	// deadline anyway, left by a writer that cleared the client's last limit
	// without recomputing. An apply clears them.
	UnlimitedWithDeadlines int64
}

// Report summarizes one run.
type Report struct {
	// BusyClients are clients an apply skipped because another transaction
	// held one of their grants for the whole lock budget. Their grants stay
	// pending; run again.
	BusyClients []uuid.UUID
	// Clients is how many clients an apply reconciled. Always zero in a
	// preview.
	Clients int64
	// Updated is how many grants an apply changed. Always zero in a preview.
	Updated int64
	// Before counts grants before the run.
	Before Counts
	// After counts grants after an apply.
	After Counts
}

// Beginner is a database that can start transactions.
type Beginner interface {
	DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Run counts, and with Apply recomputes the stored deadlines of every live
// client with a limit, and of every live client without one whose grants
// still store a deadline, one client per transaction, with sessiondeadlines and the
// client row lock a limit change uses. A grant whose deadlines are already
// current is not written, so a repeat run changes nothing.
func Run(ctx context.Context, db Beginner, opts Options) (Report, error) {
	var report Report
	if opts.BatchSize < 1 {
		return report, errors.New("batch size must be positive")
	}

	before, err := count(ctx, db)
	if err != nil {
		return report, err
	}
	report.Before = before
	if !opts.Apply {
		return report, nil
	}

	after := uuid.Nil
	for {
		if err := ctx.Err(); err != nil {
			return report, fmt.Errorf("recompute deadlines: %w", err)
		}
		ids, err := New(db).ListClientsToReconcile(ctx, ListClientsToReconcileParams{AfterID: after, BatchSize: opts.BatchSize})
		if err != nil {
			return report, fmt.Errorf("list clients to reconcile: %w", err)
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			updated, done, err := recomputeClient(ctx, db, id, opts.LockBudget)
			if errors.Is(err, sessiondeadlines.ErrGrantsBusy) {
				report.BusyClients = append(report.BusyClients, id)
				continue
			}
			if err != nil {
				return report, err
			}
			if done {
				report.Clients++
				report.Updated += updated
			}
		}
		after = ids[len(ids)-1]
	}

	report.After, err = count(ctx, db)
	return report, err
}

func count(ctx context.Context, db DBTX) (Counts, error) {
	row, err := New(db).CountDeadlines(ctx)
	if err != nil {
		return Counts{}, fmt.Errorf("count grants: %w", err)
	}
	return Counts(row), nil
}

// recomputeClient locks one client and recomputes its grants. It reports
// whether the client still existed.
func recomputeClient(ctx context.Context, db Beginner, id uuid.UUID, budget time.Duration) (updated int64, done bool, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && err == nil {
			err = fmt.Errorf("rollback: %w", rbErr)
		}
	}()

	if _, err := New(tx).LockClient(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	} else if err != nil {
		return 0, false, fmt.Errorf("lock client %s: %w", id, err)
	}
	updated, err = sessiondeadlines.Recompute(ctx, tx, id, sessiondeadlines.LockOptions{Budget: budget, OnBusy: nil})
	if err != nil {
		return 0, false, fmt.Errorf("recompute client %s: %w", id, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit client %s: %w", id, err)
	}
	return updated, true, nil
}
