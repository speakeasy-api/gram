package metamcp_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/meta_mcp"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestCreateMetaMcpServer_UsesSoleOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgIssuer := testenv.OrganizationIssuerID(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()

	result, err := ti.service.CreateMetaMcpServer(ctx, &gen.CreateMetaMcpServerPayload{Name: "default issuer gateway"})
	require.NoError(t, err)

	require.NotNil(t, result.UserSessionIssuerID)
	require.Equal(t, orgIssuer, *result.UserSessionIssuerID)
}

func TestCreateMetaMcpServer_RefusedWhenOrganizationHasNoIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	testenv.RemoveOrganizationIssuer(t, ctx, ti.conn, authCtx.ActiveOrganizationID)

	_, err := ti.service.CreateMetaMcpServer(ctx, &gen.CreateMetaMcpServerPayload{Name: "no issuer gateway"})

	requireOopsCode(t, err, oops.CodeInvalid)
	require.ErrorContains(t, err, "needs an organization MCP sign-in")
}

func TestCreateMetaMcpServer_RefusedWhenOrganizationHasSeveralIssuers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	seedOrganizationIssuer(t, ctx, ti, authCtx.ActiveOrganizationID)

	_, err := ti.service.CreateMetaMcpServer(ctx, &gen.CreateMetaMcpServerPayload{Name: "several issuers gateway"})

	requireOopsCode(t, err, oops.CodeInvalid)
	require.ErrorContains(t, err, "several organization MCP sign-ins")
}

func TestUpdateMetaMcpServer_IssuerlessGatewayUsesSoleOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgIssuer := testenv.OrganizationIssuerID(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()

	row, err := metamcprepo.New(ti.conn).CreateMetaMCPServer(ctx, metamcprepo.CreateMetaMCPServerParams{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ProjectID:           *authCtx.ProjectID,
		Name:                "issuerless",
		UserSessionIssuerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Visibility:          "private",
	})
	require.NoError(t, err)

	updated, err := ti.service.UpdateMetaMcpServer(ctx, &gen.UpdateMetaMcpServerPayload{ID: row.ID.String(), Name: "issuerless"})
	require.NoError(t, err)

	require.NotNil(t, updated.UserSessionIssuerID)
	require.Equal(t, orgIssuer, *updated.UserSessionIssuerID)
}
