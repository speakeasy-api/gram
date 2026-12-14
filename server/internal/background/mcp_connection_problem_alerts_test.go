package background

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts"
)

func TestMCPConnectionProblemAlertsWorkflowRunsTheSweep(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	calls := 0
	env.RegisterActivityWithOptions(func(context.Context) (*problemalerts.Result, error) {
		calls++
		return &problemalerts.Result{Reported: 1}, nil
	}, activity.RegisterOptions{Name: "ReportMCPConnectionProblems"})

	env.ExecuteWorkflow(MCPConnectionProblemAlertsWorkflow)

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 1, calls)
}

func TestMCPConnectionProblemAlertsWorkflowRetriesThenFails(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	calls := 0
	env.RegisterActivityWithOptions(func(context.Context) (*problemalerts.Result, error) {
		calls++
		return nil, errors.New("clickhouse unavailable")
	}, activity.RegisterOptions{Name: "ReportMCPConnectionProblems"})

	env.ExecuteWorkflow(MCPConnectionProblemAlertsWorkflow)

	require.True(t, env.IsWorkflowCompleted())
	require.Error(t, env.GetWorkflowError())
	require.Equal(t, mcpConnectionProblemAlertsActivityMaxAttempts, calls)
}

// A run, retries included, ends within the hour, and runs never overlap.
func TestMCPConnectionProblemAlertsScheduleFitsItsHour(t *testing.T) {
	t.Parallel()
	options := mcpConnectionProblemAlertsScheduleOptions("main")
	require.Equal(t, mcpConnectionProblemAlertsInterval, options.Spec.Intervals[0].Every)
	require.Less(t, mcpConnectionProblemAlertsRunTimeout, mcpConnectionProblemAlertsInterval)
	require.Greater(t, mcpConnectionProblemAlertsActivityTimeout, problemalerts.Budget)
}
