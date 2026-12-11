package authz

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestRequireOrgAdminMutation_RefusesLegacyAPIKey(t *testing.T) {
	t.Parallel()

	ctx := enterpriseTestCtx(t.Context())
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.APIKeyID = "api_key_legacy"
	authCtx.APIKeyScopes = []string{"producer"}
	authCtx.SessionID = nil
	ctx = contextvalues.WithLegacyAPIKeyAuthorization(ctx, authCtx)
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())

	// Require alone lets the key through: it evaluates no grants for one.
	require.NoError(t, engine.Require(ctx, Org(OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()))
	require.True(t, IsLegacyAPIKey(ctx))

	err := engine.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
}

func TestRequireOrgAdminMutation_AllowsSessionAdmin(t *testing.T) {
	t.Parallel()

	ctx := enterpriseTestCtx(t.Context())
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = GrantsToContext(ctx, []Grant{NewGrant(ScopeOrgAdmin, authCtx.ActiveOrganizationID)})
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())

	require.False(t, IsLegacyAPIKey(ctx))
	require.NoError(t, engine.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID))
}

func TestRequireOrgAdminMutation_RefusesDemoOrganization(t *testing.T) {
	t.Parallel()

	ctx := enterpriseTestCtx(t.Context())
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	authCtx.ActiveOrganizationID = constants.DemoOrganizationID
	ctx = contextvalues.SetAuthContext(ctx, authCtx)
	ctx = GrantsToContext(ctx, DemoScopeGrants())
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())

	err := engine.RequireOrgAdminMutation(ctx, constants.DemoOrganizationID)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.ErrorIs(t, err, ErrReadOnlyOrganization)
}

func TestRequireOrgAdminMutation_RefusesSessionWithoutOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx := enterpriseTestCtx(t.Context())
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ctx = GrantsToContext(ctx, []Grant{NewGrant(ScopeOrgRead, authCtx.ActiveOrganizationID)})
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())

	err := engine.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
}

// A principal API key carries grants, so the org:admin check decides it and
// the legacy refusal does not apply.
func TestIsLegacyAPIKey_FalseForPrincipalAPIKey(t *testing.T) {
	t.Parallel()

	agent := urn.NewPrincipal(urn.PrincipalTypeAgent, "018f8d7b-58d7-7cc4-bb16-9f8c6b99a001")
	ctx := contextvalues.WithPrincipalAPIKeyAuthorization(t.Context(), &contextvalues.AuthContext{
		ActiveOrganizationID: "org_test",
		APIKeyID:             "api_key_principal",
	}, agent, contextvalues.PrincipalCredential{AuthorizerUserID: "user_authorizer"})

	require.False(t, IsLegacyAPIKey(ctx))
}

func TestRequireOrgAdminMutation_RefusesImpersonatedSessions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		buildCtx func(ctx context.Context, authCtx *contextvalues.AuthContext) context.Context
	}{
		{
			name: "support session on the active organization",
			buildCtx: func(ctx context.Context, authCtx *contextvalues.AuthContext) context.Context {
				support := *authCtx
				support.IsAdmin = true
				support.SupportOrganizationID = authCtx.ActiveOrganizationID
				return contextvalues.WithValidatedSupportSession(ctx, &support)
			},
		},
		{
			name: "impersonated user session",
			buildCtx: func(ctx context.Context, authCtx *contextvalues.AuthContext) context.Context {
				return contextvalues.WithValidatedGramSession(ctx, authCtx, true)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := enterpriseTestCtx(t.Context())
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			ctx = tt.buildCtx(ctx, authCtx)
			// A support session holds every scope, so org:admin alone admits it.
			ctx = GrantsToContext(ctx, allScopeGrants())
			engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())
			require.NoError(t, engine.Require(ctx, Org(OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()))

			err := engine.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID)
			var shareable *oops.ShareableError
			require.ErrorAs(t, err, &shareable)
			require.Equal(t, oops.CodeForbidden, shareable.Code)
		})
	}
}

// A platform administrator whose support session targets another organization
// acts as an ordinary member in their own organization.
func TestRequireOrgAdminMutation_AllowsAdminWithSupportSessionOnAnotherOrganization(t *testing.T) {
	t.Parallel()

	ctx := enterpriseTestCtx(t.Context())
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	own := *authCtx
	own.IsAdmin = true
	own.SupportOrganizationID = "org_other"
	ctx = contextvalues.WithValidatedSupportSession(ctx, &own)
	ctx = GrantsToContext(ctx, []Grant{NewGrant(ScopeOrgAdmin, authCtx.ActiveOrganizationID)})
	engine := NewEngine(testenv.NewLogger(t), nil, staticChallengeLogging(false), workos.NewStubClient())

	require.False(t, contextvalues.IsSupportSession(ctx))
	require.NoError(t, engine.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID))
}
