package gram

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"
)

func TestControlServerCommandsRegisterDebugEndpointsFlag(t *testing.T) {
	t.Parallel()
	commands := []*cli.Command{
		newStartCommand(),
		newMCPCommand(),
		newNetworkIngressServerCommand(),
		newWorkerCommand(),
		newStreamsCommand(),
		newAdminCommand(),
	}
	for _, cmd := range commands {
		count := 0
		for _, f := range cmd.Flags {
			if f.Names()[0] != controlDebugEndpointsFlag {
				continue
			}
			count++
			flag, ok := f.(*cli.BoolFlag)
			require.True(t, ok, "command %s", cmd.Name)
			require.False(t, flag.Value, "command %s", cmd.Name)
		}
		require.Equal(t, 1, count, "command %s", cmd.Name)
	}
}
