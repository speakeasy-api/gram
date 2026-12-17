package assistants

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
)

var errOrganizationExecutionDisabled = errors.New("organization is unavailable for assistant execution")

// lockOrganizationExecutionTx shares the canonical metadata lock used by
// admin.LockOrganizationAccessTx. Acquire it before assistant advisory/row locks
// and keep it until the enqueue/claim transaction commits or the runtime has
// acknowledged the actual turn request. A preflight read alone is not a fence.
func lockOrganizationExecutionTx(ctx context.Context, tx pgx.Tx, projectID uuid.UUID) error {
	disabledAt, err := assistantrepo.New(tx).LockOrganizationExecutionAdmission(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && disabledAt.Valid) {
		return errOrganizationExecutionDisabled
	}
	if err != nil {
		return fmt.Errorf("lock organization execution admission: %w", err)
	}
	return nil
}

// admitExecutionSubmission serializes control-plane submission with disablement.
// Runtime acknowledgement means accepted, not necessarily executing: work already
// accepted by a runtime may start or finish after inactivity disablement. This
// guard does not cancel remote work or fence the runtime's queued-to-running step.
// Cleanup uses a fresh bounded context so cancellation cannot strand the lock.
func (s *ServiceCore) admitExecutionSubmission(projectID uuid.UUID, event *assistantThreadEventRecord, timeout time.Duration) func(context.Context, func(context.Context) error) error {
	return func(ctx context.Context, submit func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin execution admission: %w", err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = tx.Rollback(cleanup)
		}()
		if err := lockOrganizationExecutionTx(ctx, tx, projectID); err != nil {
			return err
		}
		// A worker may have prepared a turn before disablement and resume after
		// restoration. Suspension terminalizes its event; enabled access alone
		// must never grant that stale claim fresh execution authority.
		if event != nil {
			current, err := assistantrepo.New(tx).IsAssistantExecutionClaimCurrent(ctx, assistantrepo.IsAssistantExecutionClaimCurrentParams{
				EventID: event.ID, ProjectID: projectID, AssistantID: event.AssistantID, Attempts: int64(event.Attempts),
			})
			if err != nil {
				return fmt.Errorf("validate execution event claim: %w", err)
			}
			if !current {
				return errRuntimeAuthorityRetired
			}
		}
		return submit(ctx)
	}
}

// Both protocols acknowledge submission separately from execution: Kit via
// session/prompt and the legacy runner via ThreadTurnResponse after enqueue.
// Bound lock acquisition and that acknowledgement, never an entire turn.
// A timeout does not prove a remotely buffered request was not accepted.
const executionAdmissionTimeout = 30 * time.Second
