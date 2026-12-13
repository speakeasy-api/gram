package lifecycle

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// ReleaseActor is who an issuer release is audited under.
type ReleaseActor struct {
	// Principal is the user, agent or system the deletion is recorded for.
	Principal urn.Principal

	// DisplayName is the principal's display name, when it has one.
	DisplayName *string
}

// ReleaseUnownedIssuer deletes the project inbound session issuer issuerID once
// the caller's deletion leaves no live MCP server or gateway using it. It
// retires that issuer's sessions, consents, attachments and orphaned grants by
// provenance, leaving compatibility parents intact. It returns the grants'
// credentials for [remotesessions.UpstreamRevoker.RevokeAllDetached] once the
// transaction commits. An issuer that is missing, organization-level or still
// owned is left alone. Call it after the owner is soft-deleted. Unexpected
// failures are logged with the issuer and the step that failed, since callers
// pass them through unlogged.
func ReleaseUnownedIssuer(ctx context.Context, tx pgx.Tx, logger *slog.Logger, revoker *remotesessions.UpstreamRevoker, auditLogger *audit.Logger, actor ReleaseActor, organizationID string, projectID, issuerID uuid.UUID) ([]remotesessions.RevokedCredentials, error) {
	unexpected := func(err error, step string) error {
		return oops.E(oops.CodeUnexpected, err, "%s", step).LogError(ctx, logger,
			attr.SlogUserSessionIssuerID(issuerID.String()),
			attr.SlogProjectID(projectID.String()),
			attr.SlogOrganizationID(organizationID),
		)
	}

	q := repo.New(tx)
	if err := q.LockUserSessionIssuerForOwnerBinding(ctx, issuerID); err != nil {
		return nil, unexpected(err, "lock MCP sign-in for owner binding")
	}
	// Lock the issuer row before the ownership check. A concurrent gateway
	// attach holds this same row lock while writing its reference, so the
	// statements below see any newly committed owner. A missing issuer must not
	// block the deletion, so ErrNoRows skips the cascade entirely.
	_, lockErr := q.LockUserSessionIssuer(ctx, repo.LockUserSessionIssuerParams{ID: issuerID, ProjectID: projectID})
	if errors.Is(lockErr, pgx.ErrNoRows) {
		return nil, nil
	}
	if lockErr != nil {
		return nil, unexpected(lockErr, "lock MCP sign-in")
	}
	owned, err := q.UserSessionIssuerHasActiveOwner(ctx, repo.UserSessionIssuerHasActiveOwnerParams{
		ProjectID:           projectID,
		UserSessionIssuerID: issuerID,
	})
	if err != nil {
		return nil, unexpected(err, "check MCP sign-in ownership")
	}
	if owned {
		return nil, nil
	}
	if err := GuardEMABindings(ctx, tx, organizationID, projectID, issuerID); err != nil {
		return nil, err
	}
	deleted, err := q.DeleteUserSessionIssuer(ctx, repo.DeleteUserSessionIssuerParams{ID: issuerID, ProjectID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, unexpected(err, "delete MCP sign-in")
	}
	creds, err := revoker.RetireDeletedUserSessionIssuer(ctx, tx, deleted.ID, projectID, organizationID)
	if err != nil {
		return nil, unexpected(err, "retire grants for deleted MCP sign-in")
	}
	if _, err := q.SoftDeleteUserSessionsByIssuerID(ctx, deleted.ID); err != nil {
		return nil, unexpected(err, "delete MCP sessions")
	}
	if _, err := q.SoftDeleteUserSessionConsentsByIssuerID(ctx, deleted.ID); err != nil {
		return nil, unexpected(err, "delete MCP sign-in consents")
	}
	if err := auditLogger.LogUserSessionIssuerDelete(ctx, tx, audit.LogUserSessionIssuerDeleteEvent{
		OrganizationID:       organizationID,
		ProjectID:            projectID,
		Actor:                actor.Principal,
		ActorDisplayName:     actor.DisplayName,
		ActorSlug:            nil,
		UserSessionIssuerURN: urn.NewUserSessionIssuer(deleted.ID),
		Slug:                 deleted.Slug,
	}); err != nil {
		return nil, unexpected(err, "log MCP sign-in deletion")
	}
	return creds, nil
}
