package auth

import (
	"context"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// RequireHooksIngest requires org:hooks_ingest on the project a hook or
// telemetry ingestion request resolved. Ingestion routes check it in place of
// project:read, because a hooks key holds hook ingestion and nothing else.
// Resolve the project with AuthorizeWithHandlerProjectAccess first.
func RequireHooksIngest(ctx context.Context, engine *authz.Engine) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return oops.C(oops.CodeUnauthorized)
	}
	// With no project there is nothing to hold a project-bounded grant
	// against, so it is refused rather than matched loosely.
	if authCtx.ProjectID == nil {
		return oops.E(oops.CodeForbidden, nil, "hooks must name the project they are sent to")
	}
	if err := engine.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).HooksIngest(authz.ProjectIDOf(*authCtx.ProjectID))); err != nil {
		return fmt.Errorf("authorize hooks ingest: %w", err)
	}
	return nil
}
