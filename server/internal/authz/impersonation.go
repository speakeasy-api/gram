package authz

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// RefuseImpersonatedSession rejects a validated support session or a legacy
// user-impersonation session with 403 Forbidden. RBAC cannot gate routes that
// mint durable access because support sessions hold every scope.
//
// action names the refused operation for the user-facing message (for example
// "device enrollment", "API key creation", or "admin portal setup").
func RefuseImpersonatedSession(ctx context.Context, action string) error {
	if contextvalues.IsSupportSession(ctx) {
		return oops.E(oops.CodeForbidden, nil, "%s is not available while impersonating an organization", action)
	}
	if contextvalues.IsLegacyImpersonatedSession(ctx) {
		return oops.E(oops.CodeForbidden, nil, "%s is not available while impersonating a user", action)
	}
	if contextvalues.IsImpersonatedChatSession(ctx) {
		return oops.E(oops.CodeForbidden, nil, "%s is not available while impersonating a session", action)
	}
	return nil
}
