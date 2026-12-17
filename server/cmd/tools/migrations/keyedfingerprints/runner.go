// Package keyedfingerprints clears the unkeyed SHA-256 digests of call content
// that rows written before DNO-1664, DNO-1665 and DNO-1666 still hold, once no
// live call can depend on them. See KEYED_FINGERPRINTS_BACKFILL.md.
package keyedfingerprints

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Options bound one run.
type Options struct {
	// Apply writes; without it the run only counts.
	Apply bool

	// BatchSize is how many rows one statement clears.
	BatchSize int32

	// MinAge is how long a row must be untouched (approvals and challenges) or
	// old (feedback) before it is cleared.
	MinAge time.Duration

	// Now is the clock the cutoff is taken from.
	Now func() time.Time
}

// Counts are legacy values per table, and how many of them are clearable now.
type Counts struct {
	Approvals          int64
	ApprovalsClearable int64
	// ApprovalsOpen are legacy requests that can still be asked for, decided
	// or used. A run never clears them.
	ApprovalsOpen       int64
	Challenges          int64
	ChallengesClearable int64
	Feedback            int64
	FeedbackClearable   int64
}

// Remaining is how many clearable rows an apply left, because another
// transaction held them. Run again to cover them.
func (c Counts) Remaining() int64 {
	return c.ApprovalsClearable + c.ChallengesClearable + c.FeedbackClearable
}

// Report summarizes one run.
type Report struct {
	Cutoff time.Time
	// Cleared rows per table. Always zero in a preview.
	ClearedApprovals  int64
	ClearedChallenges int64
	ClearedFeedback   int64
	Before            Counts
	// After counts legacy values after an apply.
	After Counts
}

// Run counts legacy values and, with Apply, replaces every clearable one with
// "cleared:<row id>", which no call matches. Each batch is its own statement,
// so an interrupted run continues when run again, and a repeat run changes
// nothing.
func Run(ctx context.Context, db DBTX, opts Options) (Report, error) {
	var report Report
	if opts.BatchSize < 1 {
		return report, errors.New("batch size must be positive")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	report.Cutoff = opts.Now().Add(-opts.MinAge)
	cutoff := pgtype.Timestamptz{Time: report.Cutoff, InfinityModifier: pgtype.Finite, Valid: true}

	before, err := count(ctx, db, cutoff)
	if err != nil {
		return report, err
	}
	report.Before = before
	if !opts.Apply {
		return report, nil
	}

	q := New(db)
	steps := []struct {
		name    string
		cleared *int64
		clear   func(after uuid.UUID) ([]uuid.UUID, error)
	}{
		{"approval fingerprints", &report.ClearedApprovals, func(after uuid.UUID) ([]uuid.UUID, error) {
			return q.ClearLegacyApprovalFingerprints(ctx, ClearLegacyApprovalFingerprintsParams{AfterID: after, Cutoff: cutoff, BatchSize: opts.BatchSize})
		}},
		{"challenge fingerprints", &report.ClearedChallenges, func(after uuid.UUID) ([]uuid.UUID, error) {
			return q.ClearLegacyChallengeFingerprints(ctx, ClearLegacyChallengeFingerprintsParams{AfterID: after, Cutoff: cutoff, BatchSize: opts.BatchSize})
		}},
		{"feedback input hashes", &report.ClearedFeedback, func(after uuid.UUID) ([]uuid.UUID, error) {
			return q.ClearLegacyFeedbackInputHashes(ctx, ClearLegacyFeedbackInputHashesParams{AfterID: after, Cutoff: cutoff, BatchSize: opts.BatchSize})
		}},
	}
	for _, step := range steps {
		// Each batch starts after the highest id the last one cleared, so the
		// scan never revisits cleared rows. A row another transaction holds is
		// skipped and left for a later run; Counts.Remaining reports it.
		after := uuid.Nil
		for {
			if err := ctx.Err(); err != nil {
				return report, fmt.Errorf("clear %s: %w", step.name, err)
			}
			ids, err := step.clear(after)
			if err != nil {
				return report, fmt.Errorf("clear %s: %w", step.name, err)
			}
			if len(ids) == 0 {
				break
			}
			*step.cleared += int64(len(ids))
			for _, id := range ids {
				if bytes.Compare(id[:], after[:]) > 0 {
					after = id
				}
			}
		}
	}

	report.After, err = count(ctx, db, cutoff)
	return report, err
}

func count(ctx context.Context, db DBTX, cutoff pgtype.Timestamptz) (Counts, error) {
	row, err := New(db).CountLegacyFingerprints(ctx, cutoff)
	if err != nil {
		return Counts{}, fmt.Errorf("count legacy fingerprints: %w", err)
	}
	return Counts(row), nil
}
