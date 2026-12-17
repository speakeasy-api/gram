package gram

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/mcp"
)

// Mid-batch cancellation drains active probes, then releases unstarted claims.
// Both steps must fit inside the server drain, with bookkeeping headroom.
func TestRemoteSessionRecheckBudgetFitsProbeDrain(t *testing.T) {
	t.Parallel()
	require.LessOrEqual(t, mcp.RemoteSessionRecheckProbeBudgetCap+mcp.RemoteSessionRecheckLeaseReleaseBudget, probeDrainTimeout-time.Second)
}

func TestRemoteSessionRecheckIntervalDefaultsOn(t *testing.T) {
	t.Parallel()
	flag, ok := requireFlag(t, newStartCommand().Flags, "remote-session-recheck-interval").(*cli.DurationFlag)
	require.True(t, ok)
	require.Equal(t, mcp.DefaultRemoteSessionRecheckInterval, flag.Value)
	require.Contains(t, flag.Usage, "disables")
}

// Every command that runs the re-check sweep, and the worker that runs
// background refresh, reads GRAM_ENVIRONMENT, which picks the member refresh
// flag. Without it a process would read no flag and keep the rule off.
func TestEnvironmentRegisteredWhereRefreshPolicyIsRead(t *testing.T) {
	t.Parallel()
	for name, flags := range map[string][]cli.Flag{
		"start":                  newStartCommand().Flags,
		"mcp":                    newMCPCommand().Flags,
		"network-ingress-server": newNetworkIngressServerCommand().Flags,
		"worker":                 newWorkerCommand().Flags,
	} {
		flag, ok := requireFlag(t, flags, "environment").(*cli.StringFlag)
		require.True(t, ok, name)
		require.Contains(t, flag.EnvVars, "GRAM_ENVIRONMENT", name)
	}
}
