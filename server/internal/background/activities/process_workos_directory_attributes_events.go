package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/workos/workos-go/v6/pkg/directorysync"
	"github.com/workos/workos-go/v6/pkg/events"

	"github.com/speakeasy-api/gram/server/internal/agentownership"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/database"
	directoryrepo "github.com/speakeasy-api/gram/server/internal/directory/repo"
	"github.com/speakeasy-api/gram/server/internal/directoryreview"
	directoryreviewrepo "github.com/speakeasy-api/gram/server/internal/directoryreview/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

type workosDirectoryGroupEventPayload struct {
	ID             string          `json:"id"`
	DirectoryID    string          `json:"directory_id"`
	OrganizationID string          `json:"organization_id"`
	Name           string          `json:"name"`
	RawAttributes  json.RawMessage `json:"raw_attributes"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

type workosDirectoryUserEventPayload struct {
	ID               string          `json:"id"`
	DirectoryID      string          `json:"directory_id"`
	OrganizationID   string          `json:"organization_id"`
	Email            string          `json:"email"`
	CustomAttributes json.RawMessage `json:"custom_attributes"`
	Username         string          `json:"username"`
	FirstName        string          `json:"first_name"`
	LastName         string          `json:"last_name"`
	State            string          `json:"state"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

type workosDirectoryGroupMembershipEventPayload struct {
	User  workosDirectoryUserEventPayload  `json:"user"`
	Group workosDirectoryGroupEventPayload `json:"group"`
}

// handleDirectoryUserEvent applies a dsync.user.* event, then raises and
// settles the directory review decisions the change causes, in the same
// transaction.
func handleDirectoryUserEvent(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event) (postCommitEffects, error) {
	var none postCommitEffects

	var payload workosDirectoryUserEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return none, oops.Permanent(oops.E(oops.CodeBadRequest, err, "unmarshal directory user event payload"))
	}
	if payload.ID == "" {
		return none, oops.Permanent(oops.E(oops.CodeBadRequest, nil, "invalid directory user event payload missing ID"))
	}

	// Review is scoped to the organization the event names. An event without
	// one, or for an organization we don't know, is left to the hourly sweep.
	organizationID, err := directoryReviewOrganizationID(ctx, dbtx, payload.OrganizationID)
	if err != nil {
		return none, err
	}
	var before directoryreview.UserAttributes
	if organizationID != "" {
		if before, err = directoryUserReviewSnapshot(ctx, dbtx, organizationID, payload.ID); err != nil {
			return none, err
		}
	}
	effects, err := applyDirectoryUserEvent(ctx, logger, dbtx, event, payload)
	if err != nil {
		return none, err
	}
	if organizationID == "" {
		return effects, nil
	}
	after, err := directoryUserReviewSnapshot(ctx, dbtx, organizationID, payload.ID)
	if err != nil {
		return none, err
	}
	if _, err := directoryreview.ReconcileUserChange(ctx, dbtx, organizationID, payload.ID, before, after); err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "review directory user change")
	}
	return effects, nil
}

// directoryReviewOrganizationID resolves the organization a directory event
// names, or "" when the event names none or an unknown one.
func directoryReviewOrganizationID(ctx context.Context, dbtx database.DBTX, workosOrganizationID string) (string, error) {
	if workosOrganizationID == "" {
		return "", nil
	}
	org, err := organizationsrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrganizationID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", oops.E(oops.CodeUnexpected, err, "get organization for directory review")
	}
	return org.ID, nil
}

// directoryUserReviewSnapshot reads an organization's directory user's
// attributes, nil when the user is missing or not live.
func directoryUserReviewSnapshot(ctx context.Context, dbtx database.DBTX, organizationID, workosDirectoryUserID string) (directoryreview.UserAttributes, error) {
	attributes, err := directoryreview.LoadUserAttributes(ctx, dbtx, organizationID, workosDirectoryUserID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read directory user attributes for review")
	}
	return attributes, nil
}

// reviewDirectoryGroup raises and settles the directory review decisions for
// a group an event created, changed or deleted, within the organization the
// event names.
func reviewDirectoryGroup(ctx context.Context, dbtx pgx.Tx, workosOrganizationID, workosDirectoryGroupID string) error {
	organizationID, err := directoryReviewOrganizationID(ctx, dbtx, workosOrganizationID)
	if err != nil || organizationID == "" {
		return err
	}
	groupID, err := directoryreviewrepo.New(dbtx).GetDirectoryGroupIDForReview(ctx, directoryreviewrepo.GetDirectoryGroupIDForReviewParams{
		OrganizationID:         organizationID,
		WorkosDirectoryGroupID: workosDirectoryGroupID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "get directory group for review")
	}
	if _, err := directoryreview.ReconcileGroup(ctx, dbtx, organizationID, groupID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "review directory group change")
	}
	return nil
}

func applyDirectoryUserEvent(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event, payload workosDirectoryUserEventPayload) (postCommitEffects, error) {
	var none postCommitEffects

	switch workos.EventKind(event.Event) {
	case workos.EventKindDirectorySyncUserCreated, workos.EventKindDirectorySyncUserUpdated:
		// A non-active state on a create/update is how SCIM deactivation
		// (e.g. suspending a user in the IdP) surfaces: WorkOS emits
		// dsync.user.updated with state=inactive rather than a delete event.
		if payload.State != "" && payload.State != string(directorysync.Active) {
			return deactivateDirectoryUser(ctx, logger, dbtx, event, payload)
		}
		return none, upsertDirectoryUser(ctx, logger, dbtx, event, payload)
	case workos.EventKindDirectorySyncUserDeleted:
		org, err := organizationsrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
		if errors.Is(err, pgx.ErrNoRows) {
			return none, nil
		}
		if err != nil {
			return none, oops.E(oops.CodeUnexpected, err, "get organization by WorkOS ID")
		}
		existing, err := directoryrepo.New(dbtx).GetDirectoryUserSyncStateByWorkOSID(ctx, payload.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return none, nil
		}
		if err != nil {
			return none, oops.E(oops.CodeUnexpected, err, "get directory user sync state")
		}
		if existing.OrganizationID != org.ID {
			logger.WarnContext(ctx, "skipping directory user deletion with conflicting tenant", attr.SlogWorkOSDirectoryUserID(payload.ID))
			return none, nil
		}
		var rowUpdatedAt *time.Time
		if existing.WorkosUpdatedAt.Valid {
			rowUpdatedAt = &existing.WorkosUpdatedAt.Time
		}
		eventUpdatedAt := conv.Default(payload.UpdatedAt, event.CreatedAt)
		if !ShouldProcessEvent(conv.FromPGText[string](existing.WorkosLastEventID), rowUpdatedAt, event.ID, eventUpdatedAt) {
			return none, nil
		}
		if _, err := directoryrepo.New(dbtx).DeleteDirectoryUserByWorkOSID(ctx, directoryrepo.DeleteDirectoryUserByWorkOSIDParams{
			OrganizationID:        org.ID,
			WorkosDeletedAt:       conv.ToPGTimestamptz(eventUpdatedAt),
			WorkosLastEventID:     conv.ToPGText(event.ID),
			WorkosDirectoryUserID: payload.ID,
			DirectoryID:           conv.ToPGTextEmpty(payload.DirectoryID),
		}); err != nil {
			return none, oops.E(oops.CodeUnexpected, err, "delete directory user")
		}
		return none, nil
	default:
		return none, nil
	}
}

func handleDirectoryGroupEvent(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event) error {
	var payload workosDirectoryGroupEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(oops.E(oops.CodeBadRequest, err, "unmarshal directory group event payload"))
	}
	if payload.ID == "" {
		return oops.Permanent(oops.E(oops.CodeBadRequest, nil, "invalid directory group event payload missing ID"))
	}

	switch workos.EventKind(event.Event) {
	case workos.EventKindDirectorySyncGroupCreated, workos.EventKindDirectorySyncGroupUpdated:
		if err := upsertDirectoryGroup(ctx, logger, dbtx, event, payload); err != nil {
			return err
		}
	case workos.EventKindDirectorySyncGroupDeleted:
		if err := deleteDirectoryGroup(ctx, logger, dbtx, event, payload); err != nil {
			return err
		}
	default:
		return nil
	}
	return reviewDirectoryGroup(ctx, dbtx, payload.OrganizationID, payload.ID)
}

func handleDirectoryGroupMembershipEvent(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event) error {
	var payload workosDirectoryGroupMembershipEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(oops.E(oops.CodeBadRequest, err, "unmarshal directory group membership event payload"))
	}
	if payload.User.ID == "" || payload.Group.ID == "" {
		return oops.Permanent(oops.E(oops.CodeBadRequest, nil, "invalid directory group membership event payload missing user or group ID"))
	}

	switch workos.EventKind(event.Event) {
	case workos.EventKindDirectorySyncGroupUserAdded:
		return openDirectoryGroupMembership(ctx, logger, dbtx, event, payload)
	case workos.EventKindDirectorySyncGroupUserRemoved:
		return closeDirectoryGroupMembership(ctx, logger, dbtx, event, payload)
	default:
		return nil
	}
}

func upsertDirectoryGroup(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, payload workosDirectoryGroupEventPayload) error {
	org, err := organizationsrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get organization by WorkOS ID")
	}

	existing, err := directoryrepo.New(dbtx).GetDirectoryGroupSyncStateByWorkOSID(ctx, payload.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "get directory group sync state")
	}
	if err == nil {
		if existing.OrganizationID != org.ID {
			logger.WarnContext(ctx, "skipping directory group event with conflicting tenant", attr.SlogWorkOSDirectoryGroupID(payload.ID))
			return nil
		}
		var rowUpdatedAt *time.Time
		if existing.WorkosUpdatedAt.Valid {
			rowUpdatedAt = &existing.WorkosUpdatedAt.Time
		}
		if !ShouldProcessEvent(conv.FromPGText[string](existing.WorkosLastEventID), rowUpdatedAt, event.ID, conv.Default(payload.UpdatedAt, event.CreatedAt)) {
			return nil
		}
	}

	attributes := payload.RawAttributes
	if len(attributes) == 0 || string(attributes) == "null" {
		attributes = []byte("{}")
	}
	if _, err := directoryrepo.New(dbtx).UpsertDirectoryGroup(ctx, directoryrepo.UpsertDirectoryGroupParams{
		OrganizationID:         org.ID,
		WorkosDirectoryGroupID: payload.ID,
		DirectoryID:            conv.ToPGTextEmpty(payload.DirectoryID),
		Name:                   payload.Name,
		// Groups have no custom_attributes equivalent; raw_attributes is the
		// only attribute payload WorkOS sends for directory groups.
		Attributes:        attributes,
		WorkosCreatedAt:   conv.ToPGTimestamptz(conv.Default(payload.CreatedAt, event.CreatedAt)),
		WorkosUpdatedAt:   conv.ToPGTimestamptz(conv.Default(payload.UpdatedAt, event.CreatedAt)),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.WarnContext(ctx, "skipping directory group write with conflicting tenant", attr.SlogWorkOSDirectoryGroupID(payload.ID))
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "upsert directory group")
	}

	return nil
}

func upsertDirectoryUser(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, payload workosDirectoryUserEventPayload) error {
	org, err := organizationsrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get organization by WorkOS ID")
	}

	existing, err := directoryrepo.New(dbtx).GetDirectoryUserSyncStateByWorkOSID(ctx, payload.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "get directory user sync state")
	}
	if err == nil {
		if existing.OrganizationID != org.ID {
			logger.WarnContext(ctx, "skipping directory user event with conflicting tenant", attr.SlogWorkOSDirectoryUserID(payload.ID))
			return nil
		}
		var rowUpdatedAt *time.Time
		if existing.WorkosUpdatedAt.Valid {
			rowUpdatedAt = &existing.WorkosUpdatedAt.Time
		}
		if !ShouldProcessEvent(conv.FromPGText[string](existing.WorkosLastEventID), rowUpdatedAt, event.ID, conv.Default(payload.UpdatedAt, event.CreatedAt)) {
			return nil
		}
	}

	var userID pgtype.Text
	email := conv.NormalizeEmail(payload.Email)
	if email != "" {
		user, err := usersrepo.New(dbtx).GetUserByEmail(ctx, email)
		switch {
		case err == nil:
			userID = conv.ToPGText(user.ID)
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return oops.E(oops.CodeUnexpected, err, "get user by directory email")
		}
	}

	attributes := payload.CustomAttributes
	if len(attributes) == 0 || string(attributes) == "null" {
		attributes = []byte("{}")
	}
	if _, err := directoryrepo.New(dbtx).UpsertDirectoryUser(ctx, directoryrepo.UpsertDirectoryUserParams{
		OrganizationID:        org.ID,
		UserID:                userID,
		WorkosDirectoryUserID: payload.ID,
		DirectoryID:           conv.ToPGTextEmpty(payload.DirectoryID),
		Email:                 conv.ToPGText(email),
		FirstName:             conv.ToPGTextEmpty(strings.TrimSpace(payload.FirstName)),
		LastName:              conv.ToPGTextEmpty(strings.TrimSpace(payload.LastName)),
		Attributes:            attributes,
		// Only an explicitly active state may resurrect a soft-deleted row.
		// This keeps legitimate re-provisioning working while preventing
		// stateless upserts from restoring a deactivated directory user.
		RestoreDeleted:    payload.State == string(directorysync.Active),
		WorkosCreatedAt:   conv.ToPGTimestamptz(conv.Default(payload.CreatedAt, event.CreatedAt)),
		WorkosUpdatedAt:   conv.ToPGTimestamptz(conv.Default(payload.UpdatedAt, event.CreatedAt)),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			logger.WarnContext(ctx, "skipping directory user write with conflicting tenant", attr.SlogWorkOSDirectoryUserID(payload.ID))
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "upsert directory user")
	}
	return nil
}

// deactivateDirectoryUser handles a dsync.user.{created,updated} event whose
// state is not active. It soft-deletes the directory user row and, when the
// directory user maps to a Speakeasy user with a live organization relationship,
// deprovisions that user's access, mirroring what an
// organization_membership.deleted event does.
func deactivateDirectoryUser(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event, payload workosDirectoryUserEventPayload) (postCommitEffects, error) {
	var none postCommitEffects

	org, err := organizationsrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	if err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "get organization by WorkOS ID")
	}

	eventUpdatedAt := conv.Default(payload.UpdatedAt, event.CreatedAt)

	existing, err := directoryrepo.New(dbtx).GetDirectoryUserSyncStateByWorkOSID(ctx, payload.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, oops.E(oops.CodeUnexpected, err, "get directory user sync state")
	}
	if err == nil {
		if existing.OrganizationID != org.ID {
			logger.WarnContext(ctx, "skipping directory user deactivation with conflicting tenant", attr.SlogWorkOSDirectoryUserID(payload.ID))
			return none, nil
		}
		var rowUpdatedAt *time.Time
		if existing.WorkosUpdatedAt.Valid {
			rowUpdatedAt = &existing.WorkosUpdatedAt.Time
		}
		if !ShouldProcessEvent(conv.FromPGText[string](existing.WorkosLastEventID), rowUpdatedAt, event.ID, eventUpdatedAt) {
			return none, nil
		}
	}

	// Resolve the linked Speakeasy user before soft-deleting the directory row:
	// email is the canonical linkage (mirroring upsertDirectoryUser), with the
	// stored user_id as a fallback for directory users whose email changed.
	var gramUserID string
	if email := conv.NormalizeEmail(payload.Email); email != "" {
		user, err := usersrepo.New(dbtx).GetUserByEmail(ctx, email)
		switch {
		case err == nil:
			gramUserID = user.ID
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return none, oops.E(oops.CodeUnexpected, err, "get user by directory email")
		}
	}
	if gramUserID == "" {
		directoryUser, err := directoryrepo.New(dbtx).GetDirectoryUserByWorkOSID(ctx, payload.ID)
		switch {
		case err == nil && directoryUser.UserID.Valid:
			gramUserID = directoryUser.UserID.String
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return none, oops.E(oops.CodeUnexpected, err, "get directory user by WorkOS ID")
		}
	}

	if _, err := directoryrepo.New(dbtx).DeleteDirectoryUserByWorkOSID(ctx, directoryrepo.DeleteDirectoryUserByWorkOSIDParams{
		OrganizationID:        org.ID,
		WorkosDeletedAt:       conv.ToPGTimestamptz(eventUpdatedAt),
		WorkosLastEventID:     conv.ToPGText(event.ID),
		WorkosDirectoryUserID: payload.ID,
		DirectoryID:           conv.ToPGTextEmpty(payload.DirectoryID),
	}); err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "deactivate directory user")
	}

	if gramUserID == "" {
		logger.WarnContext(ctx, "directory user deactivated but no linked Speakeasy user found",
			attr.SlogWorkOSDirectoryUserID(payload.ID),
		)
		return none, nil
	}

	if err := organizationsrepo.New(dbtx).LockOrganizationUserMembership(ctx, organizationsrepo.LockOrganizationUserMembershipParams{
		OrganizationID: org.ID,
		UserID:         gramUserID,
	}); err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "lock organization user membership for directory user")
	}

	// Unlike membership delete events, a directory deactivation never inserts
	// a relationship tombstone: without a live relationship row there is no
	// workos_membership_id to key it on, so absence means nothing to revoke.
	rel, err := organizationsrepo.New(dbtx).GetOrganizationRelationshipForUser(ctx, organizationsrepo.GetOrganizationRelationshipForUserParams{
		OrganizationID: org.ID,
		UserID:         conv.ToPGText(gramUserID),
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return none, nil
	case err != nil:
		return none, oops.E(oops.CodeUnexpected, err, "get organization relationship for directory user")
	}
	if rel.Deleted {
		return none, nil
	}

	var relUpdatedAt *time.Time
	if rel.WorkosUpdatedAt.Valid {
		relUpdatedAt = &rel.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(conv.FromPGText[string](rel.WorkosLastEventID), relUpdatedAt, event.ID, eventUpdatedAt) {
		return none, nil
	}

	effects, err := deprovisionOrganizationAccess(ctx, dbtx, deprovisionOrganizationAccessParams{
		organizationID:     org.ID,
		gramUserID:         gramUserID,
		workosUserID:       rel.WorkosUserID.String,
		workosMembershipID: rel.WorkosMembershipID.String,
		eventID:            event.ID,
		eventUpdatedAt:     eventUpdatedAt,
		ownerLossReason:    agentownership.OwnerReassignmentReasonOwnerInactive,
	})
	if err != nil {
		return none, oops.E(oops.CodeUnexpected, err, "deprovision organization access for directory user")
	}

	logger.InfoContext(ctx, "deprovisioned organization access for deactivated directory user",
		attr.SlogUserID(gramUserID),
		attr.SlogWorkOSDirectoryUserID(payload.ID),
	)
	return effects, nil
}

func deleteDirectoryGroup(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, payload workosDirectoryGroupEventPayload) error {
	org, err := organizationsrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get organization by WorkOS ID")
	}
	existing, err := directoryrepo.New(dbtx).GetDirectoryGroupSyncStateByWorkOSID(ctx, payload.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		logger.WarnContext(ctx, "skipping directory group deletion for unknown group",
			attr.SlogWorkOSDirectoryGroupID(payload.ID),
		)
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get directory group sync state")
	}
	if existing.OrganizationID != org.ID {
		logger.WarnContext(ctx, "skipping directory group deletion with conflicting tenant", attr.SlogWorkOSDirectoryGroupID(payload.ID))
		return nil
	}
	var rowUpdatedAt *time.Time
	if existing.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &existing.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(conv.FromPGText[string](existing.WorkosLastEventID), rowUpdatedAt, event.ID, conv.Default(payload.UpdatedAt, event.CreatedAt)) {
		return nil
	}

	_, err = directoryrepo.New(dbtx).DeleteDirectoryGroupByWorkOSID(ctx, directoryrepo.DeleteDirectoryGroupByWorkOSIDParams{
		OrganizationID:         org.ID,
		WorkosDeletedAt:        conv.ToPGTimestamptz(conv.Default(payload.UpdatedAt, event.CreatedAt)),
		WorkosLastEventID:      conv.ToPGText(event.ID),
		WorkosDirectoryGroupID: payload.ID,
		DirectoryID:            conv.ToPGTextEmpty(payload.DirectoryID),
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete directory group")
	}
	if _, err := directoryrepo.New(dbtx).CloseDirectoryUserGroupMembershipsForGroup(ctx, existing.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "close directory group memberships")
	}

	return nil
}

func openDirectoryGroupMembership(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event, payload workosDirectoryGroupMembershipEventPayload) error {
	// Lock the group before reading its memberships, so this event runs
	// strictly before or after a member reconcile of the same group.
	groupID, err := directoryrepo.New(dbtx).GetDirectoryGroupIDByWorkOSID(ctx, payload.Group.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		groupID, err = createDirectoryGroupFromMembership(ctx, logger, dbtx, event, payload.Group)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		logger.WarnContext(ctx, "skipping directory group membership for unknown group",
			attr.SlogWorkOSDirectoryGroupID(payload.Group.ID),
		)
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get directory group ID by WorkOS ID")
	}

	latest, err := directoryrepo.New(dbtx).GetLatestDirectoryUserGroupMembershipByWorkOSIDs(ctx, directoryrepo.GetLatestDirectoryUserGroupMembershipByWorkOSIDsParams{
		WorkosDirectoryUserID:  payload.User.ID,
		WorkosDirectoryGroupID: payload.Group.ID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "get latest directory group membership")
	}
	if err == nil && event.CreatedAt.Before(latest.WorkosCreatedAt.Time) {
		return nil
	}

	userID, err := directoryrepo.New(dbtx).GetDirectoryUserIDByWorkOSID(ctx, payload.User.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		logger.WarnContext(ctx, "skipping directory group membership for unknown user",
			attr.SlogWorkOSDirectoryUserID(payload.User.ID),
		)
		return nil
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "get directory user ID by WorkOS ID")
	}

	if _, err := directoryrepo.New(dbtx).OpenDirectoryUserGroupMembership(ctx, directoryrepo.OpenDirectoryUserGroupMembershipParams{
		DirectoryUserID:        userID,
		DirectoryGroupID:       groupID,
		WorkosDirectoryUserID:  payload.User.ID,
		WorkosDirectoryGroupID: payload.Group.ID,
		WorkosCreatedAt:        conv.ToPGTimestamptz(event.CreatedAt),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "open directory group membership")
	}
	return nil
}

// createDirectoryGroupFromMembership saves the group embedded in a membership
// event when no row for it exists at all. A group whose dsync.group.created
// event predates the organization's event cursor is otherwise never saved,
// and every membership event for it would be dropped. A group row that exists
// but is deleted is left alone, so a deletion is never undone here. It
// returns pgx.ErrNoRows when the group cannot be created.
func createDirectoryGroupFromMembership(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event, group workosDirectoryGroupEventPayload) (uuid.UUID, error) {
	_, err := directoryrepo.New(dbtx).GetDirectoryGroupSyncStateByWorkOSID(ctx, group.ID)
	switch {
	case err == nil:
		return uuid.Nil, pgx.ErrNoRows
	case !errors.Is(err, pgx.ErrNoRows):
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "get directory group sync state")
	}
	if group.OrganizationID == "" {
		return uuid.Nil, pgx.ErrNoRows
	}

	if err := upsertDirectoryGroup(ctx, logger, dbtx, event, group); err != nil {
		return uuid.Nil, err
	}
	if err := reviewDirectoryGroup(ctx, dbtx, group.OrganizationID, group.ID); err != nil {
		return uuid.Nil, err
	}

	groupID, err := directoryrepo.New(dbtx).GetDirectoryGroupIDByWorkOSID(ctx, group.ID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("get created directory group ID: %w", err)
	}
	return groupID, nil
}

func closeDirectoryGroupMembership(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, payload workosDirectoryGroupMembershipEventPayload) error {
	// Lock the group before reading its memberships, so a member reconcile
	// cannot open this membership between the read and the close. A group
	// with no live row has nothing to lock and nothing a reconcile could open.
	if _, err := directoryrepo.New(dbtx).GetDirectoryGroupIDByWorkOSID(ctx, payload.Group.ID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "lock directory group")
	}

	latest, err := directoryrepo.New(dbtx).GetLatestDirectoryUserGroupMembershipByWorkOSIDs(ctx, directoryrepo.GetLatestDirectoryUserGroupMembershipByWorkOSIDsParams{
		WorkosDirectoryUserID:  payload.User.ID,
		WorkosDirectoryGroupID: payload.Group.ID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeUnexpected, err, "get latest directory group membership")
	}
	if err == nil && event.CreatedAt.Before(latest.WorkosCreatedAt.Time) {
		return nil
	}

	rowsAffected, err := directoryrepo.New(dbtx).CloseDirectoryUserGroupMembershipByWorkOSIDs(ctx, directoryrepo.CloseDirectoryUserGroupMembershipByWorkOSIDsParams{
		WorkosCreatedAt:        conv.ToPGTimestamptz(event.CreatedAt),
		WorkosDirectoryUserID:  payload.User.ID,
		WorkosDirectoryGroupID: payload.Group.ID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "close directory group membership")
	}
	if rowsAffected == 0 {
		logger.WarnContext(ctx, "skipping directory group membership removal for unknown membership",
			attr.SlogWorkOSDirectoryUserID(payload.User.ID),
			attr.SlogWorkOSDirectoryGroupID(payload.Group.ID),
		)
	}
	return nil
}
