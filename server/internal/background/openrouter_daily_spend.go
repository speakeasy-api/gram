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

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	openRouterDailySpendScheduleID          = "v1:collect-openrouter-daily-spend-schedule"
	openRouterDailySpendScheduledWorkflowID = "v1:collect-openrouter-daily-spend/scheduled"

	// Collect daily at 04:00 UTC.
	openRouterDailySpendHourUTC = 4

	// Allow 1h of lateness for brief outages; skip stale daily reporting ticks.
	openRouterDailySpendCatchupWindow = time.Hour

	// Four completed days keeps the last invoice day in the +76h final
	// observation collected immediately before settlement.
	openRouterDailySpendLookbackDays        = 4
	openRouterDailySpendActivityMaxAttempts = 3
	openRouterDailySpendActivityTimeout     = 2 * time.Hour
	// Schedule-to-close covers all three two-hour attempts, retry backoff, and
	// queueing delay. Collection and settlement run serially, and the workflow
	// gets a further hour to record their results.
	openRouterDailySpendActivityScheduleToCloseTimeout = 7 * time.Hour
	openRouterDailySpendWorkflowRunTimeout             = 2*openRouterDailySpendActivityScheduleToCloseTimeout + time.Hour

	// The usage ledger comparison reads one day from the database and at
	// most one spend query per shared key, so it fits well inside the
	// workflow's final hour.
	openRouterUsageComparisonActivityTimeout        = 10 * time.Minute
	openRouterUsageComparisonActivityMaxAttempts    = 2
	openRouterUsageComparisonScheduleToCloseTimeout = 30 * time.Minute
)

func CollectOpenRouterDailySpendWorkflow(ctx workflow.Context) error {
	now := workflow.Now(ctx).UTC()
	endDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	startDay := endDay.AddDate(0, 0, -openRouterDailySpendLookbackDays)

	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout:    openRouterDailySpendActivityTimeout,
		ScheduleToCloseTimeout: openRouterDailySpendActivityScheduleToCloseTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    time.Minute,
			BackoffCoefficient: 2,
			MaximumInterval:    5 * time.Minute,
			MaximumAttempts:    openRouterDailySpendActivityMaxAttempts,
		},
	})

	var a *Activities
	var collected activities.CollectOpenRouterDailySpendResult
	collectionErr := workflow.ExecuteActivity(ctx, a.CollectOpenRouterDailySpend, activities.CollectOpenRouterDailySpendArgs{
		StartDay: startDay,
		EndDay:   endDay,
	}).Get(ctx, &collected)
	if collectionErr != nil {
		collectionErr = fmt.Errorf("collect openrouter daily spend: %w", collectionErr)
		collected.ReadyOrganizationIDs = nil
	}

	// A failed collection leaves the ready set empty. Settlement can still
	// deliver existing allocations without freezing stale OpenRouter spend.
	settlementErr := workflow.ExecuteActivity(ctx, a.SettleStripeInvoiceAllocations, activities.SettleStripeInvoiceAllocationsArgs{
		Now:                                    workflow.Now(ctx).UTC(),
		RestrictOpenRouterToReadyOrganizations: true,
		OpenRouterReadyOrganizationIDs:         collected.ReadyOrganizationIDs,
		OpenRouterBillableKeyPolicyFingerprint: collected.BillableKeyPolicyFingerprint,
	}).Get(ctx, nil)
	if settlementErr != nil {
		settlementErr = fmt.Errorf("settle Stripe invoice allocations: %w", settlementErr)
	}

	// Check the usage ledger against OpenRouter for the oldest collected day:
	// it is past OpenRouter's restatement window, so its spend is final. The
	// check needs that day's freshly collected spend, and it only reports, so
	// it neither runs after a failed collection nor fails the workflow.
	if collectionErr == nil {
		compareCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
			StartToCloseTimeout: openRouterUsageComparisonActivityTimeout,
			// Bounds queueing, both attempts and the backoff between them, so
			// the comparison can never run into the workflow's own deadline.
			ScheduleToCloseTimeout: openRouterUsageComparisonScheduleToCloseTimeout,
			RetryPolicy: &temporal.RetryPolicy{
				InitialInterval:    time.Minute,
				BackoffCoefficient: 2,
				MaximumInterval:    5 * time.Minute,
				MaximumAttempts:    openRouterUsageComparisonActivityMaxAttempts,
			},
		})
		if err := workflow.ExecuteActivity(compareCtx, a.CompareOpenRouterUsageLedger, activities.CompareOpenRouterUsageLedgerArgs{
			Day: startDay,
		}).Get(compareCtx, nil); err != nil {
			workflow.GetLogger(ctx).Warn("compare OpenRouter usage ledger", "error", err)
		}
	}

	return errors.Join(collectionErr, settlementErr)
}

func openRouterDailySpendScheduleOptions(taskQueue string) client.ScheduleOptions {
	return client.ScheduleOptions{
		CatchupWindow: openRouterDailySpendCatchupWindow,
		ID:            openRouterDailySpendScheduleID,
		Overlap:       enums.SCHEDULE_OVERLAP_POLICY_SKIP,
		Spec: client.ScheduleSpec{
			Calendars: []client.ScheduleCalendarSpec{
				{
					Second:     nil,
					Minute:     nil,
					Hour:       []client.ScheduleRange{{Start: openRouterDailySpendHourUTC, End: 0, Step: 0}},
					DayOfMonth: nil,
					Month:      nil,
					Year:       nil,
					DayOfWeek:  nil,
					Comment:    "collect OpenRouter daily spend at 04:00 UTC",
				},
			},
		},
		Action: &client.ScheduleWorkflowAction{
			ID:                 openRouterDailySpendScheduledWorkflowID,
			Workflow:           CollectOpenRouterDailySpendWorkflow,
			TaskQueue:          taskQueue,
			WorkflowRunTimeout: openRouterDailySpendWorkflowRunTimeout,
		},
	}
}

func AddOpenRouterDailySpendSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	scheduleClient := temporalEnv.Client().ScheduleClient()
	options := openRouterDailySpendScheduleOptions(string(temporalEnv.Queue()))

	_, err := scheduleClient.Create(ctx, options)
	switch {
	case errors.Is(err, temporal.ErrScheduleAlreadyRunning):
		if err := scheduleClient.GetHandle(ctx, openRouterDailySpendScheduleID).Update(ctx, client.ScheduleUpdateOptions{
			DoUpdate: func(input client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
				input.Description.Schedule.Spec = &options.Spec
				input.Description.Schedule.Action = options.Action
				setScheduleCatchup(&input.Description.Schedule, openRouterDailySpendCatchupWindow)
				return &client.ScheduleUpdate{
					Schedule:              &input.Description.Schedule,
					TypedSearchAttributes: nil,
				}, nil
			},
		}); err != nil {
			return fmt.Errorf("update existing openrouter daily spend schedule: %w", err)
		}
	case err != nil:
		return fmt.Errorf("create openrouter daily spend schedule: %w", err)
	}

	return nil
}
