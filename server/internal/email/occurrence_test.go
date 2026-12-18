package email

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/email/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"

	"github.com/stretchr/testify/require"
)

func TestRecordOccurrenceFailsClosed(t *testing.T) {
	t.Parallel()
	dbErr := errors.New("database unavailable")
	db := &errorEligibilityDB{err: dbErr}
	policy := NewDatabaseEligibility(db)
	now := time.Now()
	_, err := policy.RecordOccurrence(t.Context(), "", "event", now)
	require.ErrorIs(t, err, ErrMissingOrganization)
	_, err = policy.RecordOccurrence(t.Context(), "org-example", " ", now)
	require.ErrorIs(t, err, ErrInvalidOccurrence)
	_, err = policy.RecordOccurrence(t.Context(), "org-example", "event", time.Time{})
	require.ErrorIs(t, err, ErrInvalidOccurrence)
	require.Zero(t, db.calls)
	_, err = policy.RecordOccurrence(t.Context(), "org-example", "event", now)
	require.ErrorContains(t, err, "requires a transaction")
	_, err = NewDatabaseEligibility(&occurrenceBeginErrorDB{errorEligibilityDB: db}).RecordOccurrence(t.Context(), "org-example", "event", now)
	require.ErrorIs(t, err, dbErr)
}

func TestRecordOccurrenceSurvivesCacheLossAndSuppressionRearm(t *testing.T) {
	t.Parallel()
	ctx, db := newEmailTestDatabase(t)
	seedEmailOrganization(t, ctx, db, "org-occurrence")
	seedEmailOrganization(t, ctx, db, "org-other")
	policy := NewDatabaseEligibility(db)
	original := emailObservationTime(t, ctx, db).Add(-time.Hour)
	const key = "credits:2026-12:80:generation-1"
	first, err := policy.RecordOccurrence(ctx, "org-occurrence", key, original)
	require.NoError(t, err)
	require.True(t, first.Equal(original))

	// Multiple instances and concurrent retries cannot replace the first observation.
	type result struct {
		at  time.Time
		err error
	}
	results := make(chan result, 12)
	for range 12 {
		go func() {
			at, err := NewDatabaseEligibility(db).RecordOccurrence(ctx, "org-occurrence", key, time.Now())
			results <- result{at, err}
		}()
	}
	for range 12 {
		result := <-results
		require.NoError(t, result.err)
		require.True(t, result.at.Equal(first))
	}

	setEmailSuppression(t, ctx, db, "org-occurrence", true)
	// Record a newly observed threshold while suppressed, not merely attempted sends.
	during, err := policy.RecordOccurrence(ctx, "org-occurrence", "credits:2026-12:90:generation-1", emailObservationTime(t, ctx, db))
	require.ErrorIs(t, err, ErrSuppressed)
	setEmailSuppression(t, ctx, db, "org-occurrence", false)

	// Recreate the policy and offer a new timestamp, as after Redis expiry/loss.
	restarted := NewDatabaseEligibility(db)
	for _, occurrence := range []struct {
		key      string
		original time.Time
	}{
		{key, first}, {"credits:2026-12:90:generation-1", during},
	} {
		recovered, err := restarted.RecordOccurrence(ctx, "org-occurrence", occurrence.key, time.Now())
		require.ErrorIs(t, err, ErrSuppressed)
		require.True(t, recovered.Equal(occurrence.original))
		svc := admissionTestService(t, "resend", func(context.Context) error {
			t.Error("suppressed occurrence replayed after cache loss")
			return nil
		}, WithEligibility(restarted))
		require.ErrorIs(t, svc.SendForOrganization(WithQueuedAt(ctx, recovered), "org-occurrence", "recipient@example.com", TeamInvite{}), ErrSuppressed)
	}

	// New periods and thresholds/generations are independent logical occurrences.
	for _, eventKey := range []string{"credits:2027-01:80:generation-1", "credits:2026-12:80:generation-2", "credits:2026-12:100:generation-1"} {
		observed := emailObservationTime(t, ctx, db)
		fresh, err := restarted.RecordOccurrence(ctx, "org-occurrence", eventKey, observed)
		require.NoError(t, err)
		require.True(t, fresh.Equal(observed))
		require.NoError(t, restarted.Check(ctx, "org-occurrence", TeamInvite{}, fresh))
	}
	otherObserved := emailObservationTime(t, ctx, db)
	other, err := restarted.RecordOccurrence(ctx, "org-other", key, otherObserved)
	require.NoError(t, err)
	require.True(t, other.Equal(otherObserved), "event keys must be scoped by organization")
	_, err = restarted.RecordOccurrence(ctx, "org-missing", key, time.Now())
	require.Error(t, err, "unknown organizations must fail closed")
}

// Pause after recording the decision but before committing it, while the
// organization SHARE lock is still held.
type occurrenceCommitGateDB struct {
	*pgxpool.Pool
	t       *testing.T
	ready   chan struct{}
	release chan struct{}
}

func (d *occurrenceCommitGateDB) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	require.Equal(d.t, pgx.ReadCommitted, opts.IsoLevel)
	tx := testenv.BeginTx(d.t, ctx, d.Pool)
	return &occurrenceCommitGateTx{Tx: tx, ready: d.ready, release: d.release}, nil
}

type occurrenceCommitGateTx struct {
	pgx.Tx
	ready   chan struct{}
	release chan struct{}
}

func (tx *occurrenceCommitGateTx) Commit(ctx context.Context) error {
	close(tx.ready)
	select {
	case <-tx.release:
		if err := tx.Tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit gated occurrence: %w", err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait to commit gated occurrence: %w", ctx.Err())
	}
}

type occurrenceBeginErrorDB struct{ *errorEligibilityDB }

func (d *occurrenceBeginErrorDB) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	return nil, d.err
}

func TestRecordOccurrenceSerializesSuppressionRelease(t *testing.T) {
	t.Parallel()
	for _, transition := range []string{"manual_clear", "trial_rearm"} {
		t.Run(transition, func(t *testing.T) {
			t.Parallel()
			baseCtx, db := newEmailTestDatabase(t)
			ctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
			defer cancel()
			const org = "org-occurrence-race"
			seedEmailOrganization(t, ctx, db, org)
			if transition == "manual_clear" {
				setEmailSuppression(t, ctx, db, org, true)
			} else {
				seedEmailTrial(t, ctx, db, org)
				_, err := trialsrepo.New(db).DemoteTrialFixture(ctx, org)
				require.NoError(t, err)
			}
			gate := &occurrenceCommitGateDB{Pool: db, t: t, ready: make(chan struct{}), release: make(chan struct{})}
			defer func() {
				select {
				case <-gate.release:
				default:
					close(gate.release)
				}
			}()
			// Deliberately ahead of every release cutoff: only the durable marker
			// can prevent replay after suppression is removed.
			observed := emailObservationTime(t, ctx, db).Add(24 * time.Hour)
			recorded := make(chan error, 1)
			go func() {
				_, err := NewDatabaseEligibility(gate).RecordOccurrence(ctx, org, "skewed-event", observed)
				recorded <- err
			}()
			select {
			case <-gate.ready:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			writer := testenv.BeginTx(t, ctx, db)
			pid := int32(writer.Conn().PgConn().PID())
			released := make(chan error, 1)
			go func() {
				defer func() { _ = writer.Rollback(context.Background()) }()
				var err error
				if transition == "manual_clear" {
					err = adminrepo.New(writer).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: org, Suppressed: false})
				} else {
					_, err = trialsrepo.New(writer).RearmTrial(ctx, trialsrepo.RearmTrialParams{OrganizationID: org, RearmForDays: 14})
				}
				if err == nil {
					err = writer.Commit(ctx)
				}
				released <- err
			}()
			require.Eventually(t, func() bool {
				blocked, err := repo.New(db).IsEmailBackendBlockedFixture(ctx, pid)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond, "release must wait for the occurrence transaction")
			close(gate.release)
			require.ErrorIs(t, <-recorded, ErrSuppressed)
			require.NoError(t, <-released)

			// Timestamp-only eligibility would permit this event now.
			require.NoError(t, NewDatabaseEligibility(db).Check(ctx, org, TeamInvite{}, observed))
			recovered, err := NewDatabaseEligibility(db).RecordOccurrence(ctx, org, "skewed-event", observed.Add(time.Hour))
			require.ErrorIs(t, err, ErrSuppressed)
			require.True(t, recovered.Equal(observed))
			_, err = NewDatabaseEligibility(db).RecordOccurrence(ctx, org, "new-event", emailObservationTime(t, ctx, db))
			require.NoError(t, err)
		})
	}
}

func TestLegacyConvertedAfterDemotionEmailCutoff(t *testing.T) {
	t.Parallel()
	ctx, db := newEmailTestDatabase(t)
	const org = "org-legacy-conversion"
	seedEmailOrganization(t, ctx, db, org)
	seedEmailTrial(t, ctx, db, org)
	_, err := trialsrepo.New(db).DemoteTrialFixture(ctx, org)
	require.NoError(t, err)
	queued := emailObservationTime(t, ctx, db)
	_, err = trialsrepo.New(db).MarkTrialConverted(ctx, org)
	require.NoError(t, err)
	require.NoError(t, repo.New(db).ClearEmailSuppressionCutoffFixture(ctx, org))
	policy := NewDatabaseEligibility(db)
	require.ErrorIs(t, policy.Check(ctx, org, TeamInvite{}, queued), ErrSuppressed)
	_, err = policy.RecordOccurrence(ctx, org, "legacy-event", queued)
	require.ErrorIs(t, err, ErrSuppressed)
	require.NoError(t, policy.Check(ctx, org, TeamInvite{}, emailObservationTime(t, ctx, db)))

	const neverDemoted = "org-legacy-converted-only"
	seedEmailOrganization(t, ctx, db, neverDemoted)
	seedEmailTrial(t, ctx, db, neverDemoted)
	_, err = trialsrepo.New(db).MarkTrialConverted(ctx, neverDemoted)
	require.NoError(t, err)
	require.NoError(t, policy.Check(ctx, neverDemoted, TeamInvite{}, queued))
}

func TestRecordOccurrenceWaitsForSuppressionRelease(t *testing.T) {
	t.Parallel()
	for _, transition := range []string{"manual_clear", "trial_rearm"} {
		t.Run(transition, func(t *testing.T) {
			t.Parallel()
			baseCtx, db := newEmailTestDatabase(t)
			ctx, cancel := context.WithTimeout(baseCtx, 15*time.Second)
			defer cancel()
			const org = "org-occurrence-writer-first"
			seedEmailOrganization(t, ctx, db, org)
			if transition == "manual_clear" {
				setEmailSuppression(t, ctx, db, org, true)
			} else {
				seedEmailTrial(t, ctx, db, org)
				_, err := trialsrepo.New(db).DemoteTrialFixture(ctx, org)
				require.NoError(t, err)
			}

			writer := testenv.BeginTx(t, ctx, db)
			defer func() { _ = writer.Rollback(context.Background()) }()
			if transition == "trial_rearm" {
				_, err := trialsrepo.New(writer).RearmTrial(ctx, trialsrepo.RearmTrialParams{OrganizationID: org, RearmForDays: 14})
				require.NoError(t, err)
			}
			// Clear manual suppression, or take the organization write lock that the
			// rearm lifecycle holds when it updates organization access. For rearm,
			// the manual value is already NULL and does not stamp a manual cutoff.
			setEmailSuppression(t, ctx, writer, org, false)
			observed := emailObservationTime(t, ctx, writer).Add(24 * time.Hour)

			recorder, err := db.Acquire(ctx)
			require.NoError(t, err)
			recorded := make(chan error, 1)
			pid := int32(recorder.Conn().PgConn().PID())
			go func() {
				defer recorder.Release()
				_, err := NewDatabaseEligibility(recorder).RecordOccurrence(ctx, org, "writer-first-event", observed)
				recorded <- err
			}()
			require.Eventually(t, func() bool {
				blocked, err := repo.New(db).IsEmailBackendBlockedFixture(ctx, pid)
				return err == nil && blocked
			}, 5*time.Second, 10*time.Millisecond, "recording must wait behind the suppression release")
			require.NoError(t, writer.Commit(ctx))
			require.ErrorIs(t, <-recorded, ErrSuppressed)

			policy := NewDatabaseEligibility(db)
			require.NoError(t, policy.Check(ctx, org, TeamInvite{}, observed), "post-lock timestamp policy alone would allow replay")
			recovered, err := policy.RecordOccurrence(ctx, org, "writer-first-event", observed.Add(time.Hour))
			require.ErrorIs(t, err, ErrSuppressed)
			require.True(t, recovered.Equal(observed))
			_, err = policy.RecordOccurrence(ctx, org, "fresh-event", emailObservationTime(t, ctx, db))
			require.NoError(t, err)
		})
	}
}

func TestSuppressOccurrenceAfterEligibleRecording(t *testing.T) {
	t.Parallel()
	ctx, db := newEmailTestDatabase(t)
	const org = "org-later-suppressed-occurrence"
	const key = "credits:later-suppression"
	seedEmailOrganization(t, ctx, db, org)
	policy := NewDatabaseEligibility(db)
	observed := emailObservationTime(t, ctx, db).Add(24 * time.Hour)
	first, err := policy.RecordOccurrence(ctx, org, key, observed)
	require.NoError(t, err)
	require.True(t, first.Equal(observed))

	setEmailSuppression(t, ctx, db, org, true)
	require.ErrorIs(t, policy.Check(ctx, org, TeamInvite{}, first), ErrSuppressed)
	require.NoError(t, policy.SuppressOccurrence(ctx, org, key))
	setEmailSuppression(t, ctx, db, org, false)
	require.NoError(t, policy.Check(ctx, org, TeamInvite{}, first), "future observation bypasses the release cutoff")

	restarted := NewDatabaseEligibility(db)
	recovered, err := restarted.RecordOccurrence(ctx, org, key, observed.Add(time.Hour))
	require.ErrorIs(t, err, ErrSuppressed)
	require.True(t, recovered.Equal(first))
	require.NoError(t, restarted.SuppressOccurrence(ctx, org, key), "durable retirement is idempotent")
	_, err = restarted.RecordOccurrence(ctx, org, "fresh-event", emailObservationTime(t, ctx, db))
	require.NoError(t, err)
}

func TestSuppressOccurrenceFailsClosed(t *testing.T) {
	t.Parallel()
	ctx, db := newEmailTestDatabase(t)
	const org = "org-unrecorded-occurrence"
	seedEmailOrganization(t, ctx, db, org)
	policy := NewDatabaseEligibility(db)
	require.ErrorIs(t, policy.SuppressOccurrence(ctx, "", "event"), ErrMissingOrganization)
	require.ErrorIs(t, policy.SuppressOccurrence(ctx, org, " "), ErrInvalidOccurrence)
	require.ErrorIs(t, policy.SuppressOccurrence(ctx, org, "missing-event"), pgx.ErrNoRows)
	require.ErrorIs(t, policy.SuppressOccurrence(ctx, "org-missing", "event"), pgx.ErrNoRows)

	// A failed retirement must not silently create an occurrence tombstone.
	_, err := policy.RecordOccurrence(ctx, org, "missing-event", emailObservationTime(t, ctx, db))
	require.NoError(t, err)
}
