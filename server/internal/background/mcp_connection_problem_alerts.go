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

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	mcpConnectionProblemAlertsScheduleID = "v1:mcp-connection-problem-alerts-schedule"
	mcpConnectionProblemAlertsWorkflowID = mcpConnectionProblemAlertsScheduleID + "/scheduled"

	// The run starts a few minutes past the hour. Runs never overlap: one still running
	// skips the next, and every run reads what is listed when it runs, so a skipped or
	// late run loses nothing the next one does not log.
	mcpConnectionProblemAlertsInterval      = time.Hour
	mcpConnectionProblemAlertsOffset        = 5 * time.Minute
	mcpConnectionProblemAlertsCatchupWindow = 20 * time.Minute

	// The run reads every project within problemalerts.Budget; started reads then finish.
	mcpConnectionProblemAlertsActivityTimeout     = problemalerts.Budget + 5*time.Minute
	mcpConnectionProblemAlertsHeartbeatTimeout    = 2 * time.Minute
	mcpConnectionProblemAlertsActivityMaxAttempts = 2
	mcpConnectionProblemAlertsRunTimeout          = mcpConnectionProblemAlertsActivityMaxAttempts*mcpConnectionProblemAlertsActivityTimeout + 5*time.Minute
)

// MCPConnectionProblemAlertsWorkflow logs every listed suspected connection problem, for
// staff alerting. A retried activity logs the same problems again, which alerts nothing new.
//
// Temporal actions/month ≈ 720 starts + 720 activities ≈ 1,440 per namespace (prod and
// dev), plus rare retries. Fixed: one fleet-wide hourly schedule; projects are read inside
// the one activity.
func MCPConnectionProblemAlertsWorkflow(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: mcpConnectionProblemAlertsActivityTimeout,
		HeartbeatTimeout:    mcpConnectionProblemAlertsHeartbeatTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    mcpConnectionProblemAlertsActivityMaxAttempts,
			InitialInterval:    30 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    time.Minute,
		},
	})

	var a *Activities
	if err := workflow.ExecuteActivity(ctx, a.ReportMCPConnectionProblems).Get(ctx, nil); err != nil {
		return fmt.Errorf("report suspected connection problems: %w", err)
	}
	return nil
}

func mcpConnectionProblemAlertsScheduleOptions(taskQueue string) client.ScheduleOptions {
	return client.ScheduleOptions{
		CatchupWindow: mcpConnectionProblemAlertsCatchupWindow,
		ID:            mcpConnectionProblemAlertsScheduleID,
		Overlap:       enums.SCHEDULE_OVERLAP_POLICY_SKIP,
		Spec: client.ScheduleSpec{
			Intervals: []client.ScheduleIntervalSpec{{Every: mcpConnectionProblemAlertsInterval, Offset: mcpConnectionProblemAlertsOffset}},
		},
		Action: &client.ScheduleWorkflowAction{
			ID:                 mcpConnectionProblemAlertsWorkflowID,
			Workflow:           MCPConnectionProblemAlertsWorkflow,
			TaskQueue:          taskQueue,
			WorkflowRunTimeout: mcpConnectionProblemAlertsRunTimeout,
		},
	}
}

// AddMCPConnectionProblemAlertsSchedule installs the hourly schedule, or brings an existing one up to date.
func AddMCPConnectionProblemAlertsSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	sc := temporalEnv.Client().ScheduleClient()
	options := mcpConnectionProblemAlertsScheduleOptions(string(temporalEnv.Queue()))

	_, err := sc.Create(ctx, options)
	switch {
	case errors.Is(err, temporal.ErrScheduleAlreadyRunning):
		if err := sc.GetHandle(ctx, mcpConnectionProblemAlertsScheduleID).Update(ctx, client.ScheduleUpdateOptions{
			DoUpdate: func(input client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
				input.Description.Schedule.Spec = &options.Spec
				input.Description.Schedule.Action = options.Action
				setScheduleCatchup(&input.Description.Schedule, mcpConnectionProblemAlertsCatchupWindow)
				input.Description.Schedule.Policy.Overlap = enums.SCHEDULE_OVERLAP_POLICY_SKIP
				return &client.ScheduleUpdate{Schedule: &input.Description.Schedule, TypedSearchAttributes: nil}, nil
			},
		}); err != nil {
			return fmt.Errorf("update MCP connection problem alerts schedule: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("create MCP connection problem alerts schedule: %w", err)
	}
	return nil
}
