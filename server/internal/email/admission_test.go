package email

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/loops"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/resend"
	trialsrepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
	"github.com/stretchr/testify/require"
)

type admissionLoopsSender func(context.Context, loops.SendTransactionalInput) error

func (f admissionLoopsSender) SendTransactional(ctx context.Context, input loops.SendTransactionalInput) error {
	return f(ctx, input)
}

func admissionTestService(t *testing.T, provider string, submit func(context.Context) error, options ...Option) *Service {
	t.Helper()
	if provider == "loops" {
		return NewService(testenv.NewLogger(t), admissionLoopsSender(func(ctx context.Context, _ loops.SendTransactionalInput) error { return submit(ctx) }), NewTemplateIDs(map[string]string{"team_invite": "team-invite-id"}), true, options...)
	}
	return NewResendService(testenv.NewLogger(t), resendSenderFunc(func(ctx context.Context, _ resend.SendInput) error { return submit(ctx) }), nil, "", "", true, options...)
}

func TestAdmissionSerializesLoopsManual(t *testing.T) {
	t.Parallel()
	testAdmissionSerializes(t, "loops", "manual")
}
func TestAdmissionSerializesLoopsTrial(t *testing.T) {
	t.Parallel()
	testAdmissionSerializes(t, "loops", "trial")
}
func TestAdmissionSerializesResendManual(t *testing.T) {
	t.Parallel()
	testAdmissionSerializes(t, "resend", "manual")
}
func TestAdmissionSerializesResendTrial(t *testing.T) {
	t.Parallel()
	testAdmissionSerializes(t, "resend", "trial")
}

func testAdmissionSerializes(t *testing.T, provider, reason string) {
	t.Helper()
	baseCtx, db := newEmailTestDatabase(t)
	ctx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
	defer cancel()
	seedEmailOrganization(t, ctx, db, "org-admission")
	seedEmailTrial(t, ctx, db, "org-admission")
	ready, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	svc := admissionTestService(t, provider, func(ctx context.Context) error {
		// Eligibility has already succeeded, but provider submission is gated.
		// A suppression write must not be able to commit during this window.
		close(ready)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, WithEligibility(NewDatabaseEligibility(db)))
	delivery := make(chan error, 1)
	go func() {
		delivery <- svc.SendForOrganization(ctx, "org-admission", "recipient@example.com", TeamInvite{})
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}

	tx := testenv.BeginTx(t, ctx, db)
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(releaseCtx)
	}()
	writerPID, clamped := conv.ClampedUintToInt32(uint(testenv.BackendPID(tx)))
	require.False(t, clamped, "writer PID exceeds PostgreSQL integer range")
	committed := make(chan error, 1)
	go func() {
		var err error
		if reason == "trial" {
			_, err = trialsrepo.New(tx).DemoteTrialFixture(ctx, "org-admission")
		} else {
			err = adminrepo.New(tx).SetOrganizationEmailSuppression(ctx, adminrepo.SetOrganizationEmailSuppressionParams{ID: "org-admission", Suppressed: true})
		}
		if err != nil {
			committed <- err
			return
		}

		committed <- tx.Commit(ctx)
	}()
	// Lock instrumentation inspects PostgreSQL wait state, not application data.
	require.Eventually(t, func() bool {
		waiting, err := testrepo.New(db).IsLifecycleBackendBlockedFixture(ctx, writerPID)
		return err == nil && waiting
	}, 5*time.Second, 10*time.Millisecond, "suppression must wait for the admission lease")
	select {
	case err := <-committed:
		require.FailNow(t, "suppression finished before submission", "%v", err)
	default:
	}
	unblock()
	select {
	case err := <-delivery:
		require.NoError(t, err)
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
	select {
	case err := <-committed:
		require.NoError(t, err)
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
	// Once suppression commits, a subsequent attempt cannot reach the provider.
	require.ErrorIs(t, svc.SendForOrganization(ctx, "org-admission", "recipient@example.com", TeamInvite{}), ErrSuppressed)
}

func TestAdmissionRereadsEligibilityAfterWaitingForSuppression(t *testing.T) {
	t.Parallel()
	baseCtx, db := newEmailTestDatabase(t)
	ctx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
	defer cancel()
	seedEmailOrganization(t, ctx, db, "org-admission")
	tx := testenv.BeginTx(t, ctx, db)
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(releaseCtx)
	}()
	setEmailSuppression(t, ctx, tx, "org-admission", true)
	svc := admissionTestService(t, "resend", func(context.Context) error {
		t.Error("provider reached after suppression committed")
		return nil
	}, WithEligibility(NewDatabaseEligibility(db)))
	delivery := make(chan error, 1)
	go func() {
		delivery <- svc.SendForOrganization(ctx, "org-admission", "recipient@example.com", TeamInvite{})
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, db, testenv.BackendPID(tx), "%LockOrganizationEmailAdmission%")
	require.NoError(t, tx.Commit(ctx))
	select {
	case err := <-delivery:
		require.ErrorIs(t, err, ErrSuppressed)
	case <-ctx.Done():
		require.NoError(t, ctx.Err())
	}
}

func TestAdmissionReusesConnectionAndCommitsBookkeeping(t *testing.T) {
	t.Parallel()

	ctx, db := newEmailTestDatabase(t)
	seedEmailOrganization(t, ctx, db, "org-bookkeeping")
	config := db.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer single.Close()
	conn, err := single.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	observed := time.Now().UTC().Truncate(time.Microsecond)
	policy := NewDatabaseEligibility(single)
	bounded, cancel := context.WithTimeout(WithConnection(ctx, conn), time.Second)
	defer cancel()
	params := repo.RecordOrganizationEmailOccurrenceParams{
		OrganizationID: pgtype.Text{String: "org-bookkeeping", Valid: true},
		EventKey:       "bookkeeping",
		CreatedAt:      pgtype.Timestamptz{Time: observed, Valid: true},
	}
	require.NoError(t, policy.DispatchWrite(bounded, "org-bookkeeping", TeamInvite{}, observed, func(ctx context.Context) error {
		require.NotNil(t, Connection(ctx))
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.LessOrEqual(t, time.Until(deadline), admissionTimeout)
		if _, err := repo.New(Connection(ctx)).RecordOrganizationEmailOccurrence(ctx, params); err != nil {
			return fmt.Errorf("record admission bookkeeping fixture: %w", err)
		}
		return nil
	}))
	params.CreatedAt.Time = observed.Add(time.Hour)
	occurrence, err := repo.New(conn).RecordOrganizationEmailOccurrence(ctx, params)
	require.NoError(t, err)
	require.WithinDuration(t, observed, occurrence.CreatedAt.Time, time.Microsecond, "callback writes must commit")

	params.EventKey = "rolled-back-bookkeeping"
	callbackErr := errors.New("bookkeeping failed")
	require.ErrorIs(t, policy.DispatchWrite(bounded, "org-bookkeeping", TeamInvite{}, observed, func(ctx context.Context) error {
		_, err := repo.New(Connection(ctx)).RecordOrganizationEmailOccurrence(ctx, params)
		require.NoError(t, err)
		return callbackErr
	}), callbackErr)
	params.CreatedAt.Time = observed.Add(2 * time.Hour)
	occurrence, err = repo.New(conn).RecordOrganizationEmailOccurrence(ctx, params)
	require.NoError(t, err)
	require.WithinDuration(t, params.CreatedAt.Time, occurrence.CreatedAt.Time, time.Microsecond, "failed callbacks must roll back")
}

func TestAdmissionLockWaitHonorsDeadline(t *testing.T) {
	t.Parallel()

	ctx, db := newEmailTestDatabase(t)
	seedEmailOrganization(t, ctx, db, "org-lock-wait")
	tx := testenv.BeginTx(t, ctx, db)
	setEmailSuppression(t, ctx, tx, "org-lock-wait", true)
	bounded, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	err := NewDatabaseEligibility(db).Dispatch(bounded, "org-lock-wait", TeamInvite{}, time.Now(), func(context.Context) error {
		t.Fatal("provider must not run after admission deadline")
		return nil
	})
	require.Error(t, err)
	require.ErrorIs(t, bounded.Err(), context.DeadlineExceeded)
}

func TestAdmissionBudgetLeavesWriterRollbackHeadroom(t *testing.T) {
	t.Parallel()

	require.Less(t, admissionTimeout+admissionCleanupTimeout, 10*time.Second)
}

// A read lease must never commit after provider acceptance: a commit error
// would otherwise cause a non-idempotent invite to be submitted twice.
func TestProviderAdmissionDoesNotCommitAfterAcceptance(t *testing.T) {
	t.Parallel()

	ctx, pool := newEmailTestDatabase(t)
	seedEmailOrganization(t, ctx, pool, "org-provider-lease")
	db := &commitFailingAdmissionDB{Pool: pool}
	sent := 0
	service := admissionTestService(t, "loops", func(context.Context) error { sent++; return nil }, WithEligibility(NewDatabaseEligibility(db)))
	require.NoError(t, service.SendForOrganization(ctx, "org-provider-lease", "person@example.com", TeamInvite{}))
	require.Equal(t, 1, sent)
	require.Zero(t, db.commits, "provider admission releases with rollback, not commit")
	require.ErrorContains(t, NewDatabaseEligibility(db).DispatchWrite(ctx, "org-provider-lease", TeamInvite{}, time.Now(), func(context.Context) error { return nil }), "commit unavailable")
	require.Equal(t, 1, db.commits, "writable admission must propagate commit failures")
}

type commitFailingAdmissionDB struct {
	*pgxpool.Pool
	commits int
}

func (db *commitFailingAdmissionDB) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := db.Pool.BeginTx(ctx, options) //nolint:glint // notestingrawsql: preserve admission transaction options while injecting commit failure; fixture data uses generated queries.
	if err != nil {
		return nil, fmt.Errorf("begin commit-failure admission fixture: %w", err)
	}
	return &commitFailingAdmissionTx{Tx: tx, commits: &db.commits}, nil
}

type commitFailingAdmissionTx struct {
	pgx.Tx
	commits *int
}

func (tx *commitFailingAdmissionTx) Commit(context.Context) error {
	(*tx.commits)++
	return errors.New("commit unavailable")
}
