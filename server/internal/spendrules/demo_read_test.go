package spendrules_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/spend_rules"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// The demo organization's read-only grants hold org:demo_admin_read, so a
// demo visitor can read budgets but still cannot write them.
func TestSpendRules_DemoOrganizationCanReadButNotWrite(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestSpendRulesService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demo := *authCtx
	demo.ActiveOrganizationID = constants.DemoOrganizationID
	demo.AccountType = "enterprise"
	demoCtx := authztest.WithExactGrants(t, contextvalues.SetAuthContext(ctx, &demo), authz.DemoScopeGrants()...)

	_, err := ti.service.ListSpendRules(demoCtx, &gen.ListSpendRulesPayload{})
	require.NoError(t, err)
	_, err = ti.service.GetSpendRulesOverview(demoCtx, &gen.GetSpendRulesOverviewPayload{})
	require.NoError(t, err)

	_, err = ti.service.CreateSpendRule(demoCtx, createTestRulePayload())
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}
