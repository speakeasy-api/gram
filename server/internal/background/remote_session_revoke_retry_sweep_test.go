package background

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"
)

// The sweep's activity must be registered on the worker that runs the
// workflow. A test worker has no retrier, so the run succeeds having swept
// nothing.
func TestRemoteSessionRevokeRetrySweepWorkflow_ActivityIsRegistered(t *testing.T) {
	t.Parallel()

	env, _ := infra.NewTemporalEnv(t)
	workers := newSchedulingWorkers(t, env)
	require.NoError(t, workers.Start(), "start workers")
	t.Cleanup(workers.Stop)

	ctx := t.Context()
	run, err := env.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                 "remote-session-revoke-retry-sweep-registration",
		TaskQueue:          string(env.Queue()),
		WorkflowRunTimeout: time.Minute,
	}, RemoteSessionRevokeRetrySweepWorkflow)
	require.NoError(t, err)

	require.NoError(t, run.Get(ctx, nil), "the registered activity runs and, without a retrier, sweeps nothing")
}
