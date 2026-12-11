package risk

import (
	"context"
	"fmt"
	"time"
)

// SetClock overrides the writer's clock so tests can age findings against the
// attribution retry window.
func (w *FindingCHWriter) SetClock(now func() time.Time) {
	w.now = now
}

// AwaitRealtimeRecords waits for the background recordings of returned scans
// without draining, so tests can read comparison metrics.
func (s *Scanner) AwaitRealtimeRecords(ctx context.Context) error {
	if s.waitRealtimeRecords(ctx) {
		return nil
	}
	return fmt.Errorf("await realtime records: %w", context.Cause(ctx))
}
