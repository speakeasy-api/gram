package orglifecycle

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ApplySourceChangeTx must share the source writer's transaction. It locks the
// canonical metadata row, fences prior evidence/work, and never moves actual
// recovery deadlines. Invoke only for an accepted source change, not previews.
func ApplySourceChangeTx(ctx context.Context, tx pgx.Tx, organizationID, source string, actor urn.Principal, logger *audit.Logger) error {
	identity, err := repo.New(tx).LockOrganizationAccess(ctx, organizationID)
	if err != nil {
		return fmt.Errorf("lock lifecycle source: %w", err)
	}
	before, err := GetTx(ctx, tx, organizationID)
	if err != nil {
		return err
	}
	if source != "account_type" && source != "workos_deleted" && source != "membership_cap" && source != "workos_relinked" {
		return fmt.Errorf("unknown lifecycle source: %w", ErrConflict)
	}
	if (source == "account_type" || source == "workos_relinked") && (before.State == "purge_in_progress" || before.State == "purged") {
		return ErrConflict
	}
	if source == "workos_relinked" && !before.SuspensionCauses["workos_deleted"] {
		return nil
	}
	if source != "account_type" && before.SuspensionCauses[source] && !before.Eligible {
		return nil
	}
	after := before
	after.SuspensionCauses = make(map[string]bool, len(before.SuspensionCauses)+1)
	maps.Copy(after.SuspensionCauses, before.SuspensionCauses)
	if source == "workos_relinked" {
		delete(after.SuspensionCauses, "workos_deleted")
	} else if source != "account_type" {
		after.SuspensionCauses[source] = true
	}
	after.Generation++
	after.Eligible = false
	after.Reason = source
	after.OperationID = uuid.NewString()
	if after.State == "warning_pending" {
		after.EndEpisode()
	}
	encoded, err := json.Marshal(after)
	if err != nil {
		return fmt.Errorf("encode lifecycle source: %w", err)
	}
	if _, err := repo.New(tx).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: organizationID, Generation: after.Generation, State: encoded, ExpectedGeneration: before.Generation}); err != nil {
		return fmt.Errorf("save lifecycle source: %w", err)
	}
	if err := logger.LogOrganizationLifecycleChanged(ctx, tx, audit.LogOrganizationLifecycleEvent{OrganizationID: organizationID, Actor: actor, ActorDisplayName: nil, ActorSlug: nil, OrganizationName: identity.Name, OrganizationSlug: identity.Slug, Reason: source, OperationID: after.OperationID, OrganizationSnapshotBefore: Snapshot(before), OrganizationSnapshotAfter: Snapshot(after)}); err != nil {
		return fmt.Errorf("audit lifecycle source: %w", err)
	}
	return nil
}

// BeginSourceTx accepts a pool or caller transaction; pgx transactions create
// a savepoint so source failure rolls back all changes without partial commits.
func BeginSourceTx(ctx context.Context, db any) (pgx.Tx, error) {
	beginner, ok := db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		return nil, fmt.Errorf("organization source requires a transactional database: %w", ErrConflict)
	}
	tx, err := beginner.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin organization source transaction: %w", err)
	}
	return tx, nil
}

// PrepareAccountTypeChangeTx locks before a source writer touches account data.
// Unchanged tiers do not invalidate a generation merely because of a retry.
func PrepareAccountTypeChangeTx(ctx context.Context, tx pgx.Tx, organizationID, target string) error {
	current, err := repo.New(tx).LockOrganizationAccess(ctx, organizationID)
	if err != nil {
		return fmt.Errorf("lock account type lifecycle source: %w", err)
	}
	if current.GramAccountType == target {
		return nil
	}
	return ApplySourceChangeTx(ctx, tx, organizationID, "account_type", urn.NewSystemPrincipal("organization-source"), audit.NewLogger())
}

// LockMetadataTx acquires the shared source/lifecycle arbitration lock before
// dependent membership or execution rows are written in the caller transaction.
func LockMetadataTx(ctx context.Context, tx pgx.Tx, organizationID string) error {
	if _, err := repo.New(tx).LockOrganizationAccess(ctx, organizationID); err != nil {
		return fmt.Errorf("lock lifecycle metadata: %w", err)
	}
	return nil
}
