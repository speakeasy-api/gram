package background

import (
	"time"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

func TriggerCronWorkflow(ctx workflow.Context, input bgtriggers.ScheduleWorkflowInput) error {
	var a *Activities

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    3,
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
		},
	})

	var result activities.ProcessScheduledTriggerResult
	if err := workflow.ExecuteActivity(ctx, a.ProcessScheduledTrigger, activities.ProcessScheduledTriggerInput{
		TriggerInstanceID: input.TriggerInstanceID,
		FiredAt:           workflow.Now(ctx).UTC().Format(time.RFC3339Nano),
	}).Get(ctx, &result); err != nil {
		return err
	}

	if result.Task == nil {
		return nil
	}

	return workflow.ExecuteActivity(ctx, a.DispatchTrigger, activities.DispatchTriggerInput(result)).Get(ctx, nil)
}

func TriggerWakeWorkflow(ctx workflow.Context, input bgtriggers.ScheduleWorkflowInput) (wakeErr error) {
	var a *Activities

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    3,
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
		},
	})

	finalize := a.FinalizeFailedWake
	defer func() {
		if wakeErr == nil || ctx.Err() != nil {
			return
		}
		if workflow.GetVersion(ctx, "cancel-failed-wake", workflow.DefaultVersion, 1) == workflow.DefaultVersion {
			return
		}

		// Keep retrying cleanup until the database recovers so an outage
		// cannot strand an active wake. Never retry the wake itself here.
		cleanupCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			StartToCloseTimeout: 30 * time.Second,
			RetryPolicy: &temporal.RetryPolicy{
				InitialInterval:    time.Minute,
				BackoffCoefficient: 2,
				MaximumInterval:    time.Hour,
			},
		})
		if err := workflow.ExecuteActivity(cleanupCtx, finalize, activities.FinalizeWakeInput{
			TriggerInstanceID: input.TriggerInstanceID,
		}).Get(cleanupCtx, nil); err != nil {
			workflow.GetLogger(ctx).Error("Failed to finalize wake after workflow failure", "trigger_instance_id", input.TriggerInstanceID, "error", err)
		}
	}()

	var result activities.ProcessScheduledTriggerResult
	if err := workflow.ExecuteActivity(ctx, a.ProcessScheduledTrigger, activities.ProcessScheduledTriggerInput{
		TriggerInstanceID: input.TriggerInstanceID,
		FiredAt:           workflow.Now(ctx).UTC().Format(time.RFC3339Nano),
	}).Get(ctx, &result); err != nil {
		return err
	}

	if result.Task != nil {
		if err := workflow.ExecuteActivity(ctx, a.DispatchTrigger, activities.DispatchTriggerInput(result)).Get(ctx, nil); err != nil {
			return err
		}
	}

	// Processing and any required dispatch succeeded. If the status write
	// fails, retry it without redispatching or recording a cancellation.
	finalize = a.MarkTriggerFired
	return workflow.ExecuteActivity(ctx, finalize, activities.FinalizeWakeInput{
		TriggerInstanceID: input.TriggerInstanceID,
	}).Get(ctx, nil)
}

func TriggerDispatchWorkflow(ctx workflow.Context, input bgtriggers.TriggerDispatchWorkflowInput) error {
	var a *Activities

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 30 * time.Second,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    3,
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
		},
	})

	return workflow.ExecuteActivity(ctx, a.DispatchTrigger, activities.DispatchTriggerInput{
		Task: &input.Task,
	}).Get(ctx, nil)
}
