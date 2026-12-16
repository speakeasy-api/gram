package metamcp_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/meta_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcprepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/metamcp"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remoterepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
)

// TestUpdateMetaMcpServer_EnableChecksRemoteMemberAdmission proves turning a
// disabled gateway back on checks its remote-backed members against the
// plugins that still carry it: a gateway whose member was never approved for
// those plugins' audiences stays disabled.
func TestUpdateMetaMcpServer_EnableChecksRemoteMemberAdmission(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.service.WithDistributionAdmission(admission.NewGuard())
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID, orgID := *ac.ProjectID, ac.ActiveOrganizationID

	gateway, err := ti.service.CreateMetaMcpServer(ctx, &gen.CreateMetaMcpServerPayload{Name: "Retained gateway"})
	require.NoError(t, err)
	gatewayID := uuid.MustParse(gateway.ID)
	remote := remotemcptest.SeedServer(t, ctx, ti.conn, remoterepo.CreateServerParams{
		ID: uuid.Nil, ProjectID: projectID, Name: conv.ToPGText("Remote"), Slug: conv.ToPGText("remote"), TransportType: "streamable-http", Url: "https://mcp.example.test/gateway-member",
	})
	member, err := mcprepo.New(ti.conn).CreateMCPServer(ctx, mcprepo.CreateMCPServerParams{
		ID: uuid.New(), ProjectID: projectID, Name: conv.ToPGText("Remote member"), Slug: conv.ToPGText("remote-member"), EnvironmentID: uuid.NullUUID{}, UserSessionIssuerID: uuid.NullUUID{},
		RemoteMcpServerID: uuid.NullUUID{UUID: remote.ID, Valid: true}, TunneledMcpServerID: uuid.NullUUID{}, ToolsetID: uuid.NullUUID{}, UnproxiedMcpServerID: uuid.NullUUID{}, ToolVariationsGroupID: uuid.NullUUID{},
		Visibility: "private", NetworkAccessMode: pgtype.Text{},
	})
	require.NoError(t, err)
	_, err = metamcprepo.New(ti.conn).CreateMetaMCPMember(ctx, metamcprepo.CreateMetaMCPMemberParams{ProjectID: projectID, MetaMcpServerID: gatewayID, McpServerID: member.ID})
	require.NoError(t, err)
	plugin, err := pluginsrepo.New(ti.conn).CreatePlugin(ctx, pluginsrepo.CreatePluginParams{OrganizationID: orgID, ProjectID: projectID, Name: "Gateway plugin", Slug: "gateway-plugin", Description: pgtype.Text{}})
	require.NoError(t, err)
	_, err = pluginsrepo.New(ti.conn).AddGatewayPluginServer(ctx, pluginsrepo.AddGatewayPluginServerParams{
		PluginID: plugin.ID, ProjectID: projectID, MetaMcpServerID: uuid.NullUUID{UUID: gatewayID, Valid: true}, DisplayName: "Gateway", Policy: "required", SortOrder: 0,
	})
	require.NoError(t, err)
	_, err = pluginsrepo.New(ti.conn).AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{OrganizationID: orgID, PrincipalUrn: "role:developers", InstallMode: "available", PluginID: plugin.ID})
	require.NoError(t, err)

	disabled := types.MetaMcpServerVisibility(metamcp.VisibilityDisabled)
	_, err = ti.service.UpdateMetaMcpServer(ctx, &gen.UpdateMetaMcpServerPayload{ID: gateway.ID, Name: gateway.Name, Visibility: &disabled})
	require.NoError(t, err)
	// The block policy takes effect while the gateway is off.
	_, err = riskrepo.New(ti.conn).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{ID: uuid.New(), ProjectID: projectID, OrganizationID: orgID, Name: "Blocking Shadow MCP", PolicyType: "standard", Sources: []string{shadowmcp.SourceShadowMCP}, PresidioEntities: nil, AnalyzerConfig: nil, PromptInjectionRules: nil, DisabledRules: nil, CustomRuleIds: nil, Enabled: true, Action: "block", AudienceType: "everyone", ShadowMcpDisposition: pgtype.Text{}, AutoName: false, UserMessage: pgtype.Text{}, Prompt: pgtype.Text{}, ModelConfig: nil, Score: pgtype.Float8{}})
	require.NoError(t, err)

	private := types.MetaMcpServerVisibility(metamcp.VisibilityPrivate)
	_, err = ti.service.UpdateMetaMcpServer(ctx, &gen.UpdateMetaMcpServerPayload{ID: gateway.ID, Name: gateway.Name, Visibility: &private})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)

	stored, err := metamcprepo.New(ti.conn).GetMetaMCPServer(ctx, metamcprepo.GetMetaMCPServerParams{ID: gatewayID, OrganizationID: orgID, ProjectID: projectID})
	require.NoError(t, err)
	require.Equal(t, metamcp.VisibilityDisabled, stored.Visibility)
}
