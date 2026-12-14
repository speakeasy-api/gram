package mcpapproval_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_approval"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpapproval/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestGetRequest_DemoOrganizationOmitsOtherVisitorIdentities(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	const (
		memberID   = "user_demo_member"
		visitorAID = "user_visitor_alpha"
		visitorBID = "user_visitor_beta"
	)
	for _, userID := range []string{memberID, visitorAID, visitorBID} {
		_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
			ID:          userID,
			Email:       userID + "@example.com",
			DisplayName: userID,
			PhotoUrl:    conv.PtrToPGText(nil),
			Admin:       false,
		})
		require.NoError(t, err)
	}
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(memberID),
	})
	require.NoError(t, err)

	projectID := createProject(t, ctx, ti.conn, constants.DemoOrganizationID)
	request, err := ti.repo.UpsertApprovalRequest(ctx, repo.UpsertApprovalRequestParams{
		OrganizationID:            constants.DemoOrganizationID,
		ProjectID:                 projectID,
		TargetKind:                "server_url",
		TargetRaw:                 "https://mcp.example.com/demo",
		TargetKey:                 "https://mcp.example.com/demo",
		ArtifactRef:               pgtype.Text{String: "", Valid: false},
		VersionPinned:             false,
		Status:                    "requested",
		RiskPolicyBypassRequestID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	require.NoError(t, err)

	decisionBy := make(map[string]string, 2)
	reportBy := make(map[string]string, 2)
	for _, userID := range []string{memberID, visitorAID, visitorBID} {
		_, err := ti.repo.UpsertApprovalRequestRequester(ctx, repo.UpsertApprovalRequestRequesterParams{
			OrganizationID:       constants.DemoOrganizationID,
			ProjectID:            projectID,
			McpApprovalRequestID: request.ID,
			UserID:               userID,
			UserEmail:            conv.ToPGText(userID + "@example.com"),
			Note:                 conv.ToPGText("note from " + userID),
		})
		require.NoError(t, err)
	}
	for _, userID := range []string{memberID, visitorAID} {
		decision, err := ti.repo.CreateApprovalDecision(ctx, repo.CreateApprovalDecisionParams{
			OrganizationID:       constants.DemoOrganizationID,
			ProjectID:            projectID,
			McpApprovalRequestID: request.ID,
			Decision:             "denied",
			DecidedBy:            userID,
			Rationale:            pgtype.Text{String: "", Valid: false},
			EvidenceSnapshot:     []byte("{}"),
			EvidenceVersion:      1,
			GrantedPrincipalUrns: []string{"user:" + memberID, "user:" + visitorAID, "user:" + visitorBID, "role:admin"},
			McpResearchReportID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		})
		require.NoError(t, err)
		decisionBy[decision.ID.String()] = userID

		report, err := ti.repo.CreateResearchReport(ctx, repo.CreateResearchReportParams{
			OrganizationID:       constants.DemoOrganizationID,
			ProjectID:            projectID,
			McpApprovalRequestID: request.ID,
			Status:               "completed",
			Report:               []byte(`{"claims":[]}`),
			ReportVersion:        1,
			Model:                pgtype.Text{String: "", Valid: false},
			PromptVersion:        pgtype.Text{String: "", Valid: false},
			RequestedBy:          conv.ToPGText(userID),
			StartedAt:            pgtype.Timestamptz{},
			CompletedAt:          pgtype.Timestamptz{},
			Error:                pgtype.Text{String: "", Valid: false},
		})
		require.NoError(t, err)
		reportBy[report.ID.String()] = userID
	}

	visitorB := *ti.authContext
	visitorB.ActiveOrganizationID = constants.DemoOrganizationID
	visitorB.OrganizationSlug = "acme-demo"
	visitorB.ProjectID = &projectID
	visitorB.UserID = visitorBID
	visitorB.Email = new(visitorBID + "@example.com")
	visitorB.AccountType = "demo"
	visitorBCtx := authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &visitorB), authz.DemoScopeGrants())

	detail, err := ti.service.GetRequest(visitorBCtx, getPayload(request.ID.String()))
	require.NoError(t, err)

	require.Len(t, detail.Requesters, 3)
	requesterByNote := make(map[string]*gen.ApprovalRequester, len(detail.Requesters))
	for _, requester := range detail.Requesters {
		require.NotNil(t, requester.Note)
		requesterByNote[*requester.Note] = requester
	}
	visitorARequester := requesterByNote["note from "+visitorAID]
	require.NotNil(t, visitorARequester)
	require.Empty(t, visitorARequester.UserID)
	require.Nil(t, visitorARequester.UserEmail)
	for _, visibleID := range []string{memberID, visitorBID} {
		requester := requesterByNote["note from "+visibleID]
		require.NotNil(t, requester)
		require.Equal(t, visibleID, requester.UserID)
		require.Equal(t, new(visibleID+"@example.com"), requester.UserEmail)
	}

	require.Len(t, detail.Decisions, 2)
	for _, decision := range detail.Decisions {
		require.Equal(t, []string{"user:" + memberID, "user:" + visitorBID, "role:admin"}, decision.GrantedPrincipalUrns, "another visitor is left out of the granted principals")
		switch decisionBy[decision.ID] {
		case visitorAID:
			require.Empty(t, decision.DecidedBy)
		case memberID:
			require.Equal(t, memberID, decision.DecidedBy)
		default:
			require.Failf(t, "unexpected decision", "decision %s", decision.ID)
		}
	}

	require.Len(t, detail.ResearchReports, 2)
	for _, report := range detail.ResearchReports {
		switch reportBy[report.ID] {
		case visitorAID:
			require.Nil(t, report.RequestedBy)
		case memberID:
			require.Equal(t, new(memberID), report.RequestedBy)
		default:
			require.Failf(t, "unexpected research report", "report %s", report.ID)
		}
	}
}
