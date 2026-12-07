package productfeatures_test

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/features"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// GetProductFeatures exposes device_agent as a member-readable signal derived
// from device-agent sync activity: false until a device has polled
// agent.getPlugins for the org, then true.
func TestProductFeaturesService_GetProductFeatures_DeviceAgent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProductFeaturesService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	orgID := authCtx.ActiveOrganizationID

	res, err := ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.False(t, res.DeviceAgent, "no device has synced yet")

	// device_agent_syncs FK-references organization_metadata, so seed the org
	// row before recording a sync.
	_, err = orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Device Agent Test Org",
		Slug:        "device-agent-test-" + orgID[:8],
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)
	require.NoError(t, agentrepo.New(ti.conn).UpsertDeviceAgentSync(ctx, agentrepo.UpsertDeviceAgentSyncParams{
		OrganizationID: orgID,
		Email:          "dev@example.com",
	}))

	res, err = ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.True(t, res.DeviceAgent, "a device has synced")
}

func TestProductFeaturesService_PlatformMCP(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestProductFeaturesService(t)

	res, err := ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.False(t, res.PlatformMcpEnabled)

	require.NoError(t, ti.service.SetProductFeature(ctx, &gen.SetProductFeaturePayload{
		OrganizationID: requestedOrganizationID(ctx),
		FeatureName:    gen.ProductFeatureName(productfeatures.FeaturePlatformMCP),
		Enabled:        true,
	}))
	res, err = ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.True(t, res.PlatformMcpEnabled)
}

func TestProductFeaturesService_SkillCaptureMetadataOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestProductFeaturesService(t)

	res, err := ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.False(t, res.SkillCaptureMetadataOnly)
	require.NoError(t, ti.service.SetProductFeature(ctx, &gen.SetProductFeaturePayload{
		OrganizationID: requestedOrganizationID(ctx),
		FeatureName:    gen.ProductFeatureName(productfeatures.FeatureSkillCaptureMetadataOnly),
		Enabled:        true,
	}))
	res, err = ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.True(t, res.SkillCaptureMetadataOnly)
}

// GetProductFeatures reports the organization's upstream auth enforcement
// state for members, though only the admin enforcement endpoint changes it.
func TestProductFeaturesService_GetProductFeatures_UpstreamAuthEnforced(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProductFeaturesService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	res, err := ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.NotNil(t, res.UpstreamAuthEnforced)
	require.False(t, *res.UpstreamAuthEnforced)

	require.NoError(t, ti.client.SetFeatureEnabled(ctx, authCtx.ActiveOrganizationID, productfeatures.FeatureUpstreamAuthEnforced, true))

	res, err = ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.NotNil(t, res.UpstreamAuthEnforced)
	require.True(t, *res.UpstreamAuthEnforced)
}

// assistants_available reports the deployment's assistant runtime, the same
// for every organization.
func TestProductFeaturesService_GetProductFeatures_AssistantsAvailable(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProductFeaturesService(t)
	res, err := ti.service.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.NotNil(t, res.AssistantsAvailable)
	require.True(t, *res.AssistantsAvailable)

	logger := testenv.NewLogger(t)
	authzEngine := authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	disabled := productfeatures.NewService(logger, testenv.NewTracerProvider(t), ti.conn, ti.sessionManager, ti.redisClient, authzEngine, audit.NewLogger(), productfeatures.DeploymentCapabilities{AssistantsAvailable: false, FunctionsAvailable: true})
	res, err = disabled.GetProductFeatures(ctx, &gen.GetProductFeaturesPayload{
		OrganizationID: requestedOrganizationID(ctx)})
	require.NoError(t, err)
	require.NotNil(t, res.AssistantsAvailable)
	require.False(t, *res.AssistantsAvailable)
	require.False(t, res.CustomModelKeysEnabled, "deprecated compatibility field stays false")
}
