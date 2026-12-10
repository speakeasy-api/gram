// Package mcpsignindefaults moves existing MCP sign-ins (user session issuers)
// that still have an old default length to the current defaults: a 1-week
// inactivity timeout and a 45-day maximum. See MCP_SIGN_IN_DEFAULTS_MIGRATION.md.
package mcpsignindefaults

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

const (
	// InactivitySeconds is the inactivity timeout the migration sets: 1 week.
	// It matches sessionlimits.DefaultIssuerInactivitySeconds, the default for
	// new sign-ins.
	InactivitySeconds = 7 * 24 * 60 * 60

	// MaximumDuration is the maximum session length the migration sets: 45
	// days. It matches sessionlimits.DefaultIssuerMaximumHours.
	MaximumDuration = 45 * 24 * time.Hour

	// ActorID identifies this migration as the actor on its audit entries.
	// Revert finds the sign-ins it changed by it, and its entries never count
	// as an administrator's edit.
	ActorID = "mcp-sign-in-default-limits"

	// ActorDisplayName is what the audit log shows as the actor.
	ActorDisplayName = "Speakeasy: MCP sign-in default limits"

	// sessionImpactChunk bounds the sign-in ids one session query takes.
	sessionImpactChunk = 1000
)

// Mode selects what a run does.
type Mode int

const (
	// Preview counts and writes nothing.
	Preview Mode = iota
	// Apply moves every target sign-in to the defaults.
	Apply
	// Revert restores sign-ins this migration changed and no one has changed
	// since.
	Revert
)

// Options bound one run.
type Options struct {
	Mode Mode

	// BatchSize is how many sign-ins one listing returns. Each sign-in is
	// still changed in its own transaction.
	BatchSize int32
}

// Category is what the migration does with one sign-in.
type Category int

const (
	// CategoryOther has any other fixed length and no inactivity timeout. Kept.
	CategoryOther Category = iota
	// CategoryNoOrganization belongs to no organization, so no audit entry
	// can record a change. Kept.
	CategoryNoOrganization
	// CategoryAlreadyConfigured has an inactivity timeout. Kept.
	CategoryAlreadyConfigured
	// CategoryFourteenDay has the old 14-day default. Changed.
	CategoryFourteenDay
	// CategoryUneditedSetup was created by guided provider setup with 24
	// hours, and no administrator has changed its limits. Changed.
	CategoryUneditedSetup
	// CategoryEditedSetup was created by guided setup, and an administrator
	// changed its limits at some point. Kept.
	CategoryEditedSetup
	// CategoryUnverifiedSetup has 24 hours and a setup-shaped slug, but no
	// create entry shows guided setup made it. Kept.
	CategoryUnverifiedSetup
	// CategoryDeferred would be changed, but a live session recorded a longer
	// inactivity timeout that the change would shorten at its next refresh.
	// Kept; run again once those sessions have ended.
	CategoryDeferred
)

// IsTarget reports whether apply changes a sign-in in this category.
func (c Category) IsTarget() bool {
	return c == CategoryFourteenDay || c == CategoryUneditedSetup
}

// Classify decides what the migration does with one sign-in.
func Classify(row ClassifyIssuersRow) Category {
	var candidate Category
	switch {
	case row.OrganizationID == "":
		return CategoryNoOrganization
	case row.HasInactivityTimeout:
		return CategoryAlreadyConfigured
	case row.FourteenDays:
		candidate = CategoryFourteenDay
	case row.OneDay && row.ProjectOwned && row.CreatedBySetup:
		if row.LimitsEdited {
			return CategoryEditedSetup
		}
		candidate = CategoryUneditedSetup
	case row.OneDay && row.SetupShapedSlug:
		return CategoryUnverifiedSetup
	default:
		return CategoryOther
	}
	if row.LiveSessionWithLongerTimeout {
		return CategoryDeferred
	}
	return candidate
}

// IssuerCounts classifies live MCP sign-ins without naming any.
type IssuerCounts struct {
	AlreadyConfigured int64
	FourteenDay       int64
	UneditedSetup     int64
	EditedSetup       int64
	UnverifiedSetup   int64
	Deferred          int64
	NoOrganization    int64
	OtherFixedLength  int64
}

func (c *IssuerCounts) add(category Category) {
	switch category {
	case CategoryAlreadyConfigured:
		c.AlreadyConfigured++
	case CategoryFourteenDay:
		c.FourteenDay++
	case CategoryUneditedSetup:
		c.UneditedSetup++
	case CategoryEditedSetup:
		c.EditedSetup++
	case CategoryUnverifiedSetup:
		c.UnverifiedSetup++
	case CategoryDeferred:
		c.Deferred++
	case CategoryNoOrganization:
		c.NoOrganization++
	case CategoryOther:
		c.OtherFixedLength++
	}
}

// SessionCounts describes live, refreshable MCP sessions on the sign-ins apply
// changes, counted before a run changes anything.
type SessionCounts struct {
	// IssuedOver7DaysAgo were issued, or last refreshed, more than 7 days ago:
	// they would already have ended under the 1-week inactivity timeout.
	IssuedOver7DaysAgo int64
	// IssuedWithin7Days were issued or refreshed in the last 7 days.
	IssuedWithin7Days int64
	// Organizations is how many organizations have a session in
	// IssuedOver7DaysAgo.
	Organizations int64
}

// Report summarizes one run.
type Report struct {
	// Changed is how many sign-ins this run updated: moved to the defaults in
	// Apply, restored in Revert. Always zero in Preview.
	Changed int64
	// Skipped is how many listed sign-ins no longer qualified once locked and
	// were left alone.
	Skipped int64
	// Before classifies sign-ins before the run.
	Before IssuerCounts
	// Sessions describes sessions on target sign-ins before the run.
	Sessions SessionCounts
	// After classifies sign-ins after an apply or revert.
	After IssuerCounts
}

// Beginner is a database that can start transactions.
type Beginner interface {
	DBTX
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Run counts, then applies or reverts. Each sign-in changes in its own
// transaction, so an interrupted run continues where it stopped when run
// again, and a sign-in already done is never changed twice.
func Run(ctx context.Context, db Beginner, opts Options) (Report, error) {
	var report Report

	before, targets, err := classifyAll(ctx, db, opts.BatchSize)
	if err != nil {
		return report, err
	}
	report.Before = before
	report.Sessions, err = countSessionImpact(ctx, db, targets)
	if err != nil {
		return report, err
	}

	switch opts.Mode {
	case Apply:
		err = applyDefaults(ctx, db, targets, &report)
	case Revert:
		err = revertDefaults(ctx, db, opts.BatchSize, &report)
	case Preview:
		return report, nil
	}
	if err != nil {
		return report, err
	}

	report.After, _, err = classifyAll(ctx, db, opts.BatchSize)
	return report, err
}

// classifyAll counts every live sign-in by category and returns the ids apply
// would change.
func classifyAll(ctx context.Context, db DBTX, batchSize int32) (IssuerCounts, []uuid.UUID, error) {
	var counts IssuerCounts
	var targets []uuid.UUID
	after := uuid.Nil
	for {
		rows, err := New(db).ClassifyIssuers(ctx, ClassifyIssuersParams{
			MigrationActorID:  ActorID,
			InactivitySeconds: InactivitySeconds,
			OnlyID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			AfterID:           after,
			BatchSize:         batchSize,
		})
		if err != nil {
			return counts, nil, fmt.Errorf("classify sign-ins: %w", err)
		}
		if len(rows) == 0 {
			return counts, targets, nil
		}
		for _, row := range rows {
			category := Classify(row)
			counts.add(category)
			if category.IsTarget() {
				targets = append(targets, row.ID)
			}
		}
		after = rows[len(rows)-1].ID
	}
}

func countSessionImpact(ctx context.Context, db DBTX, targets []uuid.UUID) (SessionCounts, error) {
	var counts SessionCounts
	organizations := map[string]struct{}{}
	for start := 0; start < len(targets); start += sessionImpactChunk {
		chunk := targets[start:min(start+sessionImpactChunk, len(targets))]
		rows, err := New(db).SessionImpact(ctx, SessionImpactParams{InactivitySeconds: InactivitySeconds, IssuerIds: chunk})
		if err != nil {
			return counts, fmt.Errorf("count sessions: %w", err)
		}
		for _, row := range rows {
			counts.IssuedOver7DaysAgo += row.IssuedOver7DaysAgo
			counts.IssuedWithin7Days += row.IssuedWithin7Days
			if row.IssuedOver7DaysAgo > 0 {
				organizations[row.OrganizationID] = struct{}{}
			}
		}
	}
	counts.Organizations = int64(len(organizations))
	return counts, nil
}

func applyDefaults(ctx context.Context, db Beginner, targets []uuid.UUID, report *Report) error {
	for _, id := range targets {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("apply defaults: %w", err)
		}
		changed, err := changeIssuer(ctx, db, id, func(ctx context.Context, q *Queries, _ UserSessionIssuer) (time.Duration, pgtype.Int4, bool, error) {
			rows, err := q.ClassifyIssuers(ctx, ClassifyIssuersParams{
				MigrationActorID:  ActorID,
				InactivitySeconds: InactivitySeconds,
				OnlyID:            uuid.NullUUID{UUID: id, Valid: true},
				AfterID:           uuid.Nil,
				BatchSize:         1,
			})
			if err != nil {
				return 0, pgtype.Int4{Int32: 0, Valid: false}, false, fmt.Errorf("classify: %w", err)
			}
			if len(rows) == 0 || !Classify(rows[0]).IsTarget() {
				return 0, pgtype.Int4{Int32: 0, Valid: false}, false, nil
			}
			return MaximumDuration, pgtype.Int4{Int32: InactivitySeconds, Valid: true}, true, nil
		})
		if err != nil {
			return fmt.Errorf("apply defaults: %w", err)
		}
		if changed {
			report.Changed++
		} else {
			report.Skipped++
		}
	}
	return nil
}

func revertDefaults(ctx context.Context, db Beginner, batchSize int32, report *Report) error {
	after := uuid.Nil
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("revert defaults: %w", err)
		}
		ids, err := New(db).ListRevertCandidates(ctx, ListRevertCandidatesParams{
			AfterID:           after,
			InactivitySeconds: InactivitySeconds,
			SessionDuration:   interval(MaximumDuration),
			MigrationActorID:  ActorID,
			BatchSize:         batchSize,
		})
		if err != nil {
			return fmt.Errorf("list revert candidates: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			changed, err := changeIssuer(ctx, db, id, revertTarget)
			if err != nil {
				return fmt.Errorf("revert defaults: %w", err)
			}
			if changed {
				report.Changed++
			} else {
				report.Skipped++
			}
		}
		after = ids[len(ids)-1]
	}
}

// revertTarget decides, under the sign-in's lock, whether revert restores it
// and to what: only if it still has the values apply sets and its latest
// update entry is this migration's, using that same entry's before snapshot.
func revertTarget(ctx context.Context, q *Queries, locked UserSessionIssuer) (time.Duration, pgtype.Int4, bool, error) {
	none := pgtype.Int4{Int32: 0, Valid: false}
	if locked.Deleted || !locked.SessionInactivityTimeoutSeconds.Valid ||
		locked.SessionInactivityTimeoutSeconds.Int32 != InactivitySeconds || locked.SessionDuration != interval(MaximumDuration) {
		return 0, none, false, nil
	}
	rows, err := q.ClassifyIssuers(ctx, ClassifyIssuersParams{
		MigrationActorID:  ActorID,
		InactivitySeconds: InactivitySeconds,
		OnlyID:            uuid.NullUUID{UUID: locked.ID, Valid: true},
		AfterID:           uuid.Nil,
		BatchSize:         1,
	})
	if err != nil || len(rows) == 0 || rows[0].OrganizationID == "" {
		return 0, none, false, err
	}
	latest, err := q.LatestUpdate(ctx, LatestUpdateParams{OrganizationID: rows[0].OrganizationID, SubjectID: locked.ID.String()})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, none, false, nil
	}
	if err != nil {
		return 0, none, false, fmt.Errorf("read latest update: %w", err)
	}
	if latest.ActorID != ActorID || latest.PreviousSessionDurationHours < 1 {
		return 0, none, false, nil
	}
	return time.Duration(latest.PreviousSessionDurationHours) * time.Hour, none, true, nil
}

// changeIssuer locks one sign-in the way an API update does, asks decide
// what its limits should be, and writes them with an audit entry in the same
// transaction. It reports whether it changed the sign-in.
func changeIssuer(
	ctx context.Context,
	db Beginner,
	id uuid.UUID,
	decide func(context.Context, *Queries, UserSessionIssuer) (time.Duration, pgtype.Int4, bool, error),
) (changed bool, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && err == nil {
			err = fmt.Errorf("rollback: %w", rbErr)
		}
	}()

	if err := usersessionsrepo.New(tx).LockUserSessionIssuerForOwnerBinding(ctx, id); err != nil {
		return false, fmt.Errorf("lock sign-in %s owner binding: %w", id, err)
	}
	q := New(tx)
	existing, err := q.LockIssuer(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock sign-in %s: %w", id, err)
	}
	duration, inactivity, ok, err := decide(ctx, q, existing)
	if err != nil {
		return false, fmt.Errorf("recheck sign-in %s: %w", id, err)
	}
	if !ok {
		return false, nil
	}
	rows, err := q.ClassifyIssuers(ctx, ClassifyIssuersParams{
		MigrationActorID:  ActorID,
		InactivitySeconds: InactivitySeconds,
		OnlyID:            uuid.NullUUID{UUID: id, Valid: true},
		AfterID:           uuid.Nil,
		BatchSize:         1,
	})
	if err != nil {
		return false, fmt.Errorf("read sign-in %s organization: %w", id, err)
	}
	if len(rows) == 0 || rows[0].OrganizationID == "" {
		// An audit entry needs an organization. A sign-in with none is left
		// alone rather than changed without a record.
		return false, nil
	}

	updated, err := q.SetIssuerLimits(ctx, SetIssuerLimitsParams{
		SessionDuration:                 interval(duration),
		SessionInactivityTimeoutSeconds: inactivity,
		ID:                              id,
	})
	if err != nil {
		return false, fmt.Errorf("update sign-in %s: %w", id, err)
	}

	projectID := uuid.Nil
	if updated.ProjectID.Valid {
		projectID = updated.ProjectID.UUID
	}
	// Webhooks are not published for bulk operator writes; the entry is
	// customer-visible in the audit log so admins can see why their limits
	// changed.
	logger := audit.NewLogger(audit.WithoutOutbox())
	if err := logger.LogUserSessionIssuerUpdate(ctx, tx, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  rows[0].OrganizationID,
		ProjectID:                       projectID,
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeSystem, ActorID),
		ActorDisplayName:                new(ActorDisplayName),
		ActorSlug:                       nil,
		UserSessionIssuerURN:            urn.NewUserSessionIssuer(updated.ID),
		Slug:                            updated.Slug,
		UserSessionIssuerSnapshotBefore: usersessions.UserSessionIssuerView(usersessionsrepo.UserSessionIssuer(existing)),
		UserSessionIssuerSnapshotAfter:  usersessions.UserSessionIssuerView(usersessionsrepo.UserSessionIssuer(updated)),
	}); err != nil {
		return false, fmt.Errorf("audit sign-in %s: %w", id, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit sign-in %s: %w", id, err)
	}
	return true, nil
}

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Days: 0, Months: 0, Valid: true}
}
