package risk_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestListBuiltinExclusions_ReturnsCatalog(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, _ := contextvalues.GetAuthContext(ctx)
	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID)},
	)

	result, err := ti.service.ListBuiltinExclusions(ctx, &gen.ListBuiltinExclusionsPayload{})
	require.NoError(t, err)
	require.NotEmpty(t, result.Version)
	require.NotEmpty(t, result.Categories)

	// Every category is non-empty and every entry carries an id and reason. The
	// response type intentionally omits engine-internal fields (sources, rule ids,
	// matcher type). Collect ids so we can assert a known rule is surfaced.
	ids := map[string]bool{}
	for _, category := range result.Categories {
		require.NotEmpty(t, category.Label)
		require.NotEmpty(t, category.Entries)
		for _, entry := range category.Entries {
			require.NotEmpty(t, entry.ID)
			require.NotEmpty(t, entry.Reason)
			ids[entry.ID] = true
		}
	}
	require.True(t, ids["test-credit-cards"], "expected the test-credit-cards rule to be surfaced")
}

func TestListBuiltinExclusions_RequiresOrgAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	// Zero grants — RBAC should deny.
	ctx = withExactAccessGrants(t, ctx, ti.conn)

	_, err := ti.service.ListBuiltinExclusions(ctx, &gen.ListBuiltinExclusionsPayload{})
	require.Error(t, err)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// The read-only demo holds only org:demo_admin_read: it can open the risk
// reads that otherwise need org:admin, but every change stays refused.
func TestRiskReads_AllowDemoAdminReadInTheDemo(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, _ := contextvalues.GetAuthContext(ctx)
	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	ctx = authztest.WithExactGrants(t, contextvalues.SetAuthContext(ctx, &demo), authz.DemoScopeGrants()...)

	_, err := ti.service.ListBuiltinExclusions(ctx, &gen.ListBuiltinExclusionsPayload{})
	require.NoError(t, err)
	_, err = ti.service.ListRiskPolicies(ctx, &gen.ListRiskPoliciesPayload{})
	require.NoError(t, err)
	_, err = ti.service.ListRiskExclusions(ctx, &gen.ListRiskExclusionsPayload{})
	require.NoError(t, err)

	err = ti.service.DeleteRiskPolicy(ctx, &gen.DeleteRiskPolicyPayload{ID: uuid.NewString()})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// Outside the demo, org:demo_admin_read opens nothing: the risk reads still
// ask for org:admin, so an org:blocked_admin grant keeps refusing them.
func TestRiskReads_DemoAdminReadOutsideTheDemoIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)

	authCtx, _ := contextvalues.GetAuthContext(ctx)
	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.Grant{Scope: authz.ScopeOrgDemoAdminRead, Selector: authz.NewSelector(authz.ScopeOrgDemoAdminRead, authCtx.ActiveOrganizationID)},
	)

	_, err := ti.service.ListBuiltinExclusions(ctx, &gen.ListBuiltinExclusionsPayload{})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}
