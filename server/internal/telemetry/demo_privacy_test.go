package telemetry_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/telemetry"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	telemetryRepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// demoPerson is one identity in the demo organization fixture.
type demoPerson struct {
	userID string
	email  string
}

var (
	demoMember   = demoPerson{userID: "user_demo_member", email: "member@demo.example"}
	demoVisitorA = demoPerson{userID: "user_visitor_alpha", email: "visitor-a@example.com"}
	demoVisitorB = demoPerson{userID: "user_visitor_beta", email: "visitor-b@example.com"}
)

// seedDemoIdentityTelemetry makes the test project act in the demo
// organization as visitor A, with one member, and writes one tool call for the
// member, visitor A and visitor B.
func seedDemoIdentityTelemetry(t *testing.T, ctx context.Context, ti *testInstance, now time.Time) context.Context {
	t.Helper()

	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)
	for _, p := range []demoPerson{demoMember, demoVisitorA, demoVisitorB} {
		_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
			ID:          p.userID,
			Email:       p.email,
			DisplayName: p.userID,
			PhotoUrl:    conv.ToPGTextEmpty(""),
			Admin:       false,
		})
		require.NoError(t, err)
	}
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(demoMember.userID),
	})
	require.NoError(t, err)

	for i, p := range []demoPerson{demoMember, demoVisitorA, demoVisitorB} {
		insertDemoIdentityToolCall(t, ctx, ti, now.Add(-time.Duration(i+1)*time.Minute), p)
	}

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	visitorA := *authCtx
	visitorA.ActiveOrganizationID = constants.DemoOrganizationID
	visitorA.OrganizationSlug = "acme-demo"
	visitorA.UserID = demoVisitorA.userID
	visitorA.Email = new(demoVisitorA.email)
	visitorA.ExternalUserID = ""
	return contextvalues.SetAuthContext(ctx, &visitorA)
}

func insertDemoIdentityToolCall(t *testing.T, ctx context.Context, ti *testInstance, at time.Time, p demoPerson) {
	t.Helper()

	chatID := uuid.NewString()
	attrs := map[string]any{
		"gram.event.source":            "hosted",
		"gram.tool.name":               "list_pets",
		"gram.toolset.slug":            "petstore",
		"http.response.status_code":    200,
		"http.server.request.duration": 0.05,
		"gen_ai.tool.call.id":          uuid.NewString(),
		"gen_ai.conversation.id":       chatID,
		"user.id":                      p.userID,
		"user.email":                   p.email,
		"gram.external_user.id":        p.email,
		"gram.auth.user_id":            p.userID,
		"gram.chat.participant_list":   p.email + ", assistant",
	}
	attrsJSON, err := json.Marshal(attrs)
	require.NoError(t, err)

	// trace_id is FixedString(32): the tool usage readers read the
	// trace_summaries view, which keys on it.
	traceID := strings.ReplaceAll(uuid.NewString(), "-", "")
	spanID := uuid.NewString()[:16]
	err = ti.chClient.InsertTelemetryLogsSync(ctx, []telemetryRepo.InsertTelemetryLogParams{{
		ID:                   uuid.NewString(),
		TimeUnixNano:         at.UnixNano(),
		ObservedTimeUnixNano: at.UnixNano(),
		SeverityText:         nil,
		Body:                 "hosted tool event",
		TraceID:              &traceID,
		SpanID:               &spanID,
		Attributes:           string(attrsJSON),
		ResourceAttributes:   "{}",
		GramProjectID:        ti.projectID,
		GramDeploymentID:     nil,
		GramFunctionID:       nil,
		GramURN:              "tools:http:petstore:list_pets",
		ServiceName:          "gram-http-gateway",
		ServiceVersion:       nil,
		GramChatID:           &chatID,
	}})
	require.NoError(t, err)
}

// requireOnlyVisibleIdentities asserts that a response names visitor A and the
// member and never visitor B.
func requireOnlyVisibleIdentities(t *testing.T, res any) {
	t.Helper()

	body := responseBody(t, res)
	require.NotContains(t, body, demoVisitorB.userID)
	require.NotContains(t, body, demoVisitorB.email)
}

// responseBody renders a response, field names included, for identity checks.
func responseBody(t *testing.T, res any) string {
	t.Helper()

	body, err := json.Marshal(res)
	require.NoError(t, err)
	return string(body)
}

func demoWindow(now time.Time) (string, string) {
	return now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
}

func TestDemoOrganization_SearchLogsOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	now := time.Now().UTC()
	visitorCtx := seedDemoIdentityTelemetry(t, ctx, ti, now)
	from, to := demoWindow(now)

	res, err := ti.service.SearchLogs(visitorCtx, &gen.SearchLogsPayload{From: &from, To: &to, Limit: 50, Sort: "desc"})
	require.NoError(t, err)
	require.Len(t, res.Logs, 3)
	requireOnlyVisibleIdentities(t, res)

	body := responseBody(t, res)
	require.Contains(t, body, demoVisitorA.email)
	require.Contains(t, body, demoMember.email)

	filtered, err := ti.service.SearchLogs(visitorCtx, &gen.SearchLogsPayload{
		From:   &from,
		To:     &to,
		Filter: &gen.SearchLogsFilter{UserID: new(demoVisitorB.userID)},
		Limit:  50,
		Sort:   "desc",
	})
	require.NoError(t, err)
	require.Empty(t, filtered.Logs)

	byAttribute, err := ti.service.SearchLogs(visitorCtx, &gen.SearchLogsPayload{
		From:    &from,
		To:      &to,
		Filters: []*gen.LogFilter{{Path: "user.email", Operator: "eq", Values: []string{demoVisitorB.email}}},
		Limit:   50,
		Sort:    "desc",
	})
	require.NoError(t, err)
	require.Empty(t, byAttribute.Logs)

	// A filter on an attribute that is not an identity key still cannot test
	// a hidden person's email against the stored value.
	byOtherAttribute, err := ti.service.SearchLogs(visitorCtx, &gen.SearchLogsPayload{
		From:    &from,
		To:      &to,
		Filters: []*gen.LogFilter{{Path: "gram.chat.participant_list", Operator: "contains", Values: []string{demoVisitorB.email}}},
		Limit:   50,
		Sort:    "desc",
	})
	require.NoError(t, err)
	require.Empty(t, byOtherAttribute.Logs)

	byFragment, err := ti.service.SearchLogs(visitorCtx, &gen.SearchLogsPayload{
		From:    &from,
		To:      &to,
		Filters: []*gen.LogFilter{{Path: "gram.chat.participant_list", Operator: "contains", Values: []string{"visitor-b"}}},
		Limit:   50,
		Sort:    "desc",
	})
	require.NoError(t, err)
	require.Empty(t, byFragment.Logs)
}

func TestDemoOrganization_SearchChatsOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	now := time.Now().UTC()
	visitorCtx := seedDemoIdentityTelemetry(t, ctx, ti, now)
	from, to := demoWindow(now)

	res, err := ti.service.SearchChats(visitorCtx, &gen.SearchChatsPayload{
		Filter: &gen.SearchChatsFilter{From: &from, To: &to},
		Limit:  50,
		Sort:   "desc",
	})
	require.NoError(t, err)
	require.Len(t, res.Chats, 3)
	requireOnlyVisibleIdentities(t, res)

	filtered, err := ti.service.SearchChats(visitorCtx, &gen.SearchChatsPayload{
		Filter: &gen.SearchChatsFilter{From: &from, To: &to, UserID: new(demoVisitorB.userID)},
		Limit:  50,
		Sort:   "desc",
	})
	require.NoError(t, err)
	require.Empty(t, filtered.Chats)
}

func TestDemoOrganization_SearchUsersOmitsOtherVisitor(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	now := time.Now().UTC()
	visitorCtx := seedDemoIdentityTelemetry(t, ctx, ti, now)
	from, to := demoWindow(now)

	for _, userType := range []string{"internal", "external"} {
		res, err := ti.service.SearchUsers(visitorCtx, &gen.SearchUsersPayload{
			Filter:   &gen.SearchUsersFilter{From: from, To: to},
			UserType: userType,
			Limit:    50,
			Sort:     "desc",
		})
		require.NoError(t, err)
		require.Len(t, res.Users, 2, "user type %s", userType)
		requireOnlyVisibleIdentities(t, res)
	}

	// Hidden people take no place in a page, so paging one user at a time
	// walks the visible people only and no cursor marks a hidden boundary.
	for _, userType := range []string{"internal", "external"} {
		var cursor *string
		var paged []string
		for range 4 {
			page, err := ti.service.SearchUsers(visitorCtx, &gen.SearchUsersPayload{
				Filter:   &gen.SearchUsersFilter{From: from, To: to},
				UserType: userType,
				Cursor:   cursor,
				Limit:    1,
				Sort:     "desc",
			})
			require.NoError(t, err)
			requireOnlyVisibleIdentities(t, page)
			for _, u := range page.Users {
				paged = append(paged, u.UserID)
			}
			if page.NextCursor == nil {
				break
			}
			cursor = page.NextCursor
		}
		require.Len(t, paged, 2, "user type %s", userType)
	}

	filtered, err := ti.service.SearchUsers(visitorCtx, &gen.SearchUsersPayload{
		Filter:   &gen.SearchUsersFilter{From: from, To: to, UserIds: []string{demoVisitorB.email}},
		UserType: "internal",
		Limit:    50,
		Sort:     "desc",
	})
	require.NoError(t, err)
	require.Empty(t, filtered.Users)
}

func TestDemoOrganization_ListFilterOptionsOmitsOtherVisitor(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	now := time.Now().UTC()
	visitorCtx := seedDemoIdentityTelemetry(t, ctx, ti, now)
	from, to := demoWindow(now)

	for _, filterType := range []string{"user", "internal_user"} {
		res, err := ti.service.ListFilterOptions(visitorCtx, &gen.ListFilterOptionsPayload{From: from, To: to, FilterType: filterType})
		require.NoError(t, err)
		require.Len(t, res.Options, 2, "filter type %s", filterType)
		requireOnlyVisibleIdentities(t, res)
	}
}

func TestDemoOrganization_ToolUsageOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	now := time.Now().UTC()
	visitorCtx := seedDemoIdentityTelemetry(t, ctx, ti, now)
	from, to := demoWindow(now)

	summary, err := ti.service.GetToolUsageSummary(visitorCtx, &gen.GetToolUsageSummaryPayload{From: from, To: to})
	require.NoError(t, err)
	require.Equal(t, int64(3), summary.Totals.EventCount)
	require.Len(t, summary.Users, 2)
	requireOnlyVisibleIdentities(t, summary)

	users, err := ti.service.GetToolUsageUsers(visitorCtx, &gen.GetToolUsageUsersPayload{From: from, To: to})
	require.NoError(t, err)
	require.Len(t, users.Users, 2)
	requireOnlyVisibleIdentities(t, users)

	options, err := ti.service.GetToolUsageFilterOptions(visitorCtx, &gen.GetToolUsageFilterOptionsPayload{From: from, To: to})
	require.NoError(t, err)
	require.Len(t, options.Users, 2)
	requireOnlyVisibleIdentities(t, options)

	traces, err := ti.service.ListToolUsageTraces(visitorCtx, &gen.ListToolUsageTracesPayload{From: from, To: to, Limit: 50, Sort: "desc"})
	require.NoError(t, err)
	require.Len(t, traces.Traces, 3)
	requireOnlyVisibleIdentities(t, traces)

	filtered, err := ti.service.ListToolUsageTraces(visitorCtx, &gen.ListToolUsageTracesPayload{
		From:        from,
		To:          to,
		UserFilters: []*gen.ToolUsageUserFilter{{Kind: "email", Key: demoVisitorB.email}},
		Limit:       50,
		Sort:        "desc",
	})
	require.NoError(t, err)
	require.Empty(t, filtered.Traces)

	filteredTotals, err := ti.service.GetToolUsageTotals(visitorCtx, &gen.GetToolUsageTotalsPayload{
		From:        from,
		To:          to,
		UserFilters: []*gen.ToolUsageUserFilter{{Kind: "email", Key: demoVisitorB.email}},
	})
	require.NoError(t, err)
	require.Equal(t, int64(0), filteredTotals.Totals.EventCount)
}

func TestDemoOrganization_OtherOrganizationsSeeEveryIdentity(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	now := time.Now().UTC()
	_ = seedDemoIdentityTelemetry(t, ctx, ti, now)
	from, to := demoWindow(now)

	res, err := ti.service.SearchLogs(ctx, &gen.SearchLogsPayload{From: &from, To: &to, Limit: 50, Sort: "desc"})
	require.NoError(t, err)
	require.Contains(t, responseBody(t, res), demoVisitorB.email)
}
