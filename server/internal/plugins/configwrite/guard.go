package configwrite

import (
	"context"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

// Require protects a package mutation and its publication
// request. A support session may edit a disconnected project, but the write
// must commit before an initial publisher can take its package snapshot.
func Require(ctx context.Context, tx pgx.Tx, organizationID string, projectID uuid.UUID) error {
	refusal := Refusal(ctx)
	if refusal == nil {
		return nil
	}
	q := repo.New(tx)
	if err := q.LockPluginRepositoryBinding(ctx, projectID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock plugin repository binding")
	}
	allowed, err := Allowed(ctx, q, organizationID, projectID)
	if err != nil {
		return err
	}
	if !allowed {
		return refusal
	}
	return nil
}

// AllowOptional skips package writes rather than waiting with other resource
// locks held or blocking reads behind an in-progress publish.
func AllowOptional(ctx context.Context, tx pgx.Tx, organizationID string, projectID uuid.UUID) (bool, error) {
	if Refusal(ctx) == nil {
		return true, nil
	}
	q := repo.New(tx)
	locked, err := q.TryLockPluginRepositoryBinding(ctx, projectID)
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "try lock plugin repository binding")
	}
	if !locked {
		return false, nil
	}
	return Allowed(ctx, q, organizationID, projectID)
}

func Refusal(ctx context.Context) error {
	return authz.RefuseImpersonatedSession(ctx, "plugin configuration changes for a connected marketplace")
}

// Allowed reports marketplace eligibility, independent of plugin RBAC or
// whether the repository is ready to publish. Writers must also take the lock.
func Allowed(ctx context.Context, q *repo.Queries, organizationID string, projectID uuid.UUID) (bool, error) {
	if Refusal(ctx) == nil {
		return true, nil
	}
	connected, err := q.ProjectHasMarketplaceConnection(ctx, repo.ProjectHasMarketplaceConnectionParams{
		ProjectID: projectID, OrganizationID: organizationID,
	})
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "check project marketplace connection")
	}
	return !connected, nil
}
