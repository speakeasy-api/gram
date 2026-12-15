package dcrrollout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/lifecycle"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var (
	// ErrInvalidMode is a mode outside dcr.Modes.
	ErrInvalidMode = errors.New("DCR admission mode must be enabled or disabled")

	// ErrIssuerNotFound is an issuer ID that names no live issuer the
	// organization owns.
	ErrIssuerNotFound = errors.New("no live MCP sign-in with that ID in that organization")

	// ErrNoIssuers is an organization-wide change to an organization that owns
	// no live issuer.
	ErrNoIssuers = errors.New("the organization has no live MCP sign-ins")

	// ErrTooManyIssuers is an organization-wide change over more than
	// MaxIssuers issuers, refused rather than applied in part.
	ErrTooManyIssuers = fmt.Errorf("the organization has more than %d MCP sign-ins; change them one at a time", MaxIssuers)

	// ErrStale is a change whose issuers or their settings differ from the
	// preview it was confirmed against, or that collided with another writer.
	ErrStale = errors.New("the MCP sign-ins or their settings changed since the preview; preview the change again")

	// ErrIncompleteReport is a preview disabling DCR whose report reached its
	// row cap, so its lockout warnings may have missed clients.
	ErrIncompleteReport = errors.New("too many clients to check every MCP sign-in for lockout warnings; disable DCR one MCP sign-in at a time")
)

// Change sets the DCR admission mode of one issuer, or of every issuer an
// organization owns.
type Change struct {
	// OrganizationID is the exact organization that owns the issuers.
	OrganizationID string

	// IssuerID selects one exact issuer. When not valid, the change covers
	// every live issuer the organization owns, directly or through its
	// projects.
	IssuerID uuid.NullUUID

	// Mode is the DCR admission mode to store.
	Mode dcr.Mode
}

// Actor is who applies a change, as the audit log records it.
type Actor struct {
	// Principal is the staff member.
	Principal urn.Principal

	// DisplayName is the staff member's name, nil when unknown.
	DisplayName *string
}

// IssuerChange is one issuer's DCR admission mode before and after a change.
type IssuerChange struct {
	// ID is the issuer's canonical ID.
	ID uuid.UUID

	// Slug is the issuer's slug.
	Slug string

	// Owner is the tier the issuer belongs to.
	Owner Owner

	// ProjectID is the owning project, set only for project issuers.
	ProjectID uuid.NullUUID

	// ProjectName is the owning project's name, empty for organization issuers.
	ProjectName string

	// ProjectSlug is the owning project's slug, empty for organization issuers.
	// Unlike the name it is unique, so it tells same-named projects apart.
	ProjectSlug string

	// BeforeStored is the stored mode before the change, nil when unset.
	BeforeStored *string

	// Before is the mode in force before the change.
	Before dcr.Mode

	// After is the mode stored and in force after the change.
	After dcr.Mode

	// Changed reports whether the stored value changes. Enabling an issuer
	// whose mode is unset changes nothing, since unset already resolves to
	// enabled, so it writes no update and no audit entry.
	Changed bool

	// Warnings are reasons the change would leave new clients no automatic
	// way to register. Only a change disabling DCR sets them.
	Warnings []Warning
}

// Plan is a change's effect on every issuer it covers.
type Plan struct {
	// OrganizationID is the organization that owns the issuers.
	OrganizationID string

	// Mode is the mode the change stores.
	Mode dcr.Mode

	// Issuers are the covered issuers, ordered by ID.
	Issuers []IssuerChange

	// Fingerprint identifies the scope, the mode, and the exact issuers,
	// settings and warnings the plan was computed from. Apply refuses a
	// different one.
	Fingerprint string
}

// Preview reports what the change would do, without changing anything.
// Enabling DCR reads only the issuers, so restoring registration does not
// depend on the usage report; disabling it reads the full report for its
// lockout warnings and needs the catalog.
func Preview(ctx context.Context, db repo.DBTX, catalog *aivendors.Snapshot, change Change, now time.Time) (Plan, error) {
	issuers, err := assess(ctx, db, catalog, change, now)
	if err != nil {
		return Plan{}, err
	}
	return newPlan(change, issuers), nil
}

// assess reads the issuers a change covers and, when it disables DCR, their
// lockout warnings.
func assess(ctx context.Context, db repo.DBTX, catalog *aivendors.Snapshot, change Change, now time.Time) ([]Issuer, error) {
	if !dcr.IsValidMode(string(change.Mode)) {
		return nil, ErrInvalidMode
	}
	var issuers []Issuer
	if change.Mode == dcr.ModeDisabled {
		if catalog == nil {
			return nil, errors.New("disabling DCR needs the AI client catalog for its lockout warnings")
		}
		report, err := Describe(ctx, db, catalog, change.OrganizationID, change.IssuerID, now)
		if err != nil {
			return nil, err
		}
		if report.IssuersTruncated && !change.IssuerID.Valid {
			return nil, ErrTooManyIssuers
		}
		if report.ClientsTruncated {
			// The lockout warnings may have missed clients, so they cannot be
			// shown as complete.
			return nil, ErrIncompleteReport
		}
		issuers = report.Issuers
	} else {
		rows, err := repo.New(db).ListDCRRolloutIssuers(ctx, repo.ListDCRRolloutIssuersParams{IssuerID: change.IssuerID, OrganizationID: change.OrganizationID, LimitValue: MaxIssuers + 1})
		if err != nil {
			return nil, fmt.Errorf("list inbound session issuers: %w", err)
		}
		if len(rows) > MaxIssuers {
			return nil, ErrTooManyIssuers
		}
		for _, row := range rows {
			issuers = append(issuers, newIssuer(row))
		}
	}
	if err := requireTargets(change, len(issuers)); err != nil {
		return nil, err
	}
	return issuers, nil
}

func newPlan(change Change, issuers []Issuer) Plan {
	plan := Plan{OrganizationID: change.OrganizationID, Mode: change.Mode, Issuers: []IssuerChange{}, Fingerprint: fingerprint(change, issuers)}
	for _, issuer := range issuers {
		issuerChange := IssuerChange{
			ID:           issuer.ID,
			Slug:         issuer.Slug,
			Owner:        issuer.Owner,
			ProjectID:    issuer.ProjectID,
			ProjectName:  issuer.ProjectName,
			ProjectSlug:  issuer.ProjectSlug,
			BeforeStored: issuer.DCRModeStored,
			Before:       issuer.DCRMode,
			After:        change.Mode,
			Changed:      changes(issuer.DCRModeStored, change.Mode),
			Warnings:     []Warning{},
		}
		if change.Mode == dcr.ModeDisabled {
			issuerChange.Warnings = issuer.Warnings
		}
		plan.Issuers = append(plan.Issuers, issuerChange)
	}
	return plan
}

// changes reports whether storing mode changes what is stored. Unset already
// resolves to enabled, so enabling an unset issuer leaves it unset.
func changes(stored *string, mode dcr.Mode) bool {
	if stored == nil {
		return mode != dcr.ModeEnabled
	}
	return *stored != string(mode)
}

// Apply stores the change's mode on every issuer it covers, provided the
// issuers, their settings and, when disabling, their lockout warnings still
// match expectedFingerprint from Preview. catalog may be nil only when
// enabling. Each changed issuer records a user-session-issuer:update audit
// entry in tx. It takes every issuer's advisory lock in ID order before any row
// lock, as issuer migration does, so the two cannot deadlock; a lock conflict
// another writer still causes is reported as ErrStale. Once the locks are held
// it reads the issuers and warnings again, so an issuer created or changed
// while it waited is refused as stale rather than left out. The caller commits
// tx, and rolls it back on error.
func Apply(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, actor Actor, catalog *aivendors.Snapshot, change Change, expectedFingerprint string, now time.Time) (Plan, error) {
	plan, err := apply(ctx, tx, auditLogger, actor, catalog, change, expectedFingerprint, now)
	if lockConflict(err) {
		return Plan{}, fmt.Errorf("%w: %w", ErrStale, err)
	}
	return plan, err
}

func apply(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, actor Actor, catalog *aivendors.Snapshot, change Change, expectedFingerprint string, now time.Time) (Plan, error) {
	if !dcr.IsValidMode(string(change.Mode)) {
		return Plan{}, ErrInvalidMode
	}
	q := repo.New(tx)
	rows, err := q.ListDCRRolloutIssuers(ctx, repo.ListDCRRolloutIssuersParams{IssuerID: change.IssuerID, OrganizationID: change.OrganizationID, LimitValue: MaxIssuers + 1})
	if err != nil {
		return Plan{}, fmt.Errorf("list inbound session issuers: %w", err)
	}
	if len(rows) > MaxIssuers {
		return Plan{}, ErrTooManyIssuers
	}
	// Rows are in ID order.
	for _, row := range rows {
		if err := q.LockUserSessionIssuerForOwnerBinding(ctx, row.ID); err != nil {
			return Plan{}, fmt.Errorf("lock inbound session issuer %s: %w", row.ID, err)
		}
	}
	locked := make(map[uuid.UUID]repo.UserSessionIssuer, len(rows))
	for _, row := range rows {
		issuer, err := lockIssuer(ctx, tx, change.OrganizationID, row.ProjectID, row.ID)
		if err != nil {
			return Plan{}, err
		}
		locked[issuer.ID] = issuer
	}

	// Read again under the locks: the issuer set, settings and warnings the
	// change is checked against are then the ones it is applied to.
	issuers, err := assess(ctx, tx, catalog, change, now)
	if err != nil {
		return Plan{}, err
	}
	for _, issuer := range issuers {
		if _, ok := locked[issuer.ID]; !ok {
			// Created after the issuers were listed for locking.
			return Plan{}, ErrStale
		}
	}
	plan := newPlan(change, issuers)
	if plan.Fingerprint != expectedFingerprint {
		return Plan{}, ErrStale
	}
	for _, issuerChange := range plan.Issuers {
		if !issuerChange.Changed {
			continue
		}
		if err := storeMode(ctx, tx, auditLogger, actor, change, locked[issuerChange.ID]); err != nil {
			return Plan{}, err
		}
	}
	return plan, nil
}

// lockIssuer takes the issuer's advisory and row locks, verifying it is still
// live and owned by the organization, and reads it under them.
func lockIssuer(ctx context.Context, tx pgx.Tx, organizationID string, projectID uuid.NullUUID, id uuid.UUID) (repo.UserSessionIssuer, error) {
	if err := lifecycle.LockUserIssuer(ctx, tx, organizationID, projectID.UUID, id); err != nil {
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeNotFound {
			return repo.UserSessionIssuer{}, ErrStale
		}
		return repo.UserSessionIssuer{}, fmt.Errorf("lock inbound session issuer: %w", err)
	}
	issuer, err := repo.New(tx).GetUserSessionIssuerByID(ctx, repo.GetUserSessionIssuerByIDParams{ID: id, ProjectID: projectID.UUID, OrganizationID: organizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.UserSessionIssuer{}, ErrStale
	}
	if err != nil {
		return repo.UserSessionIssuer{}, fmt.Errorf("read locked inbound session issuer: %w", err)
	}
	return issuer, nil
}

// storeMode writes the mode through the update for the issuer's tier, leaving
// every other setting as stored, and records the audit entry.
func storeMode(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, actor Actor, change Change, before repo.UserSessionIssuer) error {
	q := repo.New(tx)
	mode := conv.ToPGText(string(change.Mode))
	var (
		after repo.UserSessionIssuer
		err   error
	)
	if before.ProjectID.Valid {
		after, err = q.UpdateUserSessionIssuer(ctx, repo.UpdateUserSessionIssuerParams{
			// Omitted fields keep their stored values.
			Slug:                                   pgtype.Text{String: "", Valid: false},
			AuthnChallengeMode:                     pgtype.Text{String: "", Valid: false},
			SessionDuration:                        pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
			SessionInactivityTimeoutSeconds:        pgtype.Int4{Int32: 0, Valid: false},
			ClientIDMetadataAdmissionMode:          pgtype.Text{String: "", Valid: false},
			AllowedRedirectHosts:                   nil,
			DynamicClientRegistrationAdmissionMode: mode,
			ID:                                     before.ID,
			ProjectID:                              before.ProjectID.UUID,
		})
	} else {
		after, err = q.UpdateOrganizationUserSessionIssuer(ctx, repo.UpdateOrganizationUserSessionIssuerParams{
			// Omitted fields keep their stored values.
			Slug:                                   pgtype.Text{String: "", Valid: false},
			AuthnChallengeMode:                     pgtype.Text{String: "", Valid: false},
			SessionDuration:                        pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
			SessionInactivityTimeoutSeconds:        pgtype.Int4{Int32: 0, Valid: false},
			ClientIDMetadataAdmissionMode:          pgtype.Text{String: "", Valid: false},
			AllowedRedirectHosts:                   nil,
			DynamicClientRegistrationAdmissionMode: mode,
			TrustedRemoteSessionIssuerID:           pgtype.Text{String: "", Valid: false},
			TrustedRemoteSessionClientID:           pgtype.Text{String: "", Valid: false},
			ID:                                     before.ID,
			OrganizationID:                         change.OrganizationID,
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return fmt.Errorf("update inbound session issuer DCR admission mode: %w", err)
	}

	if err := auditLogger.LogUserSessionIssuerUpdate(ctx, tx, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  change.OrganizationID,
		ProjectID:                       before.ProjectID.UUID,
		Actor:                           actor.Principal,
		ActorDisplayName:                actor.DisplayName,
		ActorSlug:                       nil,
		UserSessionIssuerURN:            urn.NewUserSessionIssuer(after.ID),
		Slug:                            after.Slug,
		UserSessionIssuerSnapshotBefore: usersessions.UserSessionIssuerView(before),
		UserSessionIssuerSnapshotAfter:  usersessions.UserSessionIssuerView(after),
	}); err != nil {
		return fmt.Errorf("audit inbound session issuer DCR admission mode: %w", err)
	}
	return nil
}

func requireTargets(change Change, n int) error {
	switch {
	case n > 0:
		return nil
	case change.IssuerID.Valid:
		return ErrIssuerNotFound
	default:
		return ErrNoIssuers
	}
}

// fingerprint hashes the scope, the mode and every covered issuer's ID,
// stored DCR mode, settings update time and, when disabling, lockout warnings,
// in ID order. An issuer added, removed or changed since the preview,
// including a CIMD mode change or a change reverted since, or a warning that
// appeared or cleared, changes it, as does replaying a one-issuer preview as an
// organization-wide change.
func fingerprint(change Change, issuers []Issuer) string {
	hash := sha256.New()
	scope := "organization"
	if change.IssuerID.Valid {
		scope = "issuer:" + change.IssuerID.UUID.String()
	}
	_, _ = fmt.Fprintf(hash, "organization=%s\nscope=%s\nmode=%s\n", change.OrganizationID, scope, change.Mode)
	for _, issuer := range issuers {
		stored := "<unset>"
		if issuer.DCRModeStored != nil {
			stored = "=" + *issuer.DCRModeStored
		}
		_, _ = fmt.Fprintf(hash, "issuer=%s stored%s updated=%d", issuer.ID, stored, issuer.UpdatedAt.UnixMicro())
		if change.Mode == dcr.ModeDisabled {
			for _, warning := range issuer.Warnings {
				_, _ = fmt.Fprintf(hash, " warning=%s", warning)
			}
		}
		_, _ = fmt.Fprintln(hash)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// lockConflict reports a deadlock or lock timeout, which another writer
// holding these issuers causes and which a fresh preview resolves.
func lockConflict(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && (pgErr.Code == pgerrcode.DeadlockDetected || pgErr.Code == pgerrcode.LockNotAvailable)
}
