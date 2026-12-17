package triggers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

const triggerAdmissionTimeout = 30 * time.Second

// Lock organization metadata before target/assistant locks. Disablement takes
// this same row FOR UPDATE, so creation either commits before suspension or
// observes disabled access. Authentication performed before this transaction
// cannot substitute for admission here.
func lockTriggerOrganizationTx(ctx context.Context, tx pgx.Tx, organizationID string, projectID uuid.UUID) error {
	disabledAt, err := assistantrepo.New(tx).LockOrganizationExecutionAdmission(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && disabledAt.Valid) {
		return fmt.Errorf("%w: organization is unavailable for trigger execution", ErrBadRequest)
	}
	if err != nil {
		return fmt.Errorf("lock trigger organization: %w", err)
	}
	if _, err := projectsrepo.New(tx).GetProjectByIDAndOrganizationID(ctx, projectsrepo.GetProjectByIDAndOrganizationIDParams{ID: projectID, OrganizationID: organizationID}); err != nil {
		return fmt.Errorf("%w: trigger project is unavailable in organization: %w", ErrBadRequest, err)
	}
	return nil
}

func rollbackTriggerAdmission(ctx context.Context, tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

// Keep the metadata lock through submission acknowledgement, never through the
// workflow's execution. Re-read the row after acquiring the lock: a postcommit
// caller can have been delayed until after suspension, cleanup and restoration.
// Remote acceptance after a timeout remains possible; terminal identities keep
// such requests isolated from resources recreated after restoration.
func (a *App) admitTriggerSchedule(ctx context.Context, instance triggerrepo.TriggerInstance, submit func(context.Context, triggerrepo.TriggerInstance) error) error {
	ctx, cancel := context.WithTimeout(ctx, triggerAdmissionTimeout)
	defer cancel()
	tx, err := a.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin trigger schedule admission: %w", err)
	}
	defer rollbackTriggerAdmission(ctx, tx)
	if err := lockTriggerOrganizationTx(ctx, tx, instance.OrganizationID, instance.ProjectID); err != nil {
		return err
	}
	current, err := triggerrepo.New(tx).GetTriggerInstanceByIDForUpdate(ctx, triggerrepo.GetTriggerInstanceByIDForUpdateParams{ID: instance.ID, ProjectID: instance.ProjectID})
	if err != nil {
		return fmt.Errorf("read trigger schedule authority: %w", err)
	}
	if current.Status == StatusSuspended || current.OrganizationID != instance.OrganizationID {
		return fmt.Errorf("%w: suspended triggers must be recreated", ErrBadRequest)
	}
	return submit(ctx, current)
}
