package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func createRemoteServerWithoutIssuer(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.UUID) *types.McpServer {
	t.Helper()

	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, projectID).String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "remote default issuer " + uuid.NewString()[:8],
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	return created
}

func TestCreateMcpServer_RemoteUsesSoleOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	organizationIssuer := testenv.OrganizationIssuerID(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()

	created := createRemoteServerWithoutIssuer(t, ctx, ti, *authCtx.ProjectID)

	require.NotNil(t, created.UserSessionIssuerID)
	require.Equal(t, organizationIssuer, *created.UserSessionIssuerID)
}

func TestCreateMcpServer_TunneledUsesSoleOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	organizationIssuer := testenv.OrganizationIssuerID(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()

	tunneledID := seedTunneledMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:                "tunneled default issuer",
		TunneledMcpServerID: &tunneledID,
		Visibility:          types.McpServerVisibility("private"),
	})
	require.NoError(t, err)

	require.NotNil(t, created.UserSessionIssuerID)
	require.Equal(t, organizationIssuer, *created.UserSessionIssuerID)
}

// liveIssuerCount counts the MCP sign-ins the project can see, so a refused
// request can be shown to have minted none.
func liveIssuerCount(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID uuid.UUID) int {
	t.Helper()

	issuers, err := usersessionsrepo.New(ti.conn).ListUserSessionIssuersByProjectID(ctx, usersessionsrepo.ListUserSessionIssuersByProjectIDParams{
		ProjectID:      projectID,
		OrganizationID: organizationID,
		Cursor:         uuid.NullUUID{},
		LimitValue:     100,
	})
	require.NoError(t, err)
	return len(issuers)
}

// requireRemoteCreateRefused creates a remote server that names no MCP
// sign-in and asserts it is refused with wantMessage and mints none.
func requireRemoteCreateRefused(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID uuid.UUID, wantMessage string) {
	t.Helper()

	before := liveIssuerCount(t, ctx, ti, organizationID, projectID)
	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, projectID).String()
	_, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:              "remote refused " + uuid.NewString()[:8],
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	requireOopsCode(t, err, oops.CodeInvalid)
	require.ErrorContains(t, err, wantMessage)
	require.Equal(t, before, liveIssuerCount(t, ctx, ti, organizationID, projectID), "a refused create mints no MCP sign-in")
}

func TestCreateMcpServer_RefusedWhenOrganizationHasNoIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	testenv.RemoveOrganizationIssuer(t, ctx, ti.conn, authCtx.ActiveOrganizationID)

	requireRemoteCreateRefused(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "needs an organization MCP sign-in")
}

func TestCreateMcpServer_RefusedWhenOrganizationHasSeveralIssuers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	createOrganizationIssuer(t, ctx, ti, authCtx.ActiveOrganizationID)

	requireRemoteCreateRefused(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID, "several organization MCP sign-ins")
}

func TestCreateMcpServer_NamedIssuerWinsOverOrganizationDefault(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	projectIssuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		OrganizationID:     pgtype.Text{String: authCtx.ActiveOrganizationID, Valid: true},
		Slug:               "named-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: 14 * 24 * 60 * 60 * 1_000_000, Valid: true},
	})
	require.NoError(t, err)
	projectIssuerID := projectIssuer.ID.String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:                "named issuer",
		RemoteMcpServerID:   &remoteID,
		UserSessionIssuerID: &projectIssuerID,
		Visibility:          types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	require.Equal(t, projectIssuerID, *created.UserSessionIssuerID)
}

// A toolset-backed server never signs in by default, so the default cannot
// leave a hosted server with an issuer and no upstream decision.
func TestCreateMcpServer_ToolsetBackedGetsNoOrganizationDefault(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	toolsetID := seedToolset(t, ctx, ti.conn, authCtx.ActiveOrganizationID, *authCtx.ProjectID).ID.String()
	created, err := ti.service.CreateMcpServer(ctx, &gen.CreateMcpServerPayload{
		Name:       "toolset no default issuer",
		ToolsetID:  &toolsetID,
		Visibility: types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)
	require.Nil(t, created.UserSessionIssuerID)
}

func TestUpdateMcpServer_SwitchOntoRemoteUsesSoleOrganizationIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	organizationIssuer := testenv.OrganizationIssuerID(t, ctx, ti.conn, authCtx.ActiveOrganizationID).String()

	serverID := createToolsetBackedMcpServer(t, ctx, ti)
	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	updated, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID:                serverID,
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})
	require.NoError(t, err)

	require.NotNil(t, updated.UserSessionIssuerID)
	require.Equal(t, organizationIssuer, *updated.UserSessionIssuerID)
}

func TestUpdateMcpServer_SwitchOntoRemoteRefusedWhenOrganizationHasNoIssuer(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	testenv.RemoveOrganizationIssuer(t, ctx, ti.conn, authCtx.ActiveOrganizationID)

	serverID := createToolsetBackedMcpServer(t, ctx, ti)
	before := liveIssuerCount(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID)
	remoteID := seedRemoteMcpServer(t, ctx, ti.conn, *authCtx.ProjectID).String()
	_, err := ti.service.UpdateMcpServer(ctx, &gen.UpdateMcpServerPayload{
		ID:                serverID,
		RemoteMcpServerID: &remoteID,
		Visibility:        types.McpServerVisibility("disabled"),
	})

	requireOopsCode(t, err, oops.CodeInvalid)
	require.ErrorContains(t, err, "needs an organization MCP sign-in")
	require.Equal(t, before, liveIssuerCount(t, ctx, ti, authCtx.ActiveOrganizationID, *authCtx.ProjectID), "a refused update mints no MCP sign-in")
}
