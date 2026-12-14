package platformmcp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/demoprivacy"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

const (
	demoVisitorA      = "visitor-a"
	demoVisitorAEmail = "visitor.a@example.com"
	demoVisitorB      = "visitor-b"
	demoVisitorBEmail = "visitor.b@example.com"
	demoMember        = "member-1"
	demoMemberEmail   = "member.one@demo.example"
)

// demoPrincipal acts in the demo organization as visitor A.
func demoPrincipal() Principal {
	principal := testPrincipal()
	principal.UserID = demoVisitorA
	principal.OrganizationID = constants.DemoOrganizationID
	return principal
}

// demoTestRule shows visitor A and the member, and hides everyone else.
func demoTestRule(context.Context, Principal) (*demoprivacy.Visibility, error) {
	return demoprivacy.NewForTest(demoVisitorA, demoVisitorAEmail, demoMember, demoMemberEmail), nil
}

func TestLoadDemoRule_AppliesOnlyInTheDemoOrganization(t *testing.T) {
	t.Parallel()

	rule, err := loadDemoRule(t.Context(), nil, testPrincipal())
	require.NoError(t, err)
	require.False(t, rule.Active())

	_, err = loadDemoRule(t.Context(), nil, demoPrincipal())
	require.ErrorIs(t, err, ErrUnavailable, "a demo read without the rule fails closed")

	rule, err = loadDemoRule(t.Context(), demoTestRule, demoPrincipal())
	require.NoError(t, err)
	require.True(t, rule.Hides(demoVisitorBEmail))
	require.False(t, rule.Hides(demoMemberEmail))
}

func TestSearchUsers_DemoOrganizationOmitsOtherVisitors(t *testing.T) {
	t.Parallel()

	rows := []telemetryrepo.UserSummary{
		userSummaryRow(demoVisitorBEmail, demoVisitorBEmail, 2, 0),
		userSummaryRow(demoMemberEmail, demoMemberEmail, 3, 1),
		userSummaryRow(demoVisitorAEmail, demoVisitorAEmail, 1, 0),
		userSummaryRow(demoVisitorB, "", 1, 0),
	}
	reader := &recordingUserSearchReader{rows: rows}
	service := newUserSearchService(t, reader, &recordingUserSearchAuditor{}, stubIdentityGate{org: ""})
	service.demoRule = demoTestRule
	principal := demoPrincipal()

	output, err := service.SearchUsers(t.Context(), principal, SearchUsersInput{ProjectID: userSearchTestProject, Query: "example", UserType: "", Window: "", Limit: 0, Cursor: ""})
	require.NoError(t, err)
	require.Len(t, output.Users, 2)

	scope := projectUserScope(userSearchTestProject)
	subjects := make([]string, 0, len(output.Users))
	for _, user := range output.Users {
		subject, err := service.references.DecodeScoped(user.UserReference, principal, subjectKindUser, scope, userSearchTestNow)
		require.NoError(t, err)
		subjects = append(subjects, subject)
	}
	require.ElementsMatch(t, []string{
		FormatSubjectIdentity(SubjectIdentityEmail, demoMemberEmail),
		FormatSubjectIdentity(SubjectIdentityEmail, demoVisitorAEmail),
	}, subjects)
}

func TestGetUserMetricsSummary_DemoOrganizationRefusesReferencesToOtherVisitors(t *testing.T) {
	t.Parallel()

	reader := &recordingUserSearchReader{}
	service := newUserSearchService(t, reader, &recordingUserSearchAuditor{}, stubIdentityGate{org: ""})
	service.demoRule = demoTestRule
	principal := demoPrincipal()
	scope := projectUserScope(userSearchTestProject)

	hidden, err := service.references.EncodeScoped(principal, subjectKindUser, scope, FormatSubjectIdentity(SubjectIdentityEmail, demoVisitorBEmail), userSearchTestNow)
	require.NoError(t, err)
	_, err = service.GetUserMetricsSummary(t.Context(), principal, GetUserMetricsSummaryInput{ProjectID: userSearchTestProject, UserReference: hidden})
	require.ErrorIs(t, err, ErrSubjectReferenceNotFound)
	require.Empty(t, reader.metricsParams, "nothing is read about a hidden person")

	member, err := service.references.EncodeScoped(principal, subjectKindUser, scope, FormatSubjectIdentity(SubjectIdentityEmail, demoMemberEmail), userSearchTestNow)
	require.NoError(t, err)
	_, err = service.GetUserMetricsSummary(t.Context(), principal, GetUserMetricsSummaryInput{ProjectID: userSearchTestProject, UserReference: member})
	require.NoError(t, err)
	require.Len(t, reader.metricsParams, 1)
}

func TestSearchToolCalls_DemoOrganizationHidesOtherVisitorsIdentity(t *testing.T) {
	t.Parallel()

	reader := &recordingToolCallSearchReader{rows: []telemetryrepo.ToolUsageTraceSummary{
		toolCallSearchRow("call-b", toolCallSearchTestNow.Add(-time.Minute), "email", demoVisitorBEmail, 200),
		toolCallSearchRow("call-member", toolCallSearchTestNow.Add(-2*time.Minute), "email", demoMemberEmail, 200),
	}}
	service := newToolCallSearchService(t, reader, &recordingDrilldownAuditor{})
	service.demoRule = demoTestRule
	principal := demoPrincipal()

	output, err := service.SearchToolCalls(t.Context(), principal, SearchToolCallsInput{ProjectID: toolCallSearchTestProject})
	require.NoError(t, err)
	require.Len(t, output.Calls, 2)
	require.Equal(t, toolCallUserKindPerson, output.Calls[0].UserKind)
	require.Empty(t, output.Calls[0].MaskedIdentity)
	require.Empty(t, output.Calls[0].UserReference)
	require.Equal(t, maskSubject(demoMemberEmail), output.Calls[1].MaskedIdentity)
	require.NotEmpty(t, output.Calls[1].UserReference)

	hidden, err := service.references.EncodeScoped(principal, subjectKindUser, toolCallSearchUserScope(toolCallSearchTestProject), FormatSubjectIdentity(SubjectIdentityEmail, demoVisitorBEmail), toolCallSearchTestNow)
	require.NoError(t, err)
	_, err = service.SearchToolCalls(t.Context(), principal, SearchToolCallsInput{ProjectID: toolCallSearchTestProject, UserReference: hidden})
	require.ErrorIs(t, err, ErrSubjectReferenceNotFound)
}

func TestChatSummary_DemoOrganizationHidesOtherVisitorsIdentity(t *testing.T) {
	t.Parallel()

	service, project := newChatMetadataService(t, &recordingChatReader{}, allowBudget())
	principal := demoPrincipal()
	list := chatList{projectID: project.ID, now: time.Now()}
	rule, err := demoTestRule(t.Context(), principal)
	require.NoError(t, err)

	row := chatrepo.ListChatsRow{ID: uuid.New(), UserID: pgtype.Text{String: demoVisitorB, Valid: true}, AccountEmail: demoVisitorBEmail}
	summary, err := service.chatSummary(principal, list, row, 0, rule)
	require.NoError(t, err)
	require.Empty(t, summary.MaskedIdentity)
	require.Empty(t, summary.UserReference)

	row = chatrepo.ListChatsRow{ID: uuid.New(), UserID: pgtype.Text{String: demoMember, Valid: true}}
	summary, err = service.chatSummary(principal, list, row, 0, rule)
	require.NoError(t, err)
	require.Equal(t, maskSubject(demoMember), summary.MaskedIdentity)
	require.NotEmpty(t, summary.UserReference)

	hidden, err := service.references.EncodeScoped(principal, subjectKindUser, chatListUserScope(project.ID), FormatSubjectIdentity(SubjectIdentityUser, demoVisitorB), list.now)
	require.NoError(t, err)
	_, _, err = service.chatListUserFilter(principal, rule, hidden, &list)
	require.ErrorIs(t, err, ErrSubjectReferenceNotFound)
}

func TestRiskFindingList_DemoOrganizationHidesOtherVisitors(t *testing.T) {
	t.Parallel()

	f := newFindingListFixture(t)
	f.service.demoRule = demoTestRule
	for i := range f.policyReader.rows {
		if f.policyReader.rows[i].OrganizationID == "<ORG_ID>" {
			f.policyReader.rows[i].OrganizationID = constants.DemoOrganizationID
		}
	}
	f.clickhouse.rows[0].UserID = demoVisitorB
	f.clickhouse.rows[0].ExternalUserID = demoVisitorBEmail
	f.clickhouse.rows[1].UserID = demoMember
	principal := demoPrincipal()

	out, err := f.service.List(t.Context(), principal, ListRiskFindingPageInput{Limit: 10})
	require.NoError(t, err)
	require.Len(t, out.Findings, 2)
	require.Empty(t, out.Findings[0].UserReference)
	require.Equal(t, riskUserReference(f.service.cursor.key, constants.DemoOrganizationID, demoMember), out.Findings[1].UserReference)
	encoded, err := json.Marshal(out)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), demoVisitorB)

	calls := len(f.clickhouse.list)
	out, err = f.service.List(t.Context(), principal, ListRiskFindingPageInput{Limit: 10, UserID: demoVisitorB})
	require.NoError(t, err)
	require.Empty(t, out.Findings)
	require.Len(t, f.clickhouse.list, calls, "a filter on a hidden person reads nothing")

	out, err = f.service.List(t.Context(), principal, ListRiskFindingPageInput{Limit: 10, UserID: "member"})
	require.NoError(t, err)
	for _, finding := range out.Findings {
		require.NotEmpty(t, finding.UserReference, "a substring filter never returns a hidden person's finding")
	}
}
