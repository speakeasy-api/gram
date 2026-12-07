package background

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/speakeasy-api/gram/server/internal/keys"
)

func TestIdleAPIKeyRevocationWorkflow(t *testing.T) {
	t.Parallel()

	t.Run("returns the run report", func(t *testing.T) {
		t.Parallel()
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: 5 * time.Second})
		want := keys.IdleAPIKeyRevocationReport{Revoked: 2, DryRun: 3, OutOfTime: false}
		env.RegisterActivityWithOptions(func(context.Context) (keys.IdleAPIKeyRevocationReport, error) {
			return want, nil
		}, activity.RegisterOptions{Name: "RevokeIdleAPIKeys"})
		env.ExecuteWorkflow(IdleAPIKeyRevocationWorkflow)
		require.True(t, env.IsWorkflowCompleted())
		require.NoError(t, env.GetWorkflowError())
		var got keys.IdleAPIKeyRevocationReport
		require.NoError(t, env.GetWorkflowResult(&got))
		require.Equal(t, want, got)
	})

	t.Run("does not retry a failed run, so no attempt gets a fresh revocation budget", func(t *testing.T) {
		t.Parallel()
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: 5 * time.Second})
		calls := 0
		env.RegisterActivityWithOptions(func(context.Context) (keys.IdleAPIKeyRevocationReport, error) {
			calls++
			return keys.IdleAPIKeyRevocationReport{Revoked: 0, DryRun: 0, OutOfTime: false}, errors.New("database unavailable")
		}, activity.RegisterOptions{Name: "RevokeIdleAPIKeys"})
		env.ExecuteWorkflow(IdleAPIKeyRevocationWorkflow)
		require.True(t, env.IsWorkflowCompleted())
		require.Error(t, env.GetWorkflowError())
		require.Equal(t, 1, calls)
	})
}

func TestIdleAPIKeyRevocationRunsDaily(t *testing.T) {
	t.Parallel()
	require.Equal(t, 24*time.Hour, idleAPIKeyRevocation.interval)
	require.Equal(t, hourlyCleanupInterval, pluginAPIKeyReap.interval, "the hourly sweeps keep their cadence")
	require.Less(t, idleAPIKeyRevocation.runTimeout(), idleAPIKeyRevocation.interval)
}
