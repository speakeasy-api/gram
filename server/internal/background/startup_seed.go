package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	startupSeedWorkflowIDPrefix = "v1:startup-seed"

	// startupSeedActivityTimeout bounds one apply of a seed that sets no
	// Timeout. Such seeds write tens of rows, so two minutes only ever expires
	// on a stalled database.
	startupSeedActivityTimeout = 2 * time.Minute

	// startupSeedHeartbeatTimeout lets a retry start soon after a worker dies
	// mid-apply, rather than after a long seed's whole timeout.
	startupSeedHeartbeatTimeout = time.Minute

	// A worker from the previous build refuses the task while a rollout is
	// in flight. Fifteen attempts backing off to two minutes wait 23m45s
	// between attempts in total, which outlasts a rollout.
	startupSeedMaxAttempts             = 15
	startupSeedRetryInitialInterval    = 15 * time.Second
	startupSeedRetryMaxInterval        = 2 * time.Minute
	startupSeedRetryBackoffCoefficient = 2

	// startupSeedWorkflowRunTimeout covers the worst case of a seed on the
	// default timeout, where every attempt runs to its timeout: 15 x 2m plus
	// 23m45s of backoff is 53m45s.
	startupSeedWorkflowRunTimeout = time.Hour
)

// startupSeedActivityTimeoutFor is the timeout a seed declared, or the default.
func startupSeedActivityTimeoutFor(timeout time.Duration) time.Duration {
	if timeout > 0 {
		return timeout
	}
	return startupSeedActivityTimeout
}

// startupSeedRetryBudget is how long a run takes when every attempt runs to
// timeout, counting the backoff between attempts.
func startupSeedRetryBudget(timeout time.Duration) time.Duration {
	budget := time.Duration(startupSeedMaxAttempts) * timeout
	backoff := startupSeedRetryInitialInterval
	for range startupSeedMaxAttempts - 1 {
		budget += backoff
		backoff = min(backoff*startupSeedRetryBackoffCoefficient, startupSeedRetryMaxInterval)
	}
	return budget
}

// startupSeedRunTimeout is startupSeedWorkflowRunTimeout for a seed on the
// default timeout, and otherwise its retry budget plus a quarter hour.
func startupSeedRunTimeout(timeout time.Duration) time.Duration {
	if timeout <= 0 {
		return startupSeedWorkflowRunTimeout
	}
	return startupSeedRetryBudget(timeout) + 15*time.Minute
}

// StartupSeedWorkflow applies one version of one startup seed.
func StartupSeedWorkflow(ctx workflow.Context, args activities.ApplyStartupSeedArgs) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: startupSeedActivityTimeoutFor(args.Timeout),
		HeartbeatTimeout:    startupSeedHeartbeatTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    startupSeedMaxAttempts,
			InitialInterval:    startupSeedRetryInitialInterval,
			MaximumInterval:    startupSeedRetryMaxInterval,
			BackoffCoefficient: startupSeedRetryBackoffCoefficient,
		},
	})

	var a *Activities
	if err := workflow.ExecuteActivity(ctx, a.ApplyStartupSeed, args).Get(ctx, nil); err != nil {
		return fmt.Errorf("apply startup seed %s: %w", args.Name, err)
	}
	return nil
}

func startupSeedWorkflowID(queue tenv.TaskQueueName, seed activities.StartupSeed) string {
	return fmt.Sprintf("%s:%s:%s:%s", startupSeedWorkflowIDPrefix, queue, seed.Name, seed.Version)
}

// KickStartupSeeds starts one run per seed version on this task queue. The
// workflow ID carries the version, so sibling replicas and later restarts on
// the same build collapse into the run that already happened, and only a
// version that failed is started again. A list that repeats a name starts
// nothing.
func KickStartupSeeds(ctx context.Context, temporalEnv *tenv.Environment, seeds []activities.StartupSeed) error {
	if err := activities.ValidateStartupSeeds(seeds); err != nil {
		return fmt.Errorf("validate startup seeds: %w", err)
	}
	var errs []error
	for _, seed := range seeds {
		_, err := temporalEnv.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
			ID:                    startupSeedWorkflowID(temporalEnv.Queue(), seed),
			TaskQueue:             string(temporalEnv.Queue()),
			WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY,
			WorkflowRunTimeout:    startupSeedRunTimeout(seed.Timeout),
		}, StartupSeedWorkflow, activities.ApplyStartupSeedArgs{Name: seed.Name, Version: seed.Version, Timeout: seed.Timeout})
		if _, ok := errors.AsType[*serviceerror.WorkflowExecutionAlreadyStarted](err); ok {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("start startup seed %s: %w", seed.Name, err))
		}
	}
	return errors.Join(errs...)
}
