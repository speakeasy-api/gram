package risk

import (
	"context"
	"sync/atomic"
)

// llmAwaitTrackerKey carries a flag that an enforcement scan sets when it
// waits on a model: a prompt-based (LLM judge) policy, the prompt-injection
// cascade, or the LLM analyzer lane when a policy enforces from it. Callers that time the scan use it to
// tell model-bound latency, which runs to seconds by design, apart from the
// sub-second detector path. The flag is atomic because policies are scanned
// concurrently.
type llmAwaitTrackerKey struct{}

// WithLLMAwaitTracker returns a context whose enforcement scans report, on
// the returned flag, whether they waited on a model.
func WithLLMAwaitTracker(ctx context.Context) (context.Context, *atomic.Bool) {
	awaited := new(atomic.Bool)
	return context.WithValue(ctx, llmAwaitTrackerKey{}, awaited), awaited
}

func markLLMAwaited(ctx context.Context) {
	if awaited, ok := ctx.Value(llmAwaitTrackerKey{}).(*atomic.Bool); ok {
		awaited.Store(true)
	}
}
