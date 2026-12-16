package access

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/access"
	plugingen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	approvalrepo "github.com/speakeasy-api/gram/server/internal/mcpapproval/repo"
	endpointrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcprepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remoterepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type recordingApprover struct {
	approved []admission.ApproveDirectRemoteInput
}

// ApproveDirectRemote records the approval the way the approval service does,
// so the guard's re-check sees it.
func (r *recordingApprover) ApproveDirectRemote(ctx context.Context, tx pgx.Tx, input admission.ApproveDirectRemoteInput) error {
	r.approved = append(r.approved, input)
	q := approvalrepo.New(tx)
	request, err := q.UpsertApprovalRequest(ctx, approvalrepo.UpsertApprovalRequestParams{OrganizationID: input.OrganizationID, ProjectID: input.ProjectID, TargetKind: "server_url", TargetRaw: input.CanonicalURL, TargetKey: input.CanonicalURL, ArtifactRef: pgtype.Text{}, VersionPinned: true, Status: "requested", RiskPolicyBypassRequestID: uuid.NullUUID{}})
	if err != nil {
		return fmt.Errorf("record approval request: %w", err)
	}
	_, err = q.CreateApprovalDecision(ctx, approvalrepo.CreateApprovalDecisionParams{OrganizationID: input.OrganizationID, ProjectID: input.ProjectID, McpApprovalRequestID: request.ID, Decision: "approved", DecidedBy: input.ActorUserID, Rationale: pgtype.Text{String: input.Rationale, Valid: true}, EvidenceSnapshot: []byte(`{}`), EvidenceVersion: 1, GrantedPrincipalUrns: input.PrincipalURNs, McpResearchReportID: uuid.NullUUID{}})
	if err != nil {
		return fmt.Errorf("record approval decision: %w", err)
	}
	return nil
}

func newRemoteRoleDeliveryFixture(t *testing.T) (context.Context, *roleDeliveryFixture, uuid.UUID, *recordingApprover) {
	t.Helper()
	ctx, f := newRoleDeliveryFixture(t)
	projectID := *f.ac.ProjectID

	remote := remotemcptest.SeedServer(t, ctx, f.ti.conn, remoterepo.CreateServerParams{
		ID: uuid.Nil, ProjectID: projectID, Name: conv.ToPGText("Remote"), Slug: conv.ToPGText("remote"), TransportType: "streamable-http", Url: "https://mcp.example.test/role-grant",
	})
	serverID := uuid.New()
	_, err := mcprepo.New(f.ti.conn).CreateMCPServer(ctx, mcprepo.CreateMCPServerParams{
		ID: serverID, ProjectID: projectID, Name: conv.ToPGText("Remote MCP"), Slug: conv.ToPGText("remote-mcp"), EnvironmentID: uuid.NullUUID{}, UserSessionIssuerID: uuid.NullUUID{},
		RemoteMcpServerID: uuid.NullUUID{UUID: remote.ID, Valid: true}, TunneledMcpServerID: uuid.NullUUID{}, ToolsetID: uuid.NullUUID{}, UnproxiedMcpServerID: uuid.NullUUID{}, ToolVariationsGroupID: uuid.NullUUID{},
		Visibility: "private", NetworkAccessMode: pgtype.Text{},
	})
	require.NoError(t, err)
	_, err = endpointrepo.New(f.ti.conn).CreateMCPEndpoint(ctx, endpointrepo.CreateMCPEndpointParams{ProjectID: projectID, McpServerID: uuid.NullUUID{UUID: serverID, Valid: true}, Slug: "remote-endpoint"})
	require.NoError(t, err)
	_, err = riskrepo.New(f.ti.conn).CreateRiskPolicy(ctx, riskrepo.CreateRiskPolicyParams{ID: uuid.New(), ProjectID: projectID, OrganizationID: f.ac.ActiveOrganizationID, Name: "Blocking Shadow MCP", PolicyType: "standard", Sources: []string{shadowmcp.SourceShadowMCP}, PresidioEntities: nil, AnalyzerConfig: nil, PromptInjectionRules: nil, DisabledRules: nil, CustomRuleIds: nil, Enabled: true, Action: "block", AudienceType: "everyone", ShadowMcpDisposition: pgtype.Text{}, AutoName: false, UserMessage: pgtype.Text{}, Prompt: pgtype.Text{}, ModelConfig: nil, Score: pgtype.Float8{}})
	require.NoError(t, err)

	approver := &recordingApprover{}
	f.ti.service.roleMgr = NewRoleManager(testenv.NewLogger(t), f.ti.conn, f.ti.roles, f.ti.service.audit, plugins.PublicationRequests{Enabled: true}, admission.NewGuard().WithApprover(approver)).
		WithPluginPublisher(f.signals).
		WithAdministratorAuthorization(f.ti.service.authz)
	return ctx, f, serverID, approver
}

// TestService_UpdateRole_AdministratorGrantRecordsShadowMCPApproval proves an
// organization administrator's grant that delivers a remote-backed server to a
// role plugin under a Shadow MCP block policy is recorded as the approval, as
// the administrator's other exposure writes are, instead of being refused.
func TestService_UpdateRole_AdministratorGrantRecordsShadowMCPApproval(t *testing.T) {
	t.Parallel()
	ctx, f, serverID, approver := newRemoteRoleDeliveryFixture(t)

	_, err := f.ti.service.UpdateRole(ctx, &gen.UpdateRolePayload{ID: f.roleID, AddGrants: []*gen.RoleGrant{{
		Scope: string(authz.ScopeMCPConnect), Selectors: []*gen.Selector{{ResourceKind: "mcp", ResourceID: serverID.String()}},
	}}})
	require.NoError(t, err)

	require.Len(t, approver.approved, 1)
	require.Equal(t, []string{"role:organization:" + f.roleID}, approver.approved[0].PrincipalURNs)
	got, err := f.pluginService.GetPlugin(ctx, &plugingen.GetPluginPayload{ID: f.plugin.ID})
	require.NoError(t, err)
	require.Len(t, got.Servers, 1)
	require.Equal(t, serverID.String(), *got.Servers[0].McpServerID)
}

func TestAdministratorGrantDoesNotApproveOtherPluginRoles(t *testing.T) {
	t.Parallel()
	ctx, f, serverID, approver := newRemoteRoleDeliveryFixture(t)
	otherID := seedRole(t, ctx, f.ti.conn, f.ac.ActiveOrganizationID, mockRole("role_backup", "Backup", "backup", ""))
	role, other := "role:organization:"+f.roleID, "role:organization:"+otherID
	_, err := f.pluginService.SetPluginAssignments(ctx, &plugingen.SetPluginAssignmentsPayload{
		PluginID: f.plugin.ID, PrincipalUrns: []string{role, other},
	})
	require.NoError(t, err)

	var conflict *oops.ShareableError
	version := currentAudienceVersion(t, ctx, f.ti, serverID.String())
	_, err = f.ti.service.UpdateRole(ctx, &gen.UpdateRolePayload{ID: f.roleID, AddGrants: []*gen.RoleGrant{{
		Scope: string(authz.ScopeMCPConnect), Selectors: []*gen.Selector{{ResourceKind: "mcp", ResourceID: serverID.String()}},
	}}})
	require.ErrorIs(t, err, admission.ErrApprovalRequired)
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, oops.CodeConflict, conflict.Code)
	require.Empty(t, approver.approved)
	f.read(t, ctx, 0)
	require.Equal(t, version, currentAudienceVersion(t, ctx, f.ti, serverID.String()))

	// A view grant for the second role is not approval to use the server.
	payload := &gen.SetResourceAudiencePayload{
		ResourceKind: "mcp", ResourceID: serverID.String(), ExpectedVersion: version,
		Entries: []*gen.SetResourceAudienceEntry{{PrincipalUrn: role, Level: "use"}, {PrincipalUrn: other, Level: "view"}},
	}
	_, err = f.ti.service.SetResourceAudience(ctx, payload)
	require.ErrorIs(t, err, admission.ErrApprovalRequired)
	require.ErrorAs(t, err, &conflict)
	require.Equal(t, oops.CodeConflict, conflict.Code)
	require.Empty(t, approver.approved)
	f.read(t, ctx, 0)

	// Explicitly granting both roles in one write covers the whole plugin.
	payload.Entries[1].Level = "use"
	_, err = f.ti.service.SetResourceAudience(ctx, payload)
	require.NoError(t, err)
	require.Len(t, approver.approved, 1)
	require.ElementsMatch(t, []string{role, other}, approver.approved[0].PrincipalURNs)
	f.read(t, ctx, 1)
}

func TestSetResourceAudienceApprovesOnlyFreshEffectiveUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                       string
		retained, blocked, restore bool
	}{
		{name: "unchanged use", retained: true},
		{name: "use overridden by a server block", blocked: true},
		{name: "removing a block restores inherited use", restore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, f, serverID, approver := newRemoteRoleDeliveryFixture(t)
			org := f.ac.ActiveOrganizationID
			otherID := seedRole(t, ctx, f.ti.conn, org, mockRole("role_backup", "Backup", "backup", ""))
			role, other := "role:organization:"+f.roleID, "role:organization:"+otherID
			_, err := f.pluginService.SetPluginAssignments(ctx, &plugingen.SetPluginAssignmentsPayload{
				PluginID: f.plugin.ID, PrincipalUrns: []string{role, other},
			})
			require.NoError(t, err)
			principal, err := urn.ParsePrincipal(other)
			require.NoError(t, err)
			entries := []*gen.SetResourceAudienceEntry{{PrincipalUrn: role, Level: "use"}}
			if tc.restore {
				seedGrant(t, ctx, f.ti.conn, org, principal, authz.ScopeMCPConnect, authz.WildcardResource)
				seedGrant(t, ctx, f.ti.conn, org, principal, authz.ScopeMCPBlockedConnect, serverID.String())
			} else {
				entries = append(entries, &gen.SetResourceAudienceEntry{PrincipalUrn: other, Level: "use"})
				if tc.retained {
					seedGrant(t, ctx, f.ti.conn, org, principal, authz.ScopeMCPConnect, serverID.String())
				}
				if tc.blocked {
					entries = append(entries, &gen.SetResourceAudienceEntry{PrincipalUrn: other, Level: "blocked"})
				}
			}
			version := currentAudienceVersion(t, ctx, f.ti, serverID.String())
			_, err = f.ti.service.SetResourceAudience(ctx, &gen.SetResourceAudiencePayload{
				ResourceKind: "mcp", ResourceID: serverID.String(), ExpectedVersion: version, Entries: entries,
			})
			if tc.restore {
				require.NoError(t, err)
				require.Len(t, approver.approved, 1)
				require.ElementsMatch(t, []string{role, other}, approver.approved[0].PrincipalURNs)
				f.read(t, ctx, 1)
				return
			}
			require.ErrorIs(t, err, admission.ErrApprovalRequired)
			require.Empty(t, approver.approved)
			f.read(t, ctx, 0)
			require.Equal(t, version, currentAudienceVersion(t, ctx, f.ti, serverID.String()))
		})
	}
}
