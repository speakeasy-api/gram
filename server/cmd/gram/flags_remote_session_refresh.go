package gram

import (
	"fmt"

	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

const remoteSessionRefreshRolloutAtFlag = "remote-session-refresh-rollout-at"

// remoteSessionRefreshRolloutAtCLIFlag is shared by every command that runs the
// re-check sweep (start, mcp and network-ingress-server, through
// mcpRuntimeFlags) and the worker, which runs background refresh, so all apply
// the same eligibility.
func remoteSessionRefreshRolloutAtCLIFlag() *cli.StringFlag {
	return &cli.StringFlag{
		Name:    remoteSessionRefreshRolloutAtFlag,
		Usage:   "Any RFC 3339 value turns on, immediately, background refresh of an organization member's upstream grant without a live MCP sign-in, for up to the client's inactivity timeout (90 days since last use when the client sets none). The time is the earliest last use counted for a grant not used since it was authorized. Empty keeps requiring a live sign-in or agent attachment",
		EnvVars: []string{"GRAM_REMOTE_SESSION_REFRESH_ROLLOUT_AT"},
	}
}

func remoteSessionRefreshPolicy(c *cli.Context) (remotesessions.BackgroundRefreshPolicy, error) {
	policy, err := remotesessions.ParseBackgroundRefreshRolloutAt(c.String(remoteSessionRefreshRolloutAtFlag))
	if err != nil {
		return policy, fmt.Errorf("invalid --%s: %w", remoteSessionRefreshRolloutAtFlag, err)
	}
	return policy, nil
}
