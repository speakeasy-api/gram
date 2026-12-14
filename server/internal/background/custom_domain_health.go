package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	customDomainHealthPageSize        int32 = 100
	customDomainHealthMaxPages              = 10
	customDomainHealthScheduleID            = "v1:custom-domain-health-schedule"
	customDomainHealthSweepWorkflowID       = customDomainHealthScheduleID + "/scheduled"
	customDomainHealthInterval              = 24 * time.Hour

	// Allow lateness up to one interval minus 1s; skip older missed ticks.
	customDomainHealthCatchupWindow = customDomainHealthInterval - time.Second

	customDomainHealthRunTimeout = 30 * time.Minute
	customDomainNotifyRunTimeout = 15 * time.Minute

	// customDomainLegacySweepChangeID marks the health sweep that reconciles
	// verified domains which still have legacy unhashed-name Ingresses.
	customDomainLegacySweepChangeID = "custom-domain-legacy-sweep"

	// customDomainLegacySweepTimeout covers one reconcile dispatch per affected
	// domain; each dispatch has its own 10 second bound.
	customDomainLegacySweepTimeout = 5 * time.Minute
)

type CustomDomainHealthCheckParams struct {
	CustomDomainID uuid.UUID
	OrganizationID string
}

type CustomDomainHealthSweepParams struct {
	AfterID   uuid.UUID
	CheckDate string
}

func scheduledCustomDomainHealthCheckWorkflowID(checkDate string, customDomainID uuid.UUID) string {
	return fmt.Sprintf("v1:custom-domain-health:%s:%s", checkDate, customDomainID.String())
}

func manualCustomDomainHealthCheckWorkflowID(customDomainID uuid.UUID) string {
	return fmt.Sprintf("v1:custom-domain-health:manual:%s:%s", customDomainID.String(), uuid.NewString())
}

func customDomainNotifyWorkflowID(customDomainID uuid.UUID, checkedAt time.Time) string {
	return fmt.Sprintf("v1:custom-domain-unhealthy-notify:%s:%d", customDomainID.String(), checkedAt.UnixMicro())
}

func (c *CustomDomainRegistrationClient) ExecuteCustomDomainHealthCheck(ctx context.Context, organizationID string, customDomainID uuid.UUID) (client.WorkflowRun, error) {
	return c.TemporalEnv.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                 manualCustomDomainHealthCheckWorkflowID(customDomainID),
		TaskQueue:          string(c.TemporalEnv.Queue()),
		WorkflowRunTimeout: 5 * time.Minute,
	}, CustomDomainHealthCheckWorkflow, CustomDomainHealthCheckParams{CustomDomainID: customDomainID, OrganizationID: organizationID})
}

func CustomDomainHealthCheckWorkflow(ctx workflow.Context, params CustomDomainHealthCheckParams) error {
	healthCheckCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    activities.CustomDomainHealthCheckMaxAttempts,
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    30 * time.Second,
		},
	})

	var a *Activities
	checkedAt := workflow.Now(ctx).UTC().Truncate(time.Microsecond)
	var notification activities.NotifyCustomDomainUnhealthyArgs
	if err := workflow.ExecuteActivity(healthCheckCtx, a.CheckCustomDomainHealth, activities.CheckCustomDomainHealthArgs{
		CustomDomainID: params.CustomDomainID,
		OrganizationID: params.OrganizationID,
		// Match PostgreSQL's microsecond timestamptz precision across activity retries.
		CheckedAt: checkedAt,
	}).Get(healthCheckCtx, &notification); err != nil {
		return fmt.Errorf("check custom domain health: %w", err)
	}
	if notification.Issue == "" {
		return nil
	}

	// Deliver the email in a detached child workflow so a slow or failing email
	// provider can neither block callers waiting on this workflow (the manual
	// dashboard recheck) nor burn this workflow's run timeout. Only the start is
	// awaited; delivery retries run under the child's own timeout.
	childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID:         customDomainNotifyWorkflowID(params.CustomDomainID, notification.CheckedAt),
		WorkflowRunTimeout: customDomainNotifyRunTimeout,
		ParentClosePolicy:  enums.PARENT_CLOSE_POLICY_ABANDON,
	})
	if err := workflow.ExecuteChildWorkflow(childCtx, CustomDomainUnhealthyNotifyWorkflow, notification).GetChildWorkflowExecution().Get(childCtx, nil); err != nil {
		return fmt.Errorf("start custom domain unhealthy notification: %w", err)
	}
	return nil
}

func CustomDomainUnhealthyNotifyWorkflow(ctx workflow.Context, args activities.NotifyCustomDomainUnhealthyArgs) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    10,
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    30 * time.Second,
		},
	})

	var a *Activities
	if err := workflow.ExecuteActivity(ctx, a.NotifyCustomDomainUnhealthy, args).Get(ctx, nil); err != nil {
		return fmt.Errorf("notify custom domain unhealthy: %w", err)
	}
	return nil
}

func CustomDomainHealthSweepWorkflow(ctx workflow.Context, params CustomDomainHealthSweepParams) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    3,
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    30 * time.Second,
		},
	})

	afterID := params.AfterID
	checkDate := params.CheckDate
	if checkDate == "" {
		checkDate = workflow.Now(ctx).UTC().Format(time.DateOnly)
	}
	var a *Activities
	logger := workflow.GetLogger(ctx)
	for range customDomainHealthMaxPages {
		var targets []activities.CustomDomainHealthCheckTarget
		if err := workflow.ExecuteActivity(ctx, a.ListCustomDomainsForHealthCheck, activities.ListCustomDomainsForHealthCheckArgs{
			AfterID:  afterID,
			PageSize: customDomainHealthPageSize,
		}).Get(ctx, &targets); err != nil {
			return fmt.Errorf("list custom domains for health check: %w", err)
		}

		for _, target := range targets {
			childCtx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
				WorkflowID:            scheduledCustomDomainHealthCheckWorkflowID(checkDate, target.ID),
				WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
				WorkflowRunTimeout:    5 * time.Minute,
				ParentClosePolicy:     enums.PARENT_CLOSE_POLICY_ABANDON,
			})
			if err := workflow.ExecuteChildWorkflow(childCtx, CustomDomainHealthCheckWorkflow, CustomDomainHealthCheckParams{
				CustomDomainID: target.ID,
				OrganizationID: target.OrganizationID,
			}).GetChildWorkflowExecution().Get(childCtx, nil); err != nil {
				logger.Info("custom domain health check already in flight or failed to start", "custom_domain_id", target.ID.String(), "error", err.Error())
			}
		}

		if len(targets) < int(customDomainHealthPageSize) {
			// Reconcile verified domains that still have legacy unhashed-name
			// Ingresses before the orphan scan. A sweep failure does not skip
			// the orphan scan; both errors are returned.
			var legacyErr error
			if workflow.GetVersion(ctx, customDomainLegacySweepChangeID, workflow.DefaultVersion, 1) == 1 {
				legacyCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
					StartToCloseTimeout: customDomainLegacySweepTimeout,
					RetryPolicy: &temporal.RetryPolicy{
						MaximumAttempts:    3,
						InitialInterval:    5 * time.Second,
						BackoffCoefficient: 2,
						MaximumInterval:    30 * time.Second,
					},
				})
				var legacy activities.SweepLegacyCustomDomainResourcesResult
				if err := workflow.ExecuteActivity(legacyCtx, a.SweepLegacyCustomDomainResources).Get(legacyCtx, &legacy); err != nil {
					legacyErr = fmt.Errorf("sweep legacy custom domain resources: %w", err)
				}
			}
			if err := workflow.ExecuteActivity(ctx, a.FindOrphanCustomDomainResources).Get(ctx, nil); err != nil {
				return errors.Join(legacyErr, fmt.Errorf("find orphan custom domain resources: %w", err))
			}
			return legacyErr
		}
		afterID = targets[len(targets)-1].ID
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			return workflow.NewContinueAsNewError(ctx, CustomDomainHealthSweepWorkflow, CustomDomainHealthSweepParams{AfterID: afterID, CheckDate: checkDate})
		}
	}
	return workflow.NewContinueAsNewError(ctx, CustomDomainHealthSweepWorkflow, CustomDomainHealthSweepParams{AfterID: afterID, CheckDate: checkDate})
}

func AddCustomDomainHealthSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	scheduleClient := temporalEnv.Client().ScheduleClient()
	spec := client.ScheduleSpec{Intervals: []client.ScheduleIntervalSpec{{Every: customDomainHealthInterval}}}
	action := &client.ScheduleWorkflowAction{
		ID:       customDomainHealthSweepWorkflowID,
		Workflow: CustomDomainHealthSweepWorkflow,
		Args: []any{CustomDomainHealthSweepParams{
			AfterID:   uuid.Nil,
			CheckDate: "",
		}},
		TaskQueue:          string(temporalEnv.Queue()),
		WorkflowRunTimeout: customDomainHealthRunTimeout,
	}

	_, err := scheduleClient.Create(ctx, client.ScheduleOptions{
		CatchupWindow: customDomainHealthCatchupWindow,
		ID:            customDomainHealthScheduleID,
		Overlap:       enums.SCHEDULE_OVERLAP_POLICY_SKIP,
		Spec:          spec,
		Action:        action,
	})
	switch {
	case errors.Is(err, temporal.ErrScheduleAlreadyRunning):
		if err := scheduleClient.GetHandle(ctx, customDomainHealthScheduleID).Update(ctx, client.ScheduleUpdateOptions{
			DoUpdate: func(input client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
				input.Description.Schedule.Spec = &spec
				input.Description.Schedule.Action = action
				setScheduleCatchup(&input.Description.Schedule, customDomainHealthCatchupWindow)
				return &client.ScheduleUpdate{Schedule: &input.Description.Schedule, TypedSearchAttributes: nil}, nil
			},
		}); err != nil {
			return fmt.Errorf("update custom domain health schedule: %w", err)
		}
	case err != nil:
		return fmt.Errorf("create custom domain health schedule: %w", err)
	}
	return nil
}
