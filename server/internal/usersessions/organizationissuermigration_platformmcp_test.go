package usersessions_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

// An issuer that Platform MCP setup created is consolidated like any other.
// The setup record follows its server onto the target and stops claiming the
// issuer as its own, because setup did not create the target.
func TestOrganizationUserSessionIssuerMigrateConsolidatesPlatformMCPSetupIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	projectID := *authCtx.ProjectID

	sourceID := seedIssuer(t, ctx, ti, "platform-setup-source")
	targetID := seedIssuer(t, ctx, ti, "platform-setup-target")

	platform := platformrepo.New(ti.conn)
	registration, err := platform.CreatePlatformMCPCatalogRegistration(ctx, platformrepo.CreatePlatformMCPCatalogRegistrationParams{
		OrganizationID:       authCtx.ActiveOrganizationID,
		ProjectID:            projectID,
		SourceKind:           "catalog",
		CatalogProvider:      "test-provider",
		CatalogReference:     "test-reference-" + uuid.NewString(),
		Status:               "pending",
		ConnectionID:         uuid.NullUUID{},
		ConnectionGeneration: uuid.NullUUID{},
		UserID:               conv.ToPGText(authCtx.UserID),
		ActingSurface:        conv.ToPGText("platform_mcp"),
	})
	require.NoError(t, err)
	_, err = platform.UpdatePlatformMCPCatalogRegistrationComponents(ctx, platformrepo.UpdatePlatformMCPCatalogRegistrationComponentsParams{
		Status:                 "pending",
		RemoteMcpServerID:      uuid.NullUUID{},
		RemoteMcpServerOwned:   false,
		UserSessionIssuerID:    conv.ToNullUUID(sourceID),
		UserSessionIssuerOwned: true,
		McpServerID:            uuid.NullUUID{},
		McpServerOwned:         false,
		McpEndpointID:          uuid.NullUUID{},
		McpEndpointOwned:       false,
		ID:                     registration.ID,
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              projectID,
	})
	require.NoError(t, err)

	preflight, err := ti.service.GetIssuerMigratePreflight(ctx, &orggen.GetIssuerMigratePreflightPayload{SourceID: sourceID.String(), TargetID: targetID.String()})
	require.NoError(t, err)
	require.True(t, preflight.CanMigrate, "a setup-created issuer is not a blocker")

	_, err = ti.service.MigrateIssuer(ctx, confirmedMigratePayload(t, ctx, ti, sourceID.String(), targetID.String()))
	require.NoError(t, err)

	moved, err := platform.GetPlatformMCPCatalogRegistrationByID(ctx, platformrepo.GetPlatformMCPCatalogRegistrationByIDParams{
		ID:             registration.ID,
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      projectID,
	})
	require.NoError(t, err)
	require.Equal(t, conv.ToNullUUID(targetID), moved.UserSessionIssuerID)
	require.False(t, moved.UserSessionIssuerOwned, "setup did not create the target issuer")
}
