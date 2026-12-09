package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/keys"
	tenvironment "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	leakedAPIKeyEmailWorkflowIDPrefix = "v1:leaked-api-key-email" //nolint:gosec // G101: a workflow ID prefix, not a credential
	leakedAPIKeyEmailWorkflowTimeout  = 24 * time.Hour
	leakedAPIKeyEmailActivityTimeout  = 2 * time.Minute
)

// TemporalLeakedAPIKeyEmailScheduler starts one email workflow per revoked
// key. The workflow ID carries the key ID, so a repeated request for the same
// key never starts a second one unless the first failed.
type TemporalLeakedAPIKeyEmailScheduler struct {
	TemporalEnv *tenvironment.Environment
}

func (s *TemporalLeakedAPIKeyEmailScheduler) ScheduleLeakedAPIKeyEmail(ctx context.Context, input keys.LeakedAPIKeyEmail) error {
	if s == nil || s.TemporalEnv == nil {
		return errors.New("temporal environment is not configured")
	}
	_, err := s.TemporalEnv.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       fmt.Sprintf("%s:%s", leakedAPIKeyEmailWorkflowIDPrefix, input.KeyID),
		TaskQueue:                                string(s.TemporalEnv.Queue()),
		WorkflowIDReusePolicy:                    enums.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
		WorkflowRunTimeout:                       leakedAPIKeyEmailWorkflowTimeout,
	}, LeakedAPIKeyEmailWorkflow, input)
	if err != nil {
		if _, ok := errors.AsType[*serviceerror.WorkflowExecutionAlreadyStarted](err); ok {
			return nil
		}
		return fmt.Errorf("start leaked api key email workflow: %w", err)
	}
	return nil
}

// LeakedAPIKeyEmailWorkflow sends the leaked-key email, retrying with the
// billing email retry policy. Each send is idempotent per recipient.
func LeakedAPIKeyEmailWorkflow(ctx workflow.Context, input keys.LeakedAPIKeyEmail) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: leakedAPIKeyEmailActivityTimeout,
		RetryPolicy:         billingEmailRetryPolicy(),
	})
	var a *Activities
	if err := workflow.ExecuteActivity(ctx, a.SendLeakedAPIKeyEmail, input).Get(ctx, nil); err != nil {
		workflow.GetLogger(ctx).Error("leaked api key email delivery failed", "organization_id", input.OrganizationID, "key_id", input.KeyID, "error", err)
		return fmt.Errorf("send leaked api key email: %w", err)
	}
	return nil
}

func (a *Activities) SendLeakedAPIKeyEmail(ctx context.Context, input keys.LeakedAPIKeyEmail) error {
	if err := a.leakedAPIKeyEmails.Send(ctx, input); err != nil {
		return fmt.Errorf("send leaked api key email: %w", err)
	}
	return nil
}
