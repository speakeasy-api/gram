package problemalerts

import (
	"context"
	"time"
)

// LogProject writes the lines of one project read, as a run does.
func (r *Reader) LogProject(ctx context.Context, p Project, now time.Time) {
	r.log(ctx, p, now)
}
