package platformmcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	approvalrepo "github.com/speakeasy-api/gram/server/internal/mcpapproval/repo"
	metarepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	remoterepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestShadowDistributionReadReportsRepairForPluginAndTarget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_shadow_distribution_read")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	inventory, err := platformrepo.New(conn).ListPlatformMCPInventory(ctx, platformrepo.ListPlatformMCPInventoryParams{OrganizationID: principal.OrganizationID, SkipAuthorizationFilter: true, ProjectID: uuid.NullUUID{UUID: project.ID, Valid: true}, LimitValue: 10})
	require.NoError(t, err)
	require.NotEmpty(t, inventory)
	target := inventory[0]
	remote, err := remoterepo.New(conn).GetServerByID(ctx, remoterepo.GetServerByIDParams{ID: target.RemoteMcpServerID.UUID, ProjectID: project.ID})
	require.NoError(t, err)
	remote, err = remoterepo.New(conn).UpdateServer(ctx, remoterepo.UpdateServerParams{Name: pgtype.Text{}, Slug: pgtype.Text{}, TransportType: remote.TransportType, Url: "HTTPS://COHORT.EXAMPLE.TEST:443/?tenant=reviewed#fragment", ID: remote.ID, ProjectID: project.ID})
	require.NoError(t, err)
	canonicalTarget, ok := shadowmcp.CanonicalizeInventoryURL(remote.Url)
	require.True(t, ok)
	require.NotEqual(t, remote.Url, canonicalTarget.CanonicalURL)

	registration, err := platformrepo.New(conn).CreatePlatformMCPCatalogRegistration(ctx, platformrepo.CreatePlatformMCPCatalogRegistrationParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, SourceKind: "remote", CatalogProvider: "direct-remote-url-v1", CatalogReference: remote.Url, Status: "registered", ConnectionID: uuid.NullUUID{}, ConnectionGeneration: uuid.NullUUID{}, UserID: pgtype.Text{}, ActingSurface: pgtype.Text{}})
	require.NoError(t, err)
	_, err = platformrepo.New(conn).UpdatePlatformMCPCatalogRegistrationComponents(ctx, platformrepo.UpdatePlatformMCPCatalogRegistrationComponentsParams{ID: registration.ID, OrganizationID: principal.OrganizationID, ProjectID: project.ID, Status: "registered", RemoteMcpServerID: uuid.NullUUID{UUID: target.RemoteMcpServerID.UUID, Valid: true}, McpServerID: uuid.NullUUID{UUID: target.McpServerID, Valid: true}})
	require.NoError(t, err)
	plugin := seedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Repair", "repair")
	_, err = pluginsrepo.New(conn).AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{PluginID: plugin.ID, McpServerID: uuid.NullUUID{UUID: target.McpServerID, Valid: true}, DisplayName: "Repair target", Policy: "required", SortOrder: 0})
	require.NoError(t, err)
	_, err = pluginsrepo.New(conn).AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{PluginID: plugin.ID, OrganizationID: principal.OrganizationID, PrincipalUrn: "role:developers"})
	require.NoError(t, err)
	_, err = riskrepo.New(conn).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{ID: uuid.New(), ProjectID: project.ID, OrganizationID: principal.OrganizationID, Name: "Blocking Shadow MCP", PolicyType: "standard", Sources: []string{shadowmcp.SourceShadowMCP}, PresidioEntities: nil, AnalyzerConfig: nil, PromptInjectionRules: nil, DisabledRules: nil, CustomRuleIds: nil, Enabled: true, Action: "block", AudienceType: "everyone", ShadowMcpDisposition: pgtype.Text{}, AutoName: false, UserMessage: pgtype.Text{}, Prompt: pgtype.Text{}, ModelConfig: nil, Score: pgtype.Float8{}})
	require.NoError(t, err)

	service := NewShadowDistributionReadService(testenv.NewLogger(t), conn)
	pluginResult := service.ForPlugin(ctx, principal.OrganizationID, project.ID, plugin.ID)
	targetResult := service.ForTarget(ctx, principal.OrganizationID, project.ID, canonicalTarget.CanonicalURL)

	want := admission.MissingAudienceCounts{Everyone: 0, Roles: 1, Groups: 0, Attributes: 0, Users: 0}
	require.Equal(t, DistributionAdmissionRepairRequired, pluginResult.State)
	require.Equal(t, want, pluginResult.MissingAudienceCounts)
	require.True(t, pluginResult.Complete)
	require.Equal(t, DistributionAdmissionRepairRequired, targetResult.State)
	require.Equal(t, want, targetResult.MissingAudienceCounts)
	require.True(t, targetResult.Complete)

	err = testrepo.New(conn).ForceSoftDeletePlatformMCPCatalogRegistrationFixture(ctx, registration.ID)
	require.NoError(t, err)
	targetResult = service.ForTarget(ctx, principal.OrganizationID, project.ID, canonicalTarget.CanonicalURL)
	require.Equal(t, DistributionAdmissionRepairRequired, targetResult.State)
	require.Equal(t, want, targetResult.MissingAudienceCounts)
	require.True(t, targetResult.Complete)

	request, err := approvalrepo.New(conn).UpsertApprovalRequest(ctx, approvalrepo.UpsertApprovalRequestParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, TargetKind: "server_url", TargetRaw: canonicalTarget.CanonicalURL, TargetKey: canonicalTarget.CanonicalURL, ArtifactRef: pgtype.Text{}, VersionPinned: true, Status: "requested", RiskPolicyBypassRequestID: uuid.NullUUID{}})
	require.NoError(t, err)
	_, err = approvalrepo.New(conn).CreateApprovalDecision(ctx, approvalrepo.CreateApprovalDecisionParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, McpApprovalRequestID: request.ID, Decision: "approved", DecidedBy: principal.UserID, Rationale: pgtype.Text{String: "approved for regression test", Valid: true}, EvidenceSnapshot: []byte(`{}`), EvidenceVersion: 1, GrantedPrincipalUrns: []string{"role:developers"}, McpResearchReportID: uuid.NullUUID{}})
	require.NoError(t, err)

	pluginResult = service.ForPlugin(ctx, principal.OrganizationID, project.ID, plugin.ID)
	targetResult = service.ForTarget(ctx, principal.OrganizationID, project.ID, canonicalTarget.CanonicalURL)
	require.Equal(t, DistributionAdmissionCovered, pluginResult.State)
	require.Equal(t, admission.MissingAudienceCounts{}, pluginResult.MissingAudienceCounts)
	require.True(t, pluginResult.Complete)
	require.Equal(t, DistributionAdmissionCovered, targetResult.State)
	require.Equal(t, admission.MissingAudienceCounts{}, targetResult.MissingAudienceCounts)
	require.True(t, targetResult.Complete)

	// Another plugin reaching people the decision does not cover changes the
	// server's standing, but not the standing of the plugin that is covered.
	other := seedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Other", "other")
	_, err = pluginsrepo.New(conn).AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{PluginID: other.ID, McpServerID: uuid.NullUUID{UUID: target.McpServerID, Valid: true}, DisplayName: "Other target", Policy: "required", SortOrder: 0})
	require.NoError(t, err)
	_, err = pluginsrepo.New(conn).AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{PluginID: other.ID, OrganizationID: principal.OrganizationID, PrincipalUrn: "role:support"})
	require.NoError(t, err)
	require.Equal(t, DistributionAdmissionRepairRequired, service.ForTarget(ctx, principal.OrganizationID, project.ID, canonicalTarget.CanonicalURL).State)
	require.Equal(t, DistributionAdmissionCovered, service.ForPluginTarget(ctx, principal.OrganizationID, project.ID, plugin.ID, canonicalTarget.CanonicalURL).State)
	require.Equal(t, DistributionAdmissionRepairRequired, service.ForPluginTarget(ctx, principal.OrganizationID, project.ID, other.ID, canonicalTarget.CanonicalURL).State)
}

func TestShadowDistributionReadGatewayMemberVisibility(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		visibility         string
		direct             bool
		separateLiveServer bool
		want               string
	}{
		{"enabled gateway", "private", false, false, DistributionAdmissionRepairRequired},
		{"disabled gateway only", "disabled", false, false, DistributionAdmissionNotDistributed},
		{"covered live server at same URL", "disabled", true, true, DistributionAdmissionCovered},
		{"retained direct attachment on disabled member", "disabled", true, false, DistributionAdmissionCovered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_shadow_gateway_visibility")
			require.NoError(t, err)
			principal, project := seedRegistrationLifecycle(t, ctx, conn)
			if tc.separateLiveServer {
				seedRegistrationEligibleCohort(t, ctx, conn, project.ID)
			}
			q := platformrepo.New(conn)
			inventory, err := q.ListPlatformMCPInventory(ctx, platformrepo.ListPlatformMCPInventoryParams{OrganizationID: principal.OrganizationID, SkipAuthorizationFilter: true, ProjectID: uuid.NullUUID{UUID: project.ID, Valid: true}, LimitValue: 10})
			require.NoError(t, err)
			require.NotEmpty(t, inventory)
			member := inventory[0].McpServerID
			remote, err := remoterepo.New(conn).GetServerByID(ctx, remoterepo.GetServerByIDParams{ID: inventory[0].RemoteMcpServerID.UUID, ProjectID: project.ID})
			require.NoError(t, err)
			url := remote.Url
			_, err = riskrepo.New(conn).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{ID: uuid.New(), ProjectID: project.ID, OrganizationID: principal.OrganizationID, Name: "Blocking Shadow MCP", PolicyType: "standard", Sources: []string{shadowmcp.SourceShadowMCP}, PresidioEntities: nil, AnalyzerConfig: nil, PromptInjectionRules: nil, DisabledRules: nil, CustomRuleIds: nil, Enabled: true, Action: "block", AudienceType: "everyone", ShadowMcpDisposition: pgtype.Text{}, AutoName: false, UserMessage: pgtype.Text{}, Prompt: pgtype.Text{}, ModelConfig: nil, Score: pgtype.Float8{}})
			require.NoError(t, err)

			request, err := approvalrepo.New(conn).UpsertApprovalRequest(ctx, approvalrepo.UpsertApprovalRequestParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, TargetKind: "server_url", TargetRaw: url, TargetKey: url, ArtifactRef: pgtype.Text{}, VersionPinned: true, Status: "requested", RiskPolicyBypassRequestID: uuid.NullUUID{}})
			require.NoError(t, err)
			_, err = approvalrepo.New(conn).CreateApprovalDecision(ctx, approvalrepo.CreateApprovalDecisionParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, McpApprovalRequestID: request.ID, Decision: "approved", DecidedBy: principal.UserID, Rationale: pgtype.Text{String: "approved for regression test", Valid: true}, EvidenceSnapshot: []byte(`{}`), EvidenceVersion: 1, GrantedPrincipalUrns: []string{"role:developers"}, McpResearchReportID: uuid.NullUUID{}})
			require.NoError(t, err)

			gateways := metarepo.New(conn)
			gateway, err := gateways.CreateMetaMCPServer(ctx, metarepo.CreateMetaMCPServerParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, Name: "Gateway", Visibility: "public", UserSessionIssuerID: uuid.NullUUID{}, NetworkAccessMode: pgtype.Text{String: "public_only", Valid: true}})
			require.NoError(t, err)
			_, err = gateways.CreateMetaMCPMember(ctx, metarepo.CreateMetaMCPMemberParams{ProjectID: project.ID, MetaMcpServerID: gateway.ID, McpServerID: member, SortOrder: 0})
			require.NoError(t, err)
			plugins := pluginsrepo.New(conn)
			indirect := seedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Indirect", "indirect")
			_, err = plugins.AddGatewayPluginServer(ctx, pluginsrepo.AddGatewayPluginServerParams{PluginID: indirect.ID, ProjectID: project.ID, MetaMcpServerID: uuid.NullUUID{UUID: gateway.ID, Valid: true}, DisplayName: "Gateway", Policy: "required", SortOrder: 0})
			require.NoError(t, err)
			_, err = plugins.AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{PluginID: indirect.ID, OrganizationID: principal.OrganizationID, PrincipalUrn: "role:support"})
			require.NoError(t, err)
			if tc.direct {
				server := member
				if tc.separateLiveServer {
					require.Len(t, inventory, 2)
					server = inventory[1].McpServerID
				}
				direct := seedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Direct", "direct")
				_, err = plugins.AddPluginServer(ctx, pluginsrepo.AddPluginServerParams{PluginID: direct.ID, McpServerID: uuid.NullUUID{UUID: server, Valid: true}, DisplayName: "Direct", Policy: "required", SortOrder: 0})
				require.NoError(t, err)
				_, err = plugins.AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{PluginID: direct.ID, OrganizationID: principal.OrganizationID, PrincipalUrn: "role:developers"})
				require.NoError(t, err)
			}
			require.NoError(t, testrepo.New(conn).SetMCPServerVisibilityFixture(ctx, testrepo.SetMCPServerVisibilityFixtureParams{ID: member, ProjectID: project.ID, Visibility: tc.visibility}))
			service := NewShadowDistributionReadService(testenv.NewLogger(t), conn)
			got := service.ForTarget(ctx, principal.OrganizationID, project.ID, url)
			require.Equal(t, tc.want, got.State)
			require.True(t, got.Complete)
			candidates, err := q.ListRemoteAdmissionTargetCandidates(ctx, platformrepo.ListRemoteAdmissionTargetCandidatesParams{OrganizationID: principal.OrganizationID, ProjectID: project.ID, AfterMcpServerID: uuid.NullUUID{}, PageLimit: 10})
			require.NoError(t, err)
			if tc.want == DistributionAdmissionNotDistributed {
				require.Empty(t, candidates)
			} else {
				require.Len(t, candidates, 1)
			}
		})
	}
}
