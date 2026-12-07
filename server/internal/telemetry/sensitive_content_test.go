package telemetry_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	telem_gen "github.com/speakeasy-api/gram/server/gen/telemetry"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	telemetryRepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

type sensitiveContentFixture struct {
	canary   string
	toolName string
	hookTool string
	chatID   string
	from     string
	to       string
}

func seedSensitiveContentFixture(t *testing.T, ctx context.Context, ti *testInstance, projectID string) sensitiveContentFixture {
	t.Helper()

	now := time.Now().UTC().Add(-time.Minute)
	canary := "canary-" + uuid.NewString()
	f := sensitiveContentFixture{
		canary:   canary,
		toolName: "tool_" + canary,
		hookTool: "hook_" + canary,
		chatID:   "chat-" + canary,
		from:     now.Add(-time.Hour).Format(time.RFC3339),
		to:       now.Add(time.Hour).Format(time.RFC3339),
	}

	rawAttrs, err := json.Marshal(map[string]any{
		"gram.event.source": "hosted",
		"gram.tool.name":    f.toolName,
		"user.id":           "member-" + canary,
	})
	require.NoError(t, err)

	traceID := strings.ReplaceAll(uuid.NewString(), "-", "")
	spanID := traceID[:16]

	err = ti.chClient.InsertTelemetryLogsSync(ctx, []telemetryRepo.InsertTelemetryLogParams{{
		ID:                   uuid.NewString(),
		TimeUnixNano:         now.UnixNano(),
		ObservedTimeUnixNano: now.UnixNano(),
		SeverityText:         new("INFO"),
		Body:                 "log payload " + canary,
		TraceID:              new(traceID),
		SpanID:               new(spanID),
		Attributes:           string(rawAttrs),
		ResourceAttributes:   "{}",
		GramProjectID:        projectID,
		GramDeploymentID:     nil,
		GramFunctionID:       nil,
		GramURN:              "tools:http:example:" + f.toolName,
		ServiceName:          "speakeasy-server",
		ServiceVersion:       nil,
		GramChatID:           nil,
	}})
	require.NoError(t, err)

	insertHostedToolEvent(t, ctx, ti, hostedToolEventParams{
		projectID:   projectID,
		timestamp:   now,
		toolsetSlug: "ts",
		toolName:    f.toolName,
		userEmail:   "member@example.com",
		userID:      "member-" + canary,
		statusCode:  200,
	})

	hookTraceID := strings.ReplaceAll(uuid.NewString(), "-", "")
	insertHookEvent(t, ctx, hookEventParams{
		projectID:  projectID,
		timestamp:  now,
		traceID:    hookTraceID,
		userEmail:  "member@example.com",
		hookSource: "mcp",
		toolSource: "srv",
		toolName:   f.hookTool,
		result:     `"` + canary + `"`,
	})

	chatAttrs, err := json.Marshal(chatCompletionAttrs(map[string]any{
		"user.id":    "member-" + canary,
		"user.email": "member@example.com",
	}))
	require.NoError(t, err)

	err = ti.chClient.InsertTelemetryLogsSync(ctx, []telemetryRepo.InsertTelemetryLogParams{{
		ID:                   uuid.NewString(),
		TimeUnixNano:         now.UnixNano(),
		ObservedTimeUnixNano: now.UnixNano(),
		SeverityText:         nil,
		Body:                 "chat row",
		TraceID:              nil,
		SpanID:               nil,
		Attributes:           string(chatAttrs),
		ResourceAttributes:   "{}",
		GramProjectID:        projectID,
		GramDeploymentID:     nil,
		GramFunctionID:       nil,
		GramURN:              chatCompletionURN,
		ServiceName:          "speakeasy-server",
		ServiceVersion:       nil,
		GramChatID:           &f.chatID,
	}})
	require.NoError(t, err)

	return f
}

func prepareSupportSessionCtx(t *testing.T, ti *testInstance, baseCtx context.Context, orgID string, projectID *uuid.UUID) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(baseCtx)
	require.True(t, ok)

	supportAuth := *authCtx
	supportAuth.ActiveOrganizationID = orgID
	supportAuth.SupportOrganizationID = orgID
	supportAuth.IsAdmin = true
	if projectID != nil {
		supportAuth.ProjectID = projectID
	}

	// PrepareContext resolves grants from the support session rather than
	// relying on pre-loaded grants, matching the live middleware path.
	ctx := contextvalues.WithValidatedSupportSession(t.Context(), &supportAuth)
	prepared, err := ti.authz.PrepareContext(ctx)
	require.NoError(t, err)

	return prepared
}

func requireForbiddenContentSearches(t *testing.T, ctx context.Context, ti *testInstance, f sensitiveContentFixture) {
	t.Helper()

	logsRes, err := ti.service.SearchLogs(ctx, &telem_gen.SearchLogsPayload{
		Limit:  50,
		Sort:   "desc",
		Filter: &telem_gen.SearchLogsFilter{From: &f.from, To: &f.to},
	})
	requireOopsForbidden(t, err)
	require.Nil(t, logsRes)

	toolCallsRes, err := ti.service.SearchToolCalls(ctx, &telem_gen.SearchToolCallsPayload{
		Limit:  50,
		Sort:   "desc",
		Filter: &telem_gen.SearchToolCallsFilter{From: &f.from, To: &f.to},
	})
	requireOopsForbidden(t, err)
	require.Nil(t, toolCallsRes)

	chatsRes, err := ti.service.SearchChats(ctx, &telem_gen.SearchChatsPayload{
		Limit:  50,
		Sort:   "desc",
		Filter: &telem_gen.SearchChatsFilter{From: &f.from, To: &f.to},
	})
	requireOopsForbidden(t, err)
	require.Nil(t, chatsRes)

	tracesRes, err := ti.service.ListToolUsageTraces(ctx, &telem_gen.ListToolUsageTracesPayload{
		From:  f.from,
		To:    f.to,
		Limit: 50,
		Sort:  "desc",
	})
	requireOopsForbidden(t, err)
	require.Nil(t, tracesRes)

	hooksRes, err := ti.service.ListHooksTraces(ctx, &telem_gen.ListHooksTracesPayload{
		From:  f.from,
		To:    f.to,
		Limit: 50,
		Sort:  "desc",
	})
	requireOopsForbidden(t, err)
	require.Nil(t, hooksRes)
}

func requireCanaryReturnedByContentSearches(t *testing.T, ctx context.Context, ti *testInstance, f sensitiveContentFixture) {
	t.Helper()

	logsRes, err := ti.service.SearchLogs(ctx, &telem_gen.SearchLogsPayload{
		Limit:  50,
		Sort:   "desc",
		Filter: &telem_gen.SearchLogsFilter{From: &f.from, To: &f.to},
	})
	require.NoError(t, err)
	foundLog := false
	for _, record := range logsRes.Logs {
		if record.Body == "log payload "+f.canary {
			foundLog = true
			break
		}
	}
	require.True(t, foundLog, "SearchLogs should return seeded canary log")

	toolCallsRes, err := ti.service.SearchToolCalls(ctx, &telem_gen.SearchToolCallsPayload{
		Limit:  50,
		Sort:   "desc",
		Filter: &telem_gen.SearchToolCallsFilter{From: &f.from, To: &f.to},
	})
	require.NoError(t, err)
	foundToolCall := false
	for _, call := range toolCallsRes.ToolCalls {
		if call.ToolName != nil && *call.ToolName == f.toolName {
			foundToolCall = true
			break
		}
	}
	require.True(t, foundToolCall, "SearchToolCalls should return seeded canary tool call")

	chatsRes, err := ti.service.SearchChats(ctx, &telem_gen.SearchChatsPayload{
		Limit:  50,
		Sort:   "desc",
		Filter: &telem_gen.SearchChatsFilter{From: &f.from, To: &f.to},
	})
	require.NoError(t, err)
	foundChat := false
	for _, chat := range chatsRes.Chats {
		if chat.GramChatID == f.chatID {
			foundChat = true
			break
		}
	}
	require.True(t, foundChat, "SearchChats should return seeded canary chat")

	tracesRes, err := ti.service.ListToolUsageTraces(ctx, &telem_gen.ListToolUsageTracesPayload{
		From:  f.from,
		To:    f.to,
		Limit: 50,
		Sort:  "desc",
	})
	require.NoError(t, err)
	foundTrace := false
	for _, trace := range tracesRes.Traces {
		if trace.ToolName == f.toolName {
			foundTrace = true
			break
		}
	}
	require.True(t, foundTrace, "ListToolUsageTraces should return seeded canary tool trace")

	hooksRes, err := ti.service.ListHooksTraces(ctx, &telem_gen.ListHooksTracesPayload{
		From:  f.from,
		To:    f.to,
		Limit: 50,
		Sort:  "desc",
	})
	require.NoError(t, err)
	foundHook := false
	for _, trace := range hooksRes.Traces {
		if trace.ToolName != nil && *trace.ToolName == f.hookTool {
			foundHook = true
			break
		}
	}
	require.True(t, foundHook, "ListHooksTraces should return seeded canary hook trace")
}

func requireOopsForbidden(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
}

func TestTelemetry_ContentSearches_SupportSessionRefusedOnNonDemoOrg(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	f := seedSensitiveContentFixture(t, ctx, ti, ti.projectID)

	supportCtx := prepareSupportSessionCtx(t, ti, ctx, ti.orgID, nil)
	require.True(t, contextvalues.IsSupportSession(supportCtx))

	requireForbiddenContentSearches(t, supportCtx, ti, f)

	// Non-content project telemetry is accessible in a support session.
	_, err := ti.service.SearchUsers(supportCtx, &telem_gen.SearchUsersPayload{
		Limit:  10,
		Sort:   "desc",
		Filter: &telem_gen.SearchUsersFilter{From: f.from, To: f.to},
	})
	require.NoError(t, err)
}

func TestTelemetry_ContentSearches_LegacyImpersonatedSessionRefused(t *testing.T) {
	t.Parallel()

	cases := map[string][]authz.Grant{
		"with wide grants": {
			authz.NewGrant(authz.ScopeLogRead, authz.WildcardResource),
			authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
		},
		"without wide grants": nil,
	}

	for name, grants := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestLogsService(t)
			f := seedSensitiveContentFixture(t, ctx, ti, ti.projectID)

			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)

			impersonatedAuth := *authCtx
			impersonatedCtx := contextvalues.WithValidatedGramSession(t.Context(), &impersonatedAuth, true)
			impersonatedCtx = authz.GrantsToContext(impersonatedCtx, grants)
			require.True(t, contextvalues.IsLegacyImpersonatedSession(impersonatedCtx))

			requireForbiddenContentSearches(t, impersonatedCtx, ti, f)
		})
	}
}

func TestTelemetry_ContentSearches_UnenforcedCallersRefused(t *testing.T) {
	t.Parallel()

	cases := map[string]func(t *testing.T, base context.Context) context.Context{
		"legacy producer api key": func(t *testing.T, base context.Context) context.Context {
			t.Helper()
			authCtx, ok := contextvalues.GetAuthContext(base)
			require.True(t, ok)
			keyed := *authCtx
			keyed.APIKeyID = uuid.NewString()
			keyed.APIKeyName = "producer"
			keyed.APIKeyScopes = []string{"producer"}
			keyed.SessionID = nil
			return contextvalues.WithLegacyAPIKeyAuthorization(t.Context(), &keyed)
		},
		"sessionless context": func(t *testing.T, base context.Context) context.Context {
			t.Helper()
			authCtx, ok := contextvalues.GetAuthContext(base)
			require.True(t, ok)
			sessionless := *authCtx
			sessionless.SessionID = nil
			return contextvalues.SetAuthContext(t.Context(), &sessionless)
		},
	}

	for name, makeCtx := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestLogsService(t)
			f := seedSensitiveContentFixture(t, ctx, ti, ti.projectID)

			requireForbiddenContentSearches(t, makeCtx(t, ctx), ti, f)
		})
	}
}

func TestTelemetry_ContentSearches_GrantedSessionReturnsResults(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)
	f := seedSensitiveContentFixture(t, ctx, ti, ti.projectID)

	grantedCtx := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeLogRead, ti.projectID),
		authz.NewGrant(authz.ScopeChatRead, ti.projectID),
	)

	requireCanaryReturnedByContentSearches(t, grantedCtx, ti, f)
}

func TestTelemetry_ContentSearches_DemoOrgSupportSessionAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestLogsService(t)

	err := testrepo.New(ti.conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 constants.DemoOrganizationID,
		Name:               "Demo Workspace",
		Slug:               "demo-workspace",
		GramAccountType:    "demo",
		WorkosID:           pgtype.Text{String: "", Valid: false},
		Whitelisted:        true,
		FreeTrialStartedAt: conv.ToPGTimestamptz(time.Now().UTC()),
		FreeTrialEndsAt:    conv.ToPGTimestamptz(time.Now().UTC().Add(14 * 24 * time.Hour)),
		DisabledAt:         pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false},
	})
	require.NoError(t, err)

	demoProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Demo Project",
		Slug:           "demo-project",
		OrganizationID: constants.DemoOrganizationID,
	})
	require.NoError(t, err)

	f := seedSensitiveContentFixture(t, ctx, ti, demoProject.ID.String())

	demoSupportCtx := prepareSupportSessionCtx(t, ti, ctx, constants.DemoOrganizationID, &demoProject.ID)
	require.True(t, contextvalues.IsSupportSession(demoSupportCtx))

	requireCanaryReturnedByContentSearches(t, demoSupportCtx, ti, f)
}
