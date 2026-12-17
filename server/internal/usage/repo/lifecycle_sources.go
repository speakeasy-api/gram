package repo

import (
	"context"
	"fmt"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func (q *Queries) ActivatePaygOrganization(ctx context.Context, organizationID string) error {
	tx, err := orglifecycle.BeginSourceTx(ctx, q.db)
	if err != nil {
		return fmt.Errorf("prepare lifecycle source: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Activation callers establish subscription replay/no-op status before
	// invoking this writer; an existing PAYG tier is not itself a replay.
	if err := orglifecycle.ApplySourceChangeTx(ctx, tx, organizationID, "account_type", urn.NewSystemPrincipal("organization-source"), audit.NewLogger()); err != nil {
		return fmt.Errorf("prepare lifecycle source: %w", err)
	}
	if err := q.WithTx(tx).ActivatePaygOrganizationSource(ctx, organizationID); err != nil {
		return fmt.Errorf("activate PAYG lifecycle source: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit PAYG lifecycle source: %w", err)
	}
	return nil
}

func (q *Queries) DeactivatePaygOrganization(ctx context.Context, organizationID string) (int64, error) {
	tx, err := orglifecycle.BeginSourceTx(ctx, q.db)
	if err != nil {
		return 0, fmt.Errorf("prepare lifecycle source: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The raw predicate only changes PAYG. The metadata lock is acquired before
	// that predicate and retained while the resulting eligibility is invalidated.
	if _, err := adminrepo.New(tx).LockOrganizationAccess(ctx, organizationID); err != nil {
		return 0, fmt.Errorf("lock PAYG deactivation source: %w", err)
	}
	count, err := q.WithTx(tx).DeactivatePaygOrganizationSource(ctx, organizationID)
	if err != nil {
		return 0, fmt.Errorf("deactivate PAYG lifecycle source: %w", err)
	}
	if count > 0 {
		if err := orglifecycle.ApplySourceChangeTx(ctx, tx, organizationID, "account_type", urn.NewSystemPrincipal("organization-source"), audit.NewLogger()); err != nil {
			return 0, fmt.Errorf("prepare lifecycle source: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit PAYG deactivation source: %w", err)
	}
	return count, nil
}
