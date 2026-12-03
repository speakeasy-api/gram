package authz

import (
	"context"
	"errors"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// ErrReadOnlyOrganization is the cause of every RequireWritable refusal, so a
// caller can tell a read-only refusal from any other CodeForbidden with
// errors.Is.
var ErrReadOnlyOrganization = errors.New("organization is read-only")

// readOnlyMessage is what the caller sees. The dashboard shows it as is in
// toasts that print the API's message.
const readOnlyMessage = "This demo organization is read-only. Create your own organization to make changes."

// RequireWritable refuses a request whose caller may only read: today, any
// caller acting in the shared demo organization. Every write a handler gates
// on a write scope is already refused there, because demo callers hold only
// DemoScopeGrants. Some writes are open to any organization member by design
// and check no write scope, such as sending a chat message, saving a
// dashboard or uploading an asset. Those call RequireWritable before they
// change anything.
func RequireWritable(ctx context.Context) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if ok && authCtx != nil && authCtx.ActiveOrganizationID == constants.DemoOrganizationID {
		return oops.E(oops.CodeForbidden, ErrReadOnlyOrganization, readOnlyMessage)
	}
	return nil
}

// readOnlyRefusal turns a refused check for anything but reading into the
// read-only refusal when the caller is in the demo organization. It returns
// nil otherwise, so the usual refusal applies.
func readOnlyRefusal(ctx context.Context, focus *Check) error {
	if focus == nil || Action(focus.Scope.Parts().Action) == ActionRead {
		return nil
	}
	return RequireWritable(ctx)
}

// AdminRead requests what an organization admin may view without changing
// anything, such as costs and risk findings. In the read-only demo it asks for
// ScopeOrgDemoAdminRead, which only the demo holds, so demo visitors can view
// those pages. Everywhere else it asks for ScopeOrgAdmin, exactly as before,
// so an org:blocked_admin grant still refuses it.
func (r OrgRef) AdminRead() Check {
	if r.id.String() == constants.DemoOrganizationID {
		return r.DemoAdminRead()
	}
	return r.Admin()
}
