package keys_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestKeysService_CreateKey_ForbiddenWithoutOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-denied-create", Scopes: []string{"consumer"}})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestKeysService_CreateKey_AllowsOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, testAuthContext(t, ctx).ActiveOrganizationID)})

	key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-allow-create", Scopes: []string{"consumer"}})
	require.NoError(t, err)
	require.Equal(t, "rbac-allow-create", key.Name)
}

func TestKeysService_CreateKey_AllowsHooksKeyWithoutAnyGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	// No grants at all — this is a directory-synced (SCIM) member who holds no
	// role, not even org:read. They must still be able to self-serve a pure
	// hooks key, since the hook plugins mint one during browser sign-in.
	ctx = authztest.WithExactGrants(t, ctx)

	key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-hooks-self-serve", Scopes: []string{"hooks"}})
	require.NoError(t, err)
	require.Equal(t, []string{"hooks"}, key.Scopes)
}

// A hooks key checks no write scope, so the read-only demo organization must
// refuse it by organization.
func TestKeysService_CreateKey_ForbidsHooksKeyInDemoOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx)
	demoAuthCtx := *testAuthContext(t, ctx)
	demoAuthCtx.ActiveOrganizationID = constants.DemoOrganizationID
	ctx = contextvalues.SetAuthContext(ctx, &demoAuthCtx)

	_, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-hooks-demo", Scopes: []string{"hooks"}})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorContains(t, err, "read-only")
}

func TestKeysService_CreateKey_ForbidsMixedHooksKeyWithoutOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeOrgRead, Selector: authz.NewSelector(authz.ScopeOrgRead, testAuthContext(t, ctx).ActiveOrganizationID)})

	// The no-grant allowance is only for a pure hooks key; mixing in any other
	// scope must still require org admin.
	_, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-hooks-mixed", Scopes: []string{"hooks", "consumer"}})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestKeysService_ListKeys_ForbiddenWithoutOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx)

	_, err := ti.service.ListKeys(ctx, &gen.ListKeysPayload{})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestKeysService_ListKeys_AllowsOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, testAuthContext(t, ctx).ActiveOrganizationID)})
	_, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-allow-list", Scopes: []string{"consumer"}})
	require.NoError(t, err)

	result, err := ti.service.ListKeys(ctx, &gen.ListKeysPayload{})
	require.NoError(t, err)
	require.Len(t, result.Keys, 1)
}

func TestKeysService_RevokeKey_ForbiddenWithoutOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, testAuthContext(t, ctx).ActiveOrganizationID)})
	key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-denied-revoke", Scopes: []string{"consumer"}})
	require.NoError(t, err)

	ctx = authztest.WithExactGrants(t, ctx)
	err = ti.service.RevokeKey(ctx, &gen.RevokeKeyPayload{ID: key.ID})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func TestKeysService_RevokeKey_AllowsOrgAdminGrant(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestKeysService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, testAuthContext(t, ctx).ActiveOrganizationID)})
	key, err := ti.service.CreateKey(ctx, &gen.CreateKeyPayload{Name: "rbac-allow-revoke", Scopes: []string{"consumer"}})
	require.NoError(t, err)

	err = ti.service.RevokeKey(ctx, &gen.RevokeKeyPayload{ID: key.ID})
	require.NoError(t, err)
}

func testAuthContext(t *testing.T, ctx context.Context) *contextvalues.AuthContext {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx)
	return authCtx
}
