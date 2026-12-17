package repo

import (
	"context"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type RestoreOrganizationFromTrialParams = RestoreOrganizationFromTrialSourceParams
type RestoreOrganizationFromTrialRow = RestoreOrganizationFromTrialSourceRow

func (q *Queries) RestoreOrganizationFromTrial(ctx context.Context, arg RestoreOrganizationFromTrialParams) (RestoreOrganizationFromTrialRow, error) {
	tx, err := orglifecycle.BeginSourceTx(ctx, q.db)
	if err != nil {
		return RestoreOrganizationFromTrialRow{}, fmt.Errorf("prepare lifecycle source: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Callers reach this writer only after accepting a trial start, re-arm, or
	// first conversion. Those facts change even when the tier is unchanged.
	if err := orglifecycle.ApplySourceChangeTx(ctx, tx, arg.OrganizationID, "account_type", urn.NewSystemPrincipal("organization-source"), audit.NewLogger()); err != nil {
		return RestoreOrganizationFromTrialRow{}, fmt.Errorf("prepare lifecycle source: %w", err)
	}
	result, err := q.WithTx(tx).RestoreOrganizationFromTrialSource(ctx, arg)
	if err != nil {
		return RestoreOrganizationFromTrialRow{}, fmt.Errorf("restore trial account type source: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return RestoreOrganizationFromTrialRow{}, fmt.Errorf("commit trial account type source: %w", err)
	}
	return result, nil
}

type DemoteOrganizationToFreeRow = DemoteOrganizationToFreeSourceRow

func (q *Queries) DemoteOrganizationToFree(ctx context.Context, organizationID string) (DemoteOrganizationToFreeRow, error) {
	tx, err := orglifecycle.BeginSourceTx(ctx, q.db)
	if err != nil {
		return DemoteOrganizationToFreeRow{}, fmt.Errorf("prepare lifecycle source: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := orglifecycle.PrepareAccountTypeChangeTx(ctx, tx, organizationID, "free"); err != nil {
		return DemoteOrganizationToFreeRow{}, fmt.Errorf("prepare lifecycle source: %w", err)
	}
	result, err := q.WithTx(tx).DemoteOrganizationToFreeSource(ctx, organizationID)
	if err != nil {
		return DemoteOrganizationToFreeRow{}, fmt.Errorf("demote trial account type source: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return DemoteOrganizationToFreeRow{}, fmt.Errorf("commit trial demotion source: %w", err)
	}
	return result, nil
}
