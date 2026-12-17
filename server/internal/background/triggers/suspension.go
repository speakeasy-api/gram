package triggers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// SuspendOrganization removes remote resources for terminal organization-owned
// trigger identities. Disable writers must commit terminal suspension atomically
// with the organization access fence and its audit event before calling cleanup.
// Successful cleanup is checkpointed per identity so bounded handler retries do
// not restart from the beginning. Failed identities remain pending. Suspended
// and deleted IDs cannot reactivate; intentional replacements have fresh IDs.
// Errors must be durably retried by the caller; cleanup is not an admission fence.
// Receipts checkpoint event retries, not permanent remote absence. The periodic
// reconciler verifies completed identities too, recovering late remote creates.
func (a *App) SuspendOrganization(ctx context.Context, organizationID string) error {
	_, err := a.suspendOrganizationAfter(ctx, organizationID, uuid.Nil, false)
	return err
}

// suspendOrganizationAfter returns the last attempted actual ID when its budget
// expires, or Nil after reaching the end. Failed attempts advance the cursor but
// remain pending in SQL, so the next complete scan revisits them.
func (a *App) suspendOrganizationAfter(ctx context.Context, organizationID string, afterID uuid.UUID, verifyCompleted bool) (uuid.UUID, error) {
	if strings.TrimSpace(organizationID) == "" {
		return afterID, fmt.Errorf("%w: organization ID is required", ErrBadRequest)
	}
	var cleanupErrors []error
	for {
		var instances []triggerrepo.ListOrganizationTriggerSchedulesRow
		var err error
		if verifyCompleted {
			instances, err = a.repo.ListOrganizationTriggerSchedules(ctx, triggerrepo.ListOrganizationTriggerSchedulesParams{
				OrganizationID: organizationID,
				AfterID:        afterID,
			})
		} else {
			pending, listErr := a.repo.ListPendingOrganizationTriggerSchedules(ctx, triggerrepo.ListPendingOrganizationTriggerSchedulesParams{
				OrganizationID: organizationID,
				AfterID:        afterID,
			})
			err = listErr
			for _, instance := range pending {
				instances = append(instances, triggerrepo.ListOrganizationTriggerSchedulesRow(instance))
			}
		}
		if err != nil {
			return afterID, errors.Join(append(cleanupErrors, fmt.Errorf("list organization trigger schedules: %w", err))...)
		}
		if len(instances) == 0 {
			return uuid.Nil, errors.Join(cleanupErrors...)
		}
		for _, instance := range instances {
			if err := ctx.Err(); err != nil {
				return afterID, errors.Join(append(cleanupErrors, err)...)
			}
			// Remember every attempted ID, including failures. The independent
			// reconciler retains this continuation across bounded sweeps.
			afterID = instance.ID
			attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			var err error
			switch instance.DefinitionSlug {
			case DefinitionSlugCron:
				err = DeleteTriggerCronWorkflowSchedule(attemptCtx, a.temporalEnv, instance.ID)
			case DefinitionSlugWake:
				err = CancelTriggerWakeWorkflow(attemptCtx, a.temporalEnv, instance.ID)
			}
			cancel()
			if err == nil {
				err = a.repo.CompleteTriggerSuspensionCleanup(ctx, triggerrepo.CompleteTriggerSuspensionCleanupParams{
					ID:             instance.ID,
					ProjectID:      instance.ProjectID,
					OrganizationID: organizationID,
				})
			}
			if err != nil {
				cleanupErrors = append(cleanupErrors, fmt.Errorf("suspend trigger %s: %w", instance.ID, err))
			}
		}
	}
}
