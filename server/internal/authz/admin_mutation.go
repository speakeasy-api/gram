package authz

import (
	"context"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// IsLegacyAPIKey reports whether the request authenticated with a legacy API
// key: one that carries transport scopes and no grants. Require evaluates no
// grants for such a key, so a handler that must not be reached by one has to
// refuse it explicitly. Principal API keys carry grants and report false.
func IsLegacyAPIKey(ctx context.Context) bool {
	mode, byKey := contextvalues.APIKeyAuthorization(ctx)
	return byKey && mode != contextvalues.APIKeyAuthorizationModePrincipal
}

// RequireOrgAdminMutation authorizes a change that org:admin gates: how the
// organization is administered (roles, role assignments, audiences), and its
// organization-wide settings, such as integrations, identity providers, risk
// policies, budgets and data exports.
//
// It requires org:admin, then refuses a legacy API key and an impersonated
// session. Require lets every legacy key through, including one bound to a
// single project, so the transport scope on the route would otherwise be the
// only gate on a change that reaches the whole organization. A support session
// holds every scope, so org:admin alone admits it; these changes outlast the
// session, so the organization's own administrators make them.
func (e *Engine) RequireOrgAdminMutation(ctx context.Context, organizationID string) error {
	if err := e.Require(ctx, Org(OrgIDFrom(organizationID)).Admin()); err != nil {
		return err
	}
	if err := e.RefuseLegacyAPIKey(ctx, organizationID); err != nil {
		return err
	}
	return RefuseImpersonatedSession(ctx, "organization administration")
}

// RefuseLegacyAPIKey returns the 403 RequireOrgAdminMutation gives a legacy
// API key, and nil for every other caller. Require lets every legacy key
// through, so for such a key RequireOrgAdminMutation always ends here. A
// handler that checks an organization prerequisite before
// RequireOrgAdminMutation calls this first, so the key gets the credential
// denial rather than the prerequisite's error.
func (e *Engine) RefuseLegacyAPIKey(ctx context.Context, organizationID string) error {
	if !IsLegacyAPIKey(ctx) {
		return nil
	}
	return oops.E(oops.CodeForbidden, nil, "organization access and settings cannot be changed with an API key").LogWarn(ctx, e.logger, attr.SlogOrganizationID(organizationID))
}
