package remotemcp_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestRemoteMCP_DemoOrganizationRefusesOutboundProbes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	demoAC := *authCtx
	demoAC.ActiveOrganizationID = constants.DemoOrganizationID
	demoCtx := authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &demoAC), authz.DemoScopeGrants())

	cases := []struct {
		name string
		call func(t *testing.T)
	}{
		{
			name: "ProbeURL",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.ProbeURL(demoCtx, &gen.ProbeURLPayload{
					URL: "https://mcp.example.com",
				})
				requireDemoProbeForbidden(t, err)
			},
		},
		{
			name: "VerifyURL",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.VerifyURL(demoCtx, &gen.VerifyURLPayload{
					URL: "https://mcp.example.com",
				})
				requireDemoProbeForbidden(t, err)
			},
		},
		{
			name: "DiscoverProtectedResourceMetadata",
			call: func(t *testing.T) {
				t.Helper()
				_, err := ti.service.DiscoverProtectedResourceMetadata(demoCtx, &gen.DiscoverProtectedResourceMetadataPayload{
					RemoteMcpServerID: uuid.NewString(),
				})
				requireDemoProbeForbidden(t, err)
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
}

func requireDemoProbeForbidden(t *testing.T, err error) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
}
