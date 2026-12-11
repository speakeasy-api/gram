package risk_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestCreateCustomDetectionRule_RejectsCostlyNestedAndOversizedCEL(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	ctx = withExactAccessGrants(t, ctx, ti.conn, authz.Grant{
		Scope:    authz.ScopeOrgAdmin,
		Selector: authz.NewSelector(authz.ScopeOrgAdmin, authCtx.ActiveOrganizationID),
	})

	nestedExpr := `[1,2,3].exists(a, [1,2,3].exists(b, [1,2,3].exists(c, [1,2,3].exists(d, a + b + c + d == -1))))`
	oversizedExpr := `content.matchText("` + strings.Repeat("a", 9000) + `")`

	for _, tc := range []struct {
		name string
		expr string
	}{
		{name: "deeply nested comprehension", expr: nestedExpr},
		{name: "oversized expression", expr: oversizedExpr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			compileRes, err := ti.service.CompileExpr(ctx, &gen.CompileExprPayload{Expr: tc.expr})
			require.NoError(t, err)
			require.False(t, compileRes.OK)
			require.NotEmpty(t, compileRes.Error)

			_, err = ti.service.CreateCustomDetectionRule(ctx, &gen.CreateCustomDetectionRulePayload{
				RuleID:        "custom.cost_check",
				Title:         "Cost check",
				Description:   new("Rejects unbounded expressions"),
				DetectionExpr: new(tc.expr),
				Severity:      "high",
			})
			var shareable *oops.ShareableError
			require.ErrorAs(t, err, &shareable)
			require.Equal(t, oops.CodeInvalid, shareable.Code)
		})
	}
}
