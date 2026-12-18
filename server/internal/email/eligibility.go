package email

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/email/repo"
)

// ErrSuppressed is a terminal delivery outcome. Durable workers must consume the
// queued message instead of retrying it or replaying it after eligibility returns.
var ErrSuppressed = errors.New("email: organization delivery suppressed")
var ErrMissingOrganization = errors.New("email: organization is required")

// Eligibility is evaluated for each attempt, immediately before provider dispatch.
// A failed lookup must return an error, never an eligible default.
type Eligibility interface {
	Check(context.Context, string, Template, time.Time) error
}

// DispatchEligibility admits and submits an email under the same policy lease.
// Database-backed policies implement this to serialize suppression commits with
// provider submission. Check alone is suitable for previews, not admission.
type DispatchEligibility interface {
	Dispatch(context.Context, string, Template, time.Time, func(context.Context) error) error
}

// Option configures an email service at construction time.
type Option func(*serviceOptions)

type serviceOptions struct{ eligibility Eligibility }

// WithEligibility injects the delivery policy when constructing a service.
func WithEligibility(policy Eligibility) Option {
	return func(options *serviceOptions) { options.eligibility = policy }
}

type queuedAtKey struct{}

// WithQueuedAt attaches the original durable event creation time, not the retry
// time. Background delivery must preserve this value across attempts.
func WithQueuedAt(ctx context.Context, createdAt time.Time) context.Context {
	return context.WithValue(ctx, queuedAtKey{}, createdAt)
}

// DatabaseEligibility reads authoritative organization and trial state from the
// primary database. It never caches a decision or uses provider audience flags.
type DatabaseEligibility struct{ db eligibilityDB }

// ConnectionDB is a database connection or transaction usable by email policy.
type ConnectionDB interface{ repo.DBTX }
type eligibilityDB = ConnectionDB

type connectionKey struct{}

// WithConnection reuses an already-held connection instead of acquiring from a pool.
// The caller retains ownership; admission starts its own transaction.
func WithConnection(ctx context.Context, db ConnectionDB) context.Context {
	return context.WithValue(ctx, connectionKey{}, db)
}

// Connection returns the connection scoped to this operation, if any.
func Connection(ctx context.Context) ConnectionDB {
	db, _ := ctx.Value(connectionKey{}).(ConnectionDB)
	return db
}

func (p *DatabaseEligibility) connection(ctx context.Context) ConnectionDB {
	if db := Connection(ctx); db != nil {
		return db
	}
	return p.db
}

func NewDatabaseEligibility(db eligibilityDB) *DatabaseEligibility {
	return &DatabaseEligibility{db: db}
}

func (p *DatabaseEligibility) Check(ctx context.Context, orgID string, template Template, queuedAt time.Time) error {
	if orgID == "" {
		return ErrMissingOrganization
	}
	if suppressionException(template) {
		return nil
	}
	state, err := repo.New(p.connection(ctx)).GetOrganizationEmailEligibility(ctx, orgID)
	if err != nil {
		return fmt.Errorf("read organization email eligibility: %w", err)
	}
	var cutoff *time.Time
	if state.NonMarketingEmailSuppressionCutoffAt.Valid {
		cutoff = &state.NonMarketingEmailSuppressionCutoffAt.Time
	}
	return checkEligibility(state.ManuallySuppressed, state.TrialDemoted, cutoff, template, queuedAt)
}

// Runtime PostgreSQL writers have a 10-second lock_timeout (cmd/gram/deps.go).
// Keep submission plus rollback below that budget, leaving scheduling headroom.
const admissionTimeout = 5 * time.Second
const admissionCleanupTimeout = 2 * time.Second

// Dispatch holds an organization row SHARE lock until provider dispatch returns.
// Suppression writes and trial cutoff triggers need a conflicting row lock, so
// they cannot commit between the eligibility read and provider submission.
func (p *DatabaseEligibility) Dispatch(ctx context.Context, orgID string, template Template, queuedAt time.Time, send func(context.Context) error) error {
	return p.dispatch(ctx, orgID, template, queuedAt, false, send)
}

// DispatchWrite commits database bookkeeping performed through Connection(ctx).
// Provider sends must use Dispatch: a commit failure after provider acceptance
// must not turn a successful, possibly non-idempotent send into a retry.
func (p *DatabaseEligibility) DispatchWrite(ctx context.Context, orgID string, template Template, queuedAt time.Time, write func(context.Context) error) error {
	return p.dispatch(ctx, orgID, template, queuedAt, true, write)
}

func (p *DatabaseEligibility) dispatch(ctx context.Context, orgID string, template Template, queuedAt time.Time, writable bool, send func(context.Context) error) error {
	if orgID == "" {
		return ErrMissingOrganization
	}
	if !writable && suppressionException(template) {
		return send(ctx)
	}
	// Bound pool acquisition, lock waiting, and provider submission together.
	ctx, cancel := context.WithTimeout(ctx, admissionTimeout)
	defer cancel()
	beginner, ok := p.connection(ctx).(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return errors.New("email: database policy requires transactional admission")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:       pgx.ReadCommitted,
		AccessMode:     "",
		DeferrableMode: "",
		BeginQuery:     "",
		CommitQuery:    "",
	})
	if err != nil {
		return fmt.Errorf("begin email admission: %w", err)
	}
	defer func() {
		// Release read-only provider leases and roll back failed bookkeeping.
		// Release errors must not cause another provider submission.
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), admissionCleanupTimeout)
		defer cancel()
		_ = tx.Rollback(releaseCtx)
	}()
	if _, err := repo.New(tx).LockOrganizationEmailAdmission(ctx, orgID); err != nil {
		return fmt.Errorf("lock organization email admission: %w", err)
	}
	// A separate READ COMMITTED statement sees suppression transactions that
	// committed while admission waited for the organization lock. Never lock the
	// trial row: lifecycle writers may hold it while waiting for this org row.
	policy := NewDatabaseEligibility(tx)
	if err := policy.Check(WithConnection(ctx, tx), orgID, template, queuedAt); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("email admission context: %w", err)
	}
	if err := send(WithConnection(ctx, tx)); err != nil {
		return err
	}
	if writable {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit email admission: %w", err)
		}
	}
	return nil
}

func checkEligibility(manual, demoted bool, cutoff *time.Time, template Template, queuedAt time.Time) error {
	if suppressionException(template) {
		return nil
	}
	if manual {
		return &suppressionError{reason: "manual"}
	}
	if demoted {
		return &suppressionError{reason: "trial_demoted"}
	}
	if cutoff != nil && !queuedAt.IsZero() && !queuedAt.After(*cutoff) {
		return &suppressionError{reason: "historical_cutoff"}
	}
	return nil
}

// Only concrete, reviewed templates can bypass suppression. A caller cannot
// gain an exception by implementing Template with a matching key.
func suppressionException(template Template) bool {
	switch template.(type) {
	case AccessPaused, *AccessPaused, LeakedAPIKeyRevoked, *LeakedAPIKeyRevoked, PaygActivated, *PaygActivated:
		return true
	default:
		return false
	}
}
