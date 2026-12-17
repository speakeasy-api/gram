// Package orgexecution coordinates atomic organization execution suspension.
package orgexecution

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// SuspendTx cancels unaccepted queue work and retires trigger identities, retaining
// their data. Callers must hold the canonical organization metadata UPDATE lock
// and commit the access change in this transaction. Only changed triggers are audited,
// with the initiating actor, making retries safe. Restoration never reverses this.
func SuspendTx(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, organizationID string, actor urn.Principal, actorDisplayName *string) error {
	queries := repo.New(tx)
	if err := queries.CancelOrganizationAssistantEvents(ctx, organizationID); err != nil {
		return fmt.Errorf("cancel suspended organization assistant events: %w", err)
	}
	changed, err := queries.SuspendOrganizationTriggers(ctx, organizationID)
	if err != nil {
		return fmt.Errorf("suspend organization triggers: %w", err)
	}
	for _, trigger := range changed {
		var config map[string]any
		if err := json.Unmarshal(trigger.ConfigJson, &config); err != nil {
			return fmt.Errorf("decode suspended trigger config: %w", err)
		}
		before := types.TriggerInstance{
			ID: trigger.ID.String(), ProjectID: trigger.ProjectID.String(),
			DefinitionSlug: trigger.DefinitionSlug, Name: trigger.Name,
			EnvironmentID: conv.FromNullableUUID(trigger.EnvironmentID), AuthClientID: conv.FromNullableUUID(trigger.AuthClientID),
			TargetKind: trigger.TargetKind, TargetRef: trigger.TargetRef, TargetDisplay: trigger.TargetDisplay,
			Config: config, Status: trigger.Status, WebhookURL: nil,
			CreatedAt: trigger.CreatedAt.Time.Format(time.RFC3339), UpdatedAt: trigger.UpdatedAt.Time.Format(time.RFC3339),
		}
		after := before
		after.Status = "suspended"
		after.UpdatedAt = trigger.SuspendedAt.Time.Format(time.RFC3339)
		if err := auditLogger.LogTriggerInstanceUpdate(ctx, tx, audit.LogTriggerInstanceUpdateEvent{
			OrganizationID: organizationID, ProjectID: trigger.ProjectID,
			Actor: actor, ActorDisplayName: actorDisplayName, ActorSlug: nil,
			TriggerInstanceURN: urn.NewTriggerInstance(trigger.ID), Name: trigger.Name, DefinitionSlug: trigger.DefinitionSlug,
			TriggerInstanceSnapshotBefore: &before, TriggerInstanceSnapshotAfter: &after,
		}); err != nil {
			return fmt.Errorf("audit suspended trigger: %w", err)
		}
	}
	return nil
}
