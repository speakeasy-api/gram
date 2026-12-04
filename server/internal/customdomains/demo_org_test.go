package customdomains_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/domains"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func demoCustomDomainsContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	ac := testAuthContext(t, ctx)
	demoAC := *ac
	demoAC.ActiveOrganizationID = constants.DemoOrganizationID
	demoAC.AccountType = string(billing.TierEnterprise)
	return authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &demoAC), authz.DemoScopeGrants())
}

func TestCustomDomains_DemoOrganizationRefusesMutations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestCustomDomainsService(t)
	demoCtx := demoCustomDomainsContext(t, ctx)

	cases := []struct {
		name string
		call func(t *testing.T)
	}{
		{
			name: "CreateDomain",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.CreateDomain(demoCtx, &gen.CreateDomainPayload{
					Domain: "demo-mcp.example.com",
				})
				requireDemoDomainForbidden(t, err)
			},
		},
		{
			name: "UpdateDomain",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.UpdateDomain(demoCtx, &gen.UpdateDomainPayload{
					IPAllowlist: []string{"10.0.0.0/8"},
				})
				requireDemoDomainForbidden(t, err)
			},
		},
		{
			name: "SetRootMcpEndpoint",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.SetRootMcpEndpoint(demoCtx, &gen.SetRootMcpEndpointPayload{})
				requireDemoDomainForbidden(t, err)
			},
		},
		{
			name: "ReconcileDomain",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.ReconcileDomain(demoCtx, &gen.ReconcileDomainPayload{})
				requireDemoDomainForbidden(t, err)
			},
		},
		{
			name: "CheckHealth",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.CheckHealth(demoCtx, &gen.CheckHealthPayload{})
				requireDemoDomainForbidden(t, err)
			},
		},
		{
			name: "DeleteDomain",
			call: func(t *testing.T) {
				t.Helper()
				requireDemoDomainForbidden(t, ti.service.DeleteDomain(demoCtx, &gen.DeleteDomainPayload{}))
			},
		},
	}

	t.Run("methods", func(t *testing.T) {
		t.Parallel()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.call(t)
			})
		}
	})

	t.Cleanup(func() {
		require.Zero(t, ti.temporal.registrationCalls)
		require.Zero(t, ti.temporal.updateCalls)
		require.Zero(t, ti.temporal.reconcileCalls)
		require.Zero(t, ti.temporal.healthCheckCalls)
		require.Zero(t, ti.temporal.deletionCalls)
	})
}

func requireDemoDomainForbidden(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
}
