package repo

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Public source writers retain their signatures but now commit source metadata
// and lifecycle invalidation together. When called inside a transaction, Begin
// creates a savepoint; releasing it retains the locks until the outer commit.
func (q *Queries) beginLifecycleSource(ctx context.Context) (pgx.Tx, error) {
	tx, err := orglifecycle.BeginSourceTx(ctx, q.db)
	if err != nil {
		return nil, fmt.Errorf("begin organization source: %w", err)
	}
	return tx, nil
}

func applyLifecycleSource(ctx context.Context, tx pgx.Tx, id, source string) error {
	if err := orglifecycle.ApplySourceChangeTx(ctx, tx, id, source, urn.NewSystemPrincipal("organization-source"), audit.NewLogger()); err != nil {
		return fmt.Errorf("apply organization lifecycle source: %w", err)
	}
	return nil
}

type SetAccountTypeParams = SetAccountTypeSourceParams

func (q *Queries) SetAccountType(ctx context.Context, arg SetAccountTypeParams) error {
	tx, err := q.beginLifecycleSource(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := adminrepo.New(tx).LockOrganizationAccess(ctx, arg.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("lock account type source: %w", err)
	}
	current, err := q.WithTx(tx).GetOrganizationMetadata(ctx, arg.ID)
	if err != nil {
		return fmt.Errorf("read account type source: %w", err)
	}
	if current.GramAccountType != arg.GramAccountType {
		if err := applyLifecycleSource(ctx, tx, arg.ID, "account_type"); err != nil {
			return err
		}
	}
	if err := q.WithTx(tx).SetAccountTypeSource(ctx, arg); err != nil {
		return fmt.Errorf("set account type source: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit account type source: %w", err)
	}
	return nil
}

type SetAccountTypeIfUnchangedParams = SetAccountTypeIfUnchangedSourceParams

func (q *Queries) SetAccountTypeIfUnchanged(ctx context.Context, arg SetAccountTypeIfUnchangedParams) (OrganizationMetadatum, error) {
	tx, err := q.beginLifecycleSource(ctx)
	if err != nil {
		return OrganizationMetadatum{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := adminrepo.New(tx).LockOrganizationAccess(ctx, arg.ID); err != nil {
		return OrganizationMetadatum{}, fmt.Errorf("lock conditional account type source: %w", err)
	}
	current, err := q.WithTx(tx).GetOrganizationMetadata(ctx, arg.ID)
	if err != nil {
		return OrganizationMetadatum{}, fmt.Errorf("read conditional account type source: %w", err)
	}
	if current.GramAccountType != arg.PreviousAccountType || current.GramAccountType == "payg" || current.GramAccountType == "enterprise" {
		return OrganizationMetadatum{}, pgx.ErrNoRows
	}
	if current.GramAccountType != arg.GramAccountType {
		if err := applyLifecycleSource(ctx, tx, arg.ID, "account_type"); err != nil {
			return OrganizationMetadatum{}, err
		}
	}
	updated, err := q.WithTx(tx).SetAccountTypeIfUnchangedSource(ctx, arg)
	if err != nil {
		return OrganizationMetadatum{}, fmt.Errorf("set conditional account type source: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OrganizationMetadatum{}, fmt.Errorf("commit conditional account type source: %w", err)
	}
	return updated, nil
}

type DisableOrganizationByWorkosIDParams = DisableOrganizationByWorkosIDSourceParams

func (q *Queries) DisableOrganizationByWorkosID(ctx context.Context, arg DisableOrganizationByWorkosIDParams) (int64, error) {
	tx, err := q.beginLifecycleSource(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	local := q.WithTx(tx)
	initial, err := local.GetOrganizationByWorkosID(ctx, arg.WorkosID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("find WorkOS deletion source: %w", err)
	}
	if _, err := adminrepo.New(tx).LockOrganizationAccess(ctx, initial.ID); err != nil {
		return 0, fmt.Errorf("lock WorkOS deletion source: %w", err)
	}
	current, err := local.GetOrganizationByWorkosID(ctx, arg.WorkosID)
	if err != nil {
		return 0, fmt.Errorf("read locked WorkOS deletion source: %w", err)
	}
	if current.ID != initial.ID {
		return 0, orglifecycle.ErrConflict
	}
	if current.WorkosLastEventID.Valid && arg.WorkosLastEventID.Valid && current.WorkosLastEventID.String >= arg.WorkosLastEventID.String {
		return 0, nil
	}
	if err := applyLifecycleSource(ctx, tx, current.ID, "workos_deleted"); err != nil {
		return 0, err
	}
	count, err := local.DisableOrganizationByWorkosIDSource(ctx, arg)
	if err != nil {
		return 0, fmt.Errorf("disable WorkOS deletion source: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit WorkOS deletion source: %w", err)
	}
	return count, nil
}

type DisableOrganizationOverUserCapParams = DisableOrganizationOverUserCapSourceParams
type DisableOrganizationOverUserCapRow struct {
	DisableOrganizationOverUserCapSourceRow
	AccessChanged bool
}

func (q *Queries) DisableOrganizationOverUserCap(ctx context.Context, arg DisableOrganizationOverUserCapParams) (DisableOrganizationOverUserCapRow, error) {
	tx, err := q.beginLifecycleSource(ctx)
	if err != nil {
		return DisableOrganizationOverUserCapRow{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err := adminrepo.New(tx).LockOrganizationAccess(ctx, arg.OrganizationID)
	if err != nil {
		return DisableOrganizationOverUserCapRow{}, fmt.Errorf("lock cap suspension source: %w", err)
	}
	updated, err := q.WithTx(tx).DisableOrganizationOverUserCapSource(ctx, arg)
	if err != nil {
		return DisableOrganizationOverUserCapRow{}, fmt.Errorf("disable cap suspension source: %w", err)
	}
	if err := applyLifecycleSource(ctx, tx, arg.OrganizationID, "membership_cap"); err != nil {
		return DisableOrganizationOverUserCapRow{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DisableOrganizationOverUserCapRow{}, fmt.Errorf("commit cap suspension source: %w", err)
	}
	return DisableOrganizationOverUserCapRow{
		DisableOrganizationOverUserCapSourceRow: updated,
		AccessChanged:                           !before.DisabledAt.Valid,
	}, nil
}
