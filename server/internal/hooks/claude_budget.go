package hooks

import (
	"context"
	"sync/atomic"
	"time"
)

const (
	// legacyClaudeHookDecisionBudget bounds how long /rpc/hooks.claude spends
	// on an event, measured from when the request arrived, before it answers
	// from the org's hooks fail-open posture instead of the handler's verdict.
	// The curl hook clients that still call this route give up after 10s per
	// attempt and turn the resulting HTTP 000 into a block. 5s leaves the other
	// half of that window for client start-up, proxies and the network.
	legacyClaudeHookDecisionBudget = 5 * time.Second
)

// hookVerdictSupersededKey carries a flag the legacy Claude endpoint sets when
// it answered an event as a pass-through before the handler reached its
// verdict. The handler keeps running on a detached context, and its block side
// effects check the flag so a late deny is not recorded as a block the user
// never received.
type hookVerdictSupersededKey struct{}

// isVerdictSuperseded reports whether the event behind ctx was already
// answered as a pass-through.
func isVerdictSuperseded(ctx context.Context) bool {
	superseded, ok := ctx.Value(hookVerdictSupersededKey{}).(*atomic.Bool)
	return ok && superseded.Load()
}
