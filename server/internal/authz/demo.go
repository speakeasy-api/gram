package authz

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

// IsDemoOrganization reports whether ctx is acting in the shared demo
// organization. Use RequireWritable to refuse an operation there; use this to
// shape what a demo caller reads.
func IsDemoOrganization(ctx context.Context) bool {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	return ok && authCtx != nil && authCtx.ActiveOrganizationID == constants.DemoOrganizationID
}
