package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/deviceintegrations"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	deviceExpirySweepActivityTimeout = 30 * time.Minute
	deviceExpirySweepMaxAttempts     = 3
	deviceExpirySweepRunTimeout      = 2 * time.Hour
	deviceExpirySweepInterval        = 24 * time.Hour
)

// DeviceExpirySweepWorkflow removes devices that stopped reporting more than
// deviceintegrations.DeviceExpiryAge ago, across every organization, and
// records a device:expire audit entry for each. It is the only mechanism that
// expires devices; a day's delay against a 90-day age is immaterial.
//
// Temporal actions/month: about 60 per namespace (30 daily starts plus one
// activity each), at most about 120 with retries. Fixed: the activity loops
// over organizations itself rather than starting one per organization.
func DeviceExpirySweepWorkflow(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: deviceExpirySweepActivityTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    deviceExpirySweepMaxAttempts,
			InitialInterval:    time.Minute,
			BackoffCoefficient: 2,
		},
	})
	var a *Activities
	return workflow.ExecuteActivity(ctx, a.ExpireStaleDevices).Get(ctx, nil)
}

// ExpireStaleDevices removes every device past the expiry age. Each device
// commits on its own, so a retry only repeats what is still there.
func (a *Activities) ExpireStaleDevices(ctx context.Context) error {
	remover := deviceintegrations.NewRemover(a.logger, a.db, a.features, a.auditLogger)
	// Each removal is recorded as an audit entry, so the count adds nothing.
	if _, err := remover.ExpireStale(ctx); err != nil {
		return fmt.Errorf("expire stale devices: %w", err)
	}
	return nil
}

// AddDeviceExpirySweepSchedule registers the daily sweep. It belongs to the
// shared task queue only: preview databases are clones of dev's, and the
// sweep writes audit entries for what it removes.
func AddDeviceExpirySweepSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	id := fmt.Sprintf("v1:device-expiry-sweep:%s", temporalEnv.Queue())
	sc := temporalEnv.Client().ScheduleClient()
	options := client.ScheduleOptions{
		ID:            id,
		CatchupWindow: deviceExpirySweepInterval - time.Second,
		Overlap:       enums.SCHEDULE_OVERLAP_POLICY_SKIP,
		Spec:          client.ScheduleSpec{Intervals: []client.ScheduleIntervalSpec{{Every: deviceExpirySweepInterval}}},
		Action: &client.ScheduleWorkflowAction{
			ID:                 id + "/scheduled",
			Workflow:           DeviceExpirySweepWorkflow,
			TaskQueue:          string(temporalEnv.Queue()),
			WorkflowRunTimeout: deviceExpirySweepRunTimeout,
		},
	}
	_, err := sc.Create(ctx, options)
	if errors.Is(err, temporal.ErrScheduleAlreadyRunning) {
		// Bring an existing schedule's policy up to date without touching its
		// state, so an operator's pause and note survive a deploy.
		err = sc.GetHandle(ctx, id).Update(ctx, client.ScheduleUpdateOptions{
			DoUpdate: func(input client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
				schedule := input.Description.Schedule
				action, ok := schedule.Action.(*client.ScheduleWorkflowAction)
				if !ok || action.TaskQueue != string(temporalEnv.Queue()) {
					return nil, fmt.Errorf("device expiry sweep schedule is owned by another task queue")
				}
				if action.WorkflowRunTimeout == deviceExpirySweepRunTimeout &&
					schedule.Policy != nil && schedule.Policy.CatchupWindow == options.CatchupWindow {
					return nil, temporal.ErrSkipScheduleUpdate
				}
				action.WorkflowRunTimeout = deviceExpirySweepRunTimeout
				if schedule.Policy == nil {
					var policy client.SchedulePolicies
					schedule.Policy = &policy
				}
				schedule.Policy.CatchupWindow = options.CatchupWindow
				return &client.ScheduleUpdate{Schedule: &schedule, TypedSearchAttributes: nil}, nil
			},
		})
		if err != nil {
			return fmt.Errorf("update device expiry sweep schedule: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("create device expiry sweep schedule: %w", err)
	}
	return nil
}
