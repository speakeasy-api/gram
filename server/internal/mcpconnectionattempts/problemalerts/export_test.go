package problemalerts

import "context"

// LogProject writes the lines of one project read, as a run does.
func (r *Reader) LogProject(ctx context.Context, p Project, fromAssociations bool) {
	r.log(ctx, p, fromAssociations)
}
