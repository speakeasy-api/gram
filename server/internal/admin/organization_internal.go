package admin

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// PostHog keys the organization group by slug, and analytics filter on this
// group property to leave internal organizations out.
//
// The property is a hint for analytics and nothing more. PostHog accepts group
// properties from any browser holding the public project key, and the group
// key is the organization's slug, so anyone can set or clear it for any
// organization. Never make it a feature flag condition or read it back as
// proof that an organization is internal: organization_metadata.internal is
// the only trustworthy source.
const (
	posthogOrganizationGroup = "organization"
	posthogInternalProperty  = "is_internal"
)

// organizationInternalMirrorWait bounds the whole mirror step, most of all its
// wait for the organization's row lock. The change is already saved by then,
// so the mirror gives up rather than hold the request open behind a lock
// someone else keeps.
const organizationInternalMirrorWait = 2 * time.Second

// OrganizationGroupIdentifier sets properties on the PostHog organization group.
type OrganizationGroupIdentifier interface {
	GroupIdentify(ctx context.Context, groupType string, groupKey string, groupProperties map[string]any) error
}

// SetOrganizationGroupIdentifier wires the PostHog client. Nil leaves the
// internal flag unmirrored.
func (s *Service) SetOrganizationGroupIdentifier(identifier OrganizationGroupIdentifier) {
	s.organizationGroups = identifier
}

// mirrorOrganizationInternal pushes the stored label to PostHog after every
// write, changed or not, so saving again repairs a value PostHog missed. The
// database is the source of truth: a failed push is logged and never fails the
// write.
//
// It sends what is stored, not what the request asked for, and it hands the
// value to PostHog while holding the organization's row lock. Two overlapping
// changes are therefore queued in the order they were stored, and the last
// value queued is the stored one. Delivery order across admin instances is
// still PostHog's; saving again repairs it.
//
// The step has its own short deadline, independent of the request's: a request
// that is cancelled once its change is saved still mirrors, and a row lock held
// elsewhere cannot keep the request waiting.
func (s *Service) mirrorOrganizationInternal(ctx context.Context, id string) {
	if s.organizationGroups == nil {
		return
	}
	logger := s.logger.With(attr.SlogOrganizationID(id))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), organizationInternalMirrorWait)
	defer cancel()

	tx, err := s.db.Begin(ctx)
	if err != nil {
		logger.ErrorContext(ctx, "failed to begin mirroring organization internal flag to posthog", attr.SlogError(err))
		return
	}
	// Nothing is written: rolling back only releases the row lock.
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	row, err := repo.New(tx).LockOrganizationInternal(ctx, id)
	if err != nil {
		logger.ErrorContext(ctx, "failed to read organization internal flag to mirror to posthog", attr.SlogError(err))
		return
	}

	err = s.organizationGroups.GroupIdentify(ctx, posthogOrganizationGroup, row.Slug, map[string]any{posthogInternalProperty: row.Internal})
	if err != nil {
		logger.ErrorContext(ctx, "failed to mirror organization internal flag to posthog", attr.SlogError(err))
	}
}

// setOrganizationInternal stores the staff-set internal label. A change is recorded as an internal audit entry in the
// same transaction: staff can see who changed the label and when, while the
// organization's admins, who can read their own audit log, cannot. Saving the
// label an organization already has writes and records nothing.
func (s *Service) setOrganizationInternal(ctx context.Context, id string, internal bool) error {
	logger := s.logger.With(attr.SlogOrganizationID(id))
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin organization internal label change").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	queries := repo.New(tx)
	before, err := queries.LockOrganizationInternal(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return oops.C(oops.CodeNotFound)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock organization internal label").LogError(ctx, logger)
	}
	if before.Internal == internal {
		return nil
	}

	rows, err := queries.AdminSetOrganizationInternal(ctx, repo.AdminSetOrganizationInternalParams{
		ID:       id,
		Internal: internal,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "set organization internal label").LogError(ctx, logger)
	}
	if rows != 1 {
		return oops.E(oops.CodeUnexpected, nil, "set organization internal label changed %d rows", rows).LogError(ctx, logger)
	}

	actor, displayName, _ := adminActor(ctx)
	if err := s.audit.LogOrganizationInternalUpdated(ctx, tx, audit.LogOrganizationInternalUpdatedEvent{
		OrganizationID:             id,
		Actor:                      actor,
		ActorDisplayName:           displayName,
		OrganizationName:           before.Name,
		OrganizationSlug:           before.Slug,
		OrganizationSnapshotBefore: &audit.OrganizationInternalSnapshot{Internal: before.Internal},
		OrganizationSnapshotAfter:  &audit.OrganizationInternalSnapshot{Internal: internal},
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log organization internal label change").LogError(ctx, logger)
	}
	if err := tx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit organization internal label change").LogError(ctx, logger)
	}

	return nil
}
