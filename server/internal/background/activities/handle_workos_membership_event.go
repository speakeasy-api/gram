package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/workos/workos-go/v6/pkg/events"
	"github.com/workos/workos-go/v6/pkg/usermanagement"

	"github.com/speakeasy-api/gram/server/internal/agentownership"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgcap"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

type workosMembershipRole struct {
	Slug string `json:"slug"`
}

type workosMembershipEventPayload struct {
	ID             string                 `json:"id"`
	Object         string                 `json:"object"`
	OrganizationID string                 `json:"organization_id"`
	UserID         string                 `json:"user_id"`
	RoleSlug       string                 `json:"role_slug"`
	Role           workosMembershipRole   `json:"role"`
	Roles          []workosMembershipRole `json:"roles"`
	Status         string                 `json:"status"`
	UpdatedAt      time.Time              `json:"updated_at"`
}

// handleOrganizationMembershipEvent applies an organization_membership.*
// event. A delete event or an update carrying status=inactive deprovisions
// the user's organization access — SCIM deactivation (e.g. suspending a user
// in the IdP) surfaces as organization_membership.updated with
// status=inactive, not as a delete event. Anything else upserts, and a later
// update with status=active restores access through that path.
func handleOrganizationMembershipEvent(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event) (postCommitEffects, error) {
	var none postCommitEffects

	payload, err := decodeWorkOSMembershipPayload(event)
	if err != nil {
		return none, err
	}
	logger = logger.With(
		attr.SlogWorkOSOrganizationID(payload.OrganizationID),
		attr.SlogWorkOSUserID(payload.UserID),
	)

	org, err := orgrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping membership event for unknown organization")
		return none, nil
	case err != nil:
		return none, fmt.Errorf("get organization by workos id %q: %w", payload.OrganizationID, err)
	}

	if err := orgrepo.New(dbtx).LockOrganizationWorkOSUserMembership(ctx, orgrepo.LockOrganizationWorkOSUserMembershipParams{
		OrganizationID: org.ID,
		WorkosUserID:   payload.UserID,
	}); err != nil {
		return none, fmt.Errorf("lock organization workos user membership for %q: %w", payload.ID, err)
	}

	gramUserID, err := usersrepo.New(dbtx).GetUserIDByWorkosID(ctx, conv.ToPGText(payload.UserID))
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, fmt.Errorf("get user by workos id %q: %w", payload.UserID, err)
	}

	if gramUserID != "" {
		if err := orgrepo.New(dbtx).LockOrganizationUserMembership(ctx, orgrepo.LockOrganizationUserMembershipParams{
			OrganizationID: org.ID,
			UserID:         gramUserID,
		}); err != nil {
			return none, fmt.Errorf("lock organization user membership for %q: %w", payload.ID, err)
		}
	}

	var currentUserRel *orgrepo.OrganizationUserRelationship
	if gramUserID != "" {
		rel, err := orgrepo.New(dbtx).GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
			OrganizationID: org.ID,
			UserID:         conv.ToPGText(gramUserID),
		})
		switch {
		case err == nil:
			currentUserRel = &rel
		case !errors.Is(err, pgx.ErrNoRows):
			return none, fmt.Errorf("get organization relationship for user %q: %w", gramUserID, err)
		}
	}

	if currentUserRel != nil {
		var currentUpdatedAt *time.Time
		if currentUserRel.WorkosUpdatedAt.Valid {
			currentUpdatedAt = &currentUserRel.WorkosUpdatedAt.Time
		}
		if !ShouldProcessEvent(conv.FromPGText[string](currentUserRel.WorkosLastEventID), currentUpdatedAt, event.ID, payload.UpdatedAt) {
			return none, nil
		}
	}

	existing, err := getMembershipRelationshipCursor(ctx, orgrepo.New(dbtx), org.ID, gramUserID, payload.ID)
	if err != nil {
		return none, err
	}
	if !ShouldProcessEvent(existing.lastEventID, existing.updatedAt, event.ID, payload.UpdatedAt) {
		return none, nil
	}

	deleted := workos.EventKind(event.Event) == workos.EventKindOrganizationMembershipDeleted
	if deleted || payload.Status == string(usermanagement.Inactive) {
		if hasDifferentActiveMembership(existing, currentUserRel, payload.ID) {
			return none, nil
		}
		reason := agentownership.OwnerReassignmentReasonOwnerInactive
		if deleted {
			reason = agentownership.OwnerReassignmentReasonMembershipLost
		}
		return deprovisionOrganizationAccess(ctx, dbtx, deprovisionOrganizationAccessParams{
			organizationID:     org.ID,
			gramUserID:         gramUserID,
			workosUserID:       payload.UserID,
			workosMembershipID: payload.ID,
			eventID:            event.ID,
			eventUpdatedAt:     payload.UpdatedAt,
			ownerLossReason:    reason,
		})
	}

	if hasNewerActiveMembership(existing, currentUserRel, payload.ID, payload.UpdatedAt) {
		return none, nil
	}

	created := workos.EventKind(event.Event) == workos.EventKindOrganizationMembershipCreated
	enforce := firstMembershipEvent(existing, created, time.Now())
	if enforce {
		if err := orgcap.LockUser(ctx, dbtx, payload.UserID); err != nil {
			return none, fmt.Errorf("lock organization cap for membership %q: %w", payload.ID, err)
		}
		if err := orglifecycle.LockMetadataTx(ctx, dbtx, org.ID); err != nil {
			return none, fmt.Errorf("lock lifecycle before membership cap: %w", err)
		}
	}
	applied, err := upsertOrganizationMembership(ctx, dbtx, org.ID, gramUserID, event, payload)
	if err != nil {
		return none, err
	}
	if !applied {
		return none, nil
	}
	if enforce {
		capped, err := orgcap.Enforce(ctx, dbtx, audit.NewLogger(), orgcap.NewMembership{
			OrganizationID: org.ID,
			UserID:         gramUserID,
			WorkOSUserID:   payload.UserID,
		})
		if err != nil {
			return none, fmt.Errorf("enforce mirrored organization cap for membership %q: %w", payload.ID, err)
		}
		if capped {
			logger.WarnContext(ctx, "disabled mirrored organization over the per-user cap", attr.SlogOrganizationID(org.ID))
		}
	}
	// Membership changes alter which emails resolve in the identity map.
	none.refreshIdentityMap = true
	// A cached organization list without this org would keep denying the
	// member until the TTL ran out; drop it so the next access check sees the
	// new row. Unknown users have nothing cached.
	none.invalidateUserInfoCacheUserID = gramUserID
	return none, nil
}

// upsertOrganizationMembership records an active membership and declaratively
// syncs the member's WorkOS role assignments. Caller owns the
// ShouldProcessEvent guard. Returns false when the target row is marked
// administrator-removed, skipping role assignment sync as well.
func upsertOrganizationMembership(ctx context.Context, dbtx pgx.Tx, organizationID string, gramUserID string, event events.Event, payload workosMembershipEventPayload) (bool, error) {
	applied, err := orgrepo.New(dbtx).UpsertWorkOSMembership(ctx, orgrepo.UpsertWorkOSMembershipParams{
		OrganizationID:     organizationID,
		UserID:             conv.ToPGTextEmpty(gramUserID),
		WorkosUserID:       conv.ToPGText(payload.UserID),
		WorkosMembershipID: conv.ToPGText(payload.ID),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(payload.UpdatedAt),
		WorkosLastEventID:  conv.ToPGText(event.ID),
	})
	if err != nil {
		return false, fmt.Errorf("upsert organization membership %q: %w", payload.ID, err)
	}
	if !applied {
		return false, nil
	}

	if err := orgrepo.New(dbtx).SyncUserOrganizationRoleAssignments(ctx, orgrepo.SyncUserOrganizationRoleAssignmentsParams{
		OrganizationID:     organizationID,
		WorkosUserID:       payload.UserID,
		UserID:             conv.ToPGTextEmpty(gramUserID),
		WorkosMembershipID: conv.ToPGText(payload.ID),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(payload.UpdatedAt),
		WorkosLastEventID:  conv.ToPGText(event.ID),
		WorkosRoleSlugs:    membershipRoleSlugs(payload),
	}); err != nil {
		return false, fmt.Errorf("sync organization role assignments for membership %q: %w", payload.ID, err)
	}

	return true, nil
}

// recentMembershipWindow is how long after login writes a membership row,
// before any event reached it, that row still counts as new. Event processing
// normally follows within a minute.
const recentMembershipWindow = 24 * time.Hour

type membershipRelationship struct {
	known              bool
	deleted            bool
	workosMembershipID string
	lastEventID        *string
	updatedAt          *time.Time
	createdAt          time.Time
}

// firstMembershipEvent reports whether this event is the first to record the
// membership, so the organization limit applies to it. A row written at login
// carries no event cursor; for a created event soon after, login only got
// there before the event did.
func firstMembershipEvent(existing membershipRelationship, created bool, now time.Time) bool {
	if !created {
		return false
	}
	if !existing.known {
		return true
	}
	return existing.lastEventID == nil && now.Sub(existing.createdAt) < recentMembershipWindow
}

func getMembershipRelationshipCursor(ctx context.Context, repo *orgrepo.Queries, organizationID, gramUserID, workosMembershipID string) (membershipRelationship, error) {
	var none membershipRelationship
	existing, err := repo.GetRelationshipByMembershipID(ctx, conv.ToPGText(workosMembershipID))
	if errors.Is(err, pgx.ErrNoRows) && gramUserID != "" {
		existing, err = repo.GetOrganizationRelationshipForUser(ctx, orgrepo.GetOrganizationRelationshipForUserParams{
			OrganizationID: organizationID,
			UserID:         conv.ToPGText(gramUserID),
		})
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return none, nil
	case err != nil:
		return none, fmt.Errorf("get organization membership %q: %w", workosMembershipID, err)
	}

	found := membershipRelationship{
		known:              true,
		deleted:            existing.Deleted,
		workosMembershipID: conv.FromPGTextOrEmpty[string](existing.WorkosMembershipID),
		lastEventID:        nil,
		updatedAt:          nil,
		createdAt:          existing.CreatedAt.Time,
	}
	if existing.WorkosLastEventID.Valid {
		found.lastEventID = &existing.WorkosLastEventID.String
	}
	if existing.WorkosUpdatedAt.Valid {
		found.updatedAt = &existing.WorkosUpdatedAt.Time
	}

	return found, nil
}

func hasDifferentActiveMembership(existing membershipRelationship, currentUserRel *orgrepo.OrganizationUserRelationship, incomingMembershipID string) bool {
	if existing.known && !existing.deleted && existing.workosMembershipID != "" && existing.workosMembershipID != incomingMembershipID {
		return true
	}
	if currentUserRel != nil && !currentUserRel.Deleted && currentUserRel.WorkosMembershipID.Valid && currentUserRel.WorkosMembershipID.String != "" && currentUserRel.WorkosMembershipID.String != incomingMembershipID {
		return true
	}
	return false
}

func hasNewerActiveMembership(existing membershipRelationship, currentUserRel *orgrepo.OrganizationUserRelationship, incomingMembershipID string, eventUpdatedAt time.Time) bool {
	if existing.known && !existing.deleted && existing.workosMembershipID != "" && existing.workosMembershipID != incomingMembershipID && eventUpdatedAt.Before(existing.createdAt) {
		return true
	}
	if currentUserRel != nil && !currentUserRel.Deleted && currentUserRel.WorkosMembershipID.Valid && currentUserRel.WorkosMembershipID.String != "" && currentUserRel.WorkosMembershipID.String != incomingMembershipID && currentUserRel.CreatedAt.Valid && eventUpdatedAt.Before(currentUserRel.CreatedAt.Time) {
		return true
	}
	return false
}

func decodeWorkOSMembershipPayload(event events.Event) (workosMembershipEventPayload, error) {
	var payload workosMembershipEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return payload, oops.Permanent(fmt.Errorf("unmarshal organization membership event payload: %w", err))
	}
	if payload.ID == "" || payload.OrganizationID == "" || payload.UserID == "" || payload.UpdatedAt.IsZero() {
		return payload, oops.Permanent(fmt.Errorf("invalid organization membership event payload"))
	}
	return payload, nil
}

func membershipRoleSlugs(payload workosMembershipEventPayload) []string {
	roleSlugs := make([]string, 0, len(payload.Roles)+2)
	for _, role := range payload.Roles {
		if role.Slug != "" {
			roleSlugs = append(roleSlugs, role.Slug)
		}
	}
	if payload.Role.Slug != "" {
		roleSlugs = append(roleSlugs, payload.Role.Slug)
	}
	if payload.RoleSlug != "" {
		roleSlugs = append(roleSlugs, payload.RoleSlug)
	}

	slices.Sort(roleSlugs)
	return slices.Compact(roleSlugs)
}
