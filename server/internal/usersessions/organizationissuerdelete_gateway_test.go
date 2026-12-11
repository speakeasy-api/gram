package usersessions_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// A gateway in any project of the organization keeps its organization
// sign-in alive, as an MCP server does.
func TestOrganizationIssuerDeleteRefusesWhileGatewaySignsIn(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	issuerID := createOrganizationIssuer(t, ctx, ti, "gateway-delete-guard")
	sibling := seedSiblingProject(t, ctx, ti, "gateway-delete-sibling")

	gateway, err := metamcprepo.New(ti.conn).CreateMetaMCPServer(ctx, metamcprepo.CreateMetaMCPServerParams{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ProjectID:           sibling.projectID,
		Name:                "guarded-gateway",
		UserSessionIssuerID: uuid.NullUUID{UUID: issuerID, Valid: true},
	})
	require.NoError(t, err)

	preflight, err := ti.service.GetIssuerDeletePreflight(ctx, &orggen.GetIssuerDeletePreflightPayload{ID: issuerID.String(), SessionToken: nil})
	require.NoError(t, err)
	require.False(t, preflight.CanDelete)
	require.Len(t, preflight.McpServers, 1)
	require.Equal(t, gateway.ID.String(), preflight.McpServers[0].ID)
	require.Equal(t, "guarded-gateway", preflight.McpServers[0].Name)
	require.Equal(t, sibling.projectID.String(), preflight.McpServers[0].ProjectID)

	err = ti.service.DeleteIssuer(ctx, &orggen.DeleteIssuerPayload{ID: issuerID.String(), SessionToken: nil})
	requireOopsCode(t, err, oops.CodeConflict)

	// The write itself refuses too, so a gateway attached after the preflight
	// still blocks deletion.
	_, err = repo.New(ti.conn).DeleteOrganizationUserSessionIssuer(ctx, repo.DeleteOrganizationUserSessionIssuerParams{ID: issuerID, OrganizationID: authCtx.ActiveOrganizationID})
	require.Error(t, err)
}
