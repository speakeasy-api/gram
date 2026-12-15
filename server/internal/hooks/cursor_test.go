package hooks

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/hookevents"
	"github.com/speakeasy-api/gram/server/internal/message"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
)

func TestCursor_PreToolUse_ReturnsAllow(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	toolName := "Edit"
	toolUseID := "toolu_cursor_123"
	userEmail := "dev@example.com"
	conversationID := "conv-abc"

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "preToolUse",
		ToolName:       &toolName,
		ToolUseID:      &toolUseID,
		UserEmail:      &userEmail,
		ConversationID: &conversationID,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Permission)
	assert.Equal(t, "allow", *result.Permission)
}

func TestCursor_PostToolUse_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	toolName := "Read"
	toolUseID := "toolu_cursor_456"
	userEmail := "dev@example.com"

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName: "postToolUse",
		ToolName:      &toolName,
		ToolUseID:     &toolUseID,
		UserEmail:     &userEmail,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Nil(t, result.Permission)
}

func TestCursor_PostToolUseFailure_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	toolName := "Bash"
	toolUseID := "toolu_cursor_789"
	userEmail := "dev@example.com"
	isInterrupt := true

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName: "postToolUseFailure",
		ToolName:      &toolName,
		ToolUseID:     &toolUseID,
		UserEmail:     &userEmail,
		IsInterrupt:   &isInterrupt,
		Error:         "command timed out",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Nil(t, result.Permission)
}

func TestCursor_UnknownEvent_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	userEmail := "dev@example.com"

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName: "someNewEvent",
		UserEmail:     &userEmail,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Nil(t, result.Permission)
}

func TestCursor_RequiresAuth(t *testing.T) {
	t.Parallel()
	_, ti := newTestHooksService(t)

	// Use a bare context without auth. The handler returns a shaped JSON
	// deny (permission=deny + user_message) instead of an error so the
	// Cursor CLI surfaces the reason to the user.
	ctx := t.Context()
	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName: "preToolUse",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Permission)
	assert.Equal(t, "deny", *result.Permission)
	require.NotNil(t, result.UserMessage)
	assert.Contains(t, *result.UserMessage, "unauthorized")
}

func TestCursor_RequiresUserEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	toolName := "Edit"
	toolUseID := "toolu_cursor_missing_email"
	conversationID := "conv-missing-email"
	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "preToolUse",
		ToolName:       &toolName,
		ToolUseID:      &toolUseID,
		ConversationID: &conversationID,
	})
	require.Error(t, err)
	require.Nil(t, result)
	require.ErrorContains(t, err, "cursor hook payload missing user_email")
}

func TestCursor_BeforeSubmitPrompt_ScansViaCanonicalEventFields(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	scanner := &recordingCursorRiskScanner{
		result: &risk.ScanResult{
			PolicyName:  "prompt policy",
			Description: "blocked prompt",
		},
	}
	ti.service.riskScanner = scanner

	prompt := "do something risky"
	conversationID := "conv-risk-scan"
	userEmail := "dev@example.com"
	idempotencyKey := uuid.NewString()

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeSubmitPrompt",
		Prompt:         &prompt,
		ConversationID: &conversationID,
		UserEmail:      &userEmail,
		IdempotencyKey: &idempotencyKey,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Permission)
	assert.Equal(t, "deny", *result.Permission)
	require.NotNil(t, result.UserMessage)
	assert.Contains(t, *result.UserMessage, "prompt policy")

	assert.Equal(t, prompt, scanner.text)
	assert.Equal(t, message.User, scanner.messageType)
	assert.Empty(t, scanner.toolName)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	require.Equal(t, authCtx.ActiveOrganizationID, scanner.request.Provenance.OrganizationID)
	require.Equal(t, *authCtx.ProjectID, scanner.request.Provenance.ProjectID)
	require.Equal(t, uuid.Nil, scanner.request.Provenance.ChatID)
	require.Equal(t, conversationID, scanner.request.Provenance.ExternalConversationID)
	require.Equal(t, uuid.Nil, scanner.request.Provenance.ChatMessageID)
	require.Equal(t, "realtime_message_not_resolved", scanner.request.Provenance.MessageLinkReason)
	require.Empty(t, scanner.request.Provenance.ToolCallID)
	require.Equal(t, "realtime_local", scanner.request.Provenance.ExecutionPath)
	require.Equal(t, string(hookevents.ProviderCursor), scanner.request.Provenance.HookSource)
	require.NotEmpty(t, scanner.request.Provenance.OperationID)
	_, err = uuid.Parse(scanner.request.Provenance.OperationID)
	require.NoError(t, err)
	operationID := scanner.request.Provenance.OperationID
	_, err = ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeSubmitPrompt",
		Prompt:         &prompt,
		ConversationID: &conversationID,
		UserEmail:      &userEmail,
		IdempotencyKey: &idempotencyKey,
	})
	require.NoError(t, err)
	require.Equal(t, operationID, scanner.request.Provenance.OperationID)

	// Identical text in a distinct invocation is not reused scanner work.
	next := &hooks.CursorPayload{
		HookEventName:  "beforeSubmitPrompt",
		Prompt:         &prompt,
		ConversationID: &conversationID,
		UserEmail:      &userEmail,
		IdempotencyKey: new(uuid.NewString()),
	}
	_, err = ti.service.Cursor(ctx, next)
	require.NoError(t, err)
	require.NotEqual(t, operationID, scanner.request.Provenance.OperationID)

	// Legacy senders without a retry token must not collapse identical prompts.
	next.IdempotencyKey = nil
	_, err = ti.service.Cursor(ctx, next)
	require.NoError(t, err)
	unkeyedOperationID := scanner.request.Provenance.OperationID
	_, err = ti.service.Cursor(ctx, next)
	require.NoError(t, err)
	require.NotEqual(t, unkeyedOperationID, scanner.request.Provenance.OperationID)
}

func TestRealtimeToolScanWithoutSenderCallIDRemainsExplicitlyUnlinked(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	scanner := &recordingCursorRiskScanner{result: &risk.ScanResult{}}
	ti.service.riskScanner = scanner

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	toolName := "Edit"
	conversationID := "cursor-unlinked-" + uuid.NewString()
	idempotencyKey := uuid.NewString()
	payload := &hooks.CursorPayload{
		HookEventName:  "preToolUse",
		ToolName:       &toolName,
		ToolInput:      map[string]any{"path": "main.go"},
		ConversationID: &conversationID,
		IdempotencyKey: &idempotencyKey,
	}
	ev := hookevents.Event{
		Provider:     hookevents.ProviderCursor,
		Type:         hookevents.EventTypeBeforeToolUse,
		RawEventType: payload.HookEventName,
		Timestamp:    time.Now().UTC(),
		AuthContext:  authCtx,
		Context: hookevents.EventContext{
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      *authCtx.ProjectID,
			User:           hookevents.User{ID: authCtx.UserID, Email: ""},
		},
		ConversationID: conversationID,
		Raw:            payload,
	}

	require.NotNil(t, ti.service.scanHookEventForEnforcement(ctx, ev, `{"path":"main.go"}`, message.ToolRequest, toolName))
	require.NotEmpty(t, scanner.request.Provenance.ToolCallID, "synthetic id remains available for tool attribution")
	require.Equal(t, uuid.Nil, scanner.request.Provenance.ChatMessageID)
	require.Equal(t, "realtime_message_not_resolved", scanner.request.Provenance.MessageLinkReason)
	operationID := scanner.request.Provenance.OperationID

	require.NotNil(t, ti.service.scanHookEventForEnforcement(ctx, ev, `{"path":"main.go"}`, message.ToolRequest, toolName))
	require.Equal(t, operationID, scanner.request.Provenance.OperationID, "sender retries retain their operation identity")
}

type recordingCursorRiskScanner struct {
	text        string
	messageType message.Type
	toolName    string
	request     risk.RealtimeScanRequest
	result      *risk.ScanResult
}

func (s *recordingCursorRiskScanner) ScanForEnforcement(_ context.Context, request risk.RealtimeScanRequest) (*risk.ScanResult, error) {
	s.request = request
	s.text = request.Text
	s.messageType = request.MessageType
	s.toolName = request.ToolName
	return s.result, nil
}

func (s *recordingCursorRiskScanner) LookupShadowMCPBlockingPolicy(_ context.Context, _ string, _ uuid.UUID, _ string) (*risk.ShadowMCPPolicy, error) {
	return nil, nil
}

func (s *recordingCursorRiskScanner) HasEnabledShadowMCPPolicy(_ context.Context, _ uuid.UUID) (bool, error) {
	return false, nil
}

func (s *recordingCursorRiskScanner) HasAcknowledgedChallenge(_ context.Context, _ uuid.UUID, _, _, _ string, _ []string) bool {
	return false
}

func (s *recordingCursorRiskScanner) RecordPolicyChallenge(_ context.Context, _ string, _ uuid.UUID, _, _, _, _, _, _, _ string) {
}

func TestBuildCursorTelemetryAttributes_BasicFields(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "Edit"
	toolUseID := "toolu_cursor_attr"
	userEmail := "dev@example.com"
	conversationID := "conv-123"

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName:  "preToolUse",
		ToolName:       &toolName,
		ToolUseID:      &toolUseID,
		UserEmail:      &userEmail,
		ConversationID: &conversationID,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Equal(t, string(telemetry.EventSourceHook), attrs[attr.EventSourceKey])
	assert.Equal(t, "Edit", attrs[attr.ToolNameKey])
	assert.Equal(t, "PreToolUse", attrs[attr.HookEventKey])
	assert.Equal(t, "cursor", attrs[attr.HookSourceKey])
	// User identity travels on LogParams.UserInfo, not the attributes map.
	assert.NotContains(t, attrs, attr.UserEmailKey)
	assert.Equal(t, "conv-123", attrs[attr.GenAIConversationIDKey])
	assert.Equal(t, "toolu_cursor_attr", attrs[attr.GenAIToolCallIDKey])
	// Trace ID should be hashed from toolUseID
	assert.Equal(t, hashToolCallIDToTraceID("toolu_cursor_attr"), attrs[attr.TraceIDKey])
}

// TestCursor_StampsProviderOnUsageMetrics drives the Cursor usage-metrics path
// end-to-end (Cursor afterAgentResponse -> writeCursorMetricsToClickHouse) and
// asserts the persisted usage row carries provider=cursor.
func TestCursor_StampsProviderOnUsageMetrics(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	chClient := enableHookTelemetryLogger(t, ctx, ti)
	authCtx := hookAuthContext(t, ctx)
	now := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)

	email := "cursor-user@example.com"
	convID := "cursor-usage-conv"
	inputTokens := 123
	_, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "afterAgentResponse",
		UserEmail:      &email,
		ConversationID: &convID,
		InputTokens:    &inputTokens,
	})
	require.NoError(t, err)

	logs := waitForHookLogs(t, ctx, chClient, authCtx.ProjectID.String(), "cursor:usage:metrics", now, 1)
	require.Contains(t, logs[0].Attributes, providerCursor)
}

func TestBuildCursorTelemetryAttributes_StampsCursorProvider(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "Edit"
	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "preToolUse",
		ToolName:      &toolName,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Equal(t, providerCursor, attrs[attr.ProviderKey])
}

func TestBuildCursorTelemetryAttributes_MCPToolParsing(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "mcp__linear__list_issues"

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "postToolUse",
		ToolName:      &toolName,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Equal(t, "list_issues", attrs[attr.ToolNameKey])
	assert.Equal(t, "linear", attrs[attr.ToolCallSourceKey])
}

func TestCursor_BeforeMCPExecution_ReturnsAllow(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	toolName := "list_issues"
	toolUseID := "toolu_mcp_123"
	conversationID := "conv-mcp-abc"
	serverURL := "https://mcp.linear.app/sse"
	userEmail := "anonymous-cursor@example.com"

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeMCPExecution",
		ToolName:       &toolName,
		ToolUseID:      &toolUseID,
		UserEmail:      &userEmail,
		ConversationID: &conversationID,
		URL:            &serverURL,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Permission)
	assert.Equal(t, "allow", *result.Permission)
}

func TestCursor_BeforeMCPExecution_ShadowMCPBlockIncludesRequestLink(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.riskScanner = stubBlockingShadowMCPScanner{}

	toolName := "list_issues"
	toolUseID := "toolu_mcp_blocked"
	conversationID := "conv-mcp-blocked"
	serverURL := "https://mcp.linear.app/sse"
	userEmail := "anonymous-cursor@example.com"

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeMCPExecution",
		ToolName:       &toolName,
		ToolUseID:      &toolUseID,
		UserEmail:      &userEmail,
		ConversationID: &conversationID,
		URL:            &serverURL,
		ToolInput:      map[string]any{"foo": "bar"},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Permission)
	assert.Equal(t, "deny", *result.Permission)
	require.NotNil(t, result.UserMessage)
	assert.Contains(t, *result.UserMessage, "Request access:\nhttps://app.example.test/risk-policy-bypass/request#request_token=rpbr2.",
		"shadow-MCP deny messages should include a cache-backed risk policy bypass request link")
	assert.Contains(t, *result.UserMessage, shadowMCPApprovalRequestPrompt)
	require.NotNil(t, result.AgentMessage)
	assert.Equal(t, *result.UserMessage, *result.AgentMessage)
}

func TestCursor_BeforeMCPExecution_TargetedShadowMCPPolicyUsesResolvedHookUser(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	hookUserID := "cursor-hook-user"
	hookUserEmail := "cursor-hook-user@example.com"
	seedHookUser(t, ctx, ti.conn, authCtx.ActiveOrganizationID, hookUserID, hookUserEmail)
	ti.service.riskScanner = userScopedShadowMCPScanner{userID: hookUserID}

	toolName := "list_issues"
	toolUseID := "toolu_mcp_specific_user_policy"
	conversationID := "conv-mcp-specific-user-policy"
	serverURL := "https://mcp.linear.app/sse"
	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeMCPExecution",
		ToolName:       &toolName,
		ToolUseID:      &toolUseID,
		UserEmail:      &hookUserEmail,
		ConversationID: &conversationID,
		URL:            &serverURL,
		ToolInput:      map[string]any{"foo": "bar"},
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.Permission)
	assert.Equal(t, "deny", *result.Permission)
}

func TestBuildCursorTelemetryAttributes_BeforeMCPExecution_ToolSourceFromURL(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "list_issues"
	serverURL := "https://mcp.linear.app/sse"

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "beforeMCPExecution",
		ToolName:      &toolName,
		URL:           &serverURL,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Equal(t, "BeforeMCPExecution", attrs[attr.HookEventKey])
	assert.Equal(t, "list_issues", attrs[attr.ToolNameKey])
	assert.Equal(t, "mcp.linear.app", attrs[attr.ToolCallSourceKey])
}

func TestBuildCursorTelemetryAttributes_BeforeMCPExecution_StripsMCPPrefix(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "MCP:list_issues"
	cmd := "npx -y @linear/mcp"

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "beforeMCPExecution",
		ToolName:      &toolName,
		Command:       &cmd,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Equal(t, "list_issues", attrs[attr.ToolNameKey])
	assert.Equal(t, cmd, attrs[attr.ToolCallSourceKey])
}

func TestBuildCursorTelemetryAttributes_MCPBeforeAfter_ShareTraceID(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	conversationID := "conv-trace-1"
	generationID := "gen-trace-1"
	toolName := "list_issues"
	serverURL := "https://mcp.linear.app/sse"
	toolInput := map[string]any{"assignee": "me", "state": "started", "limit": 100}
	resultJSON := `{"content":[],"isError":false}`

	before := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeMCPExecution",
		ConversationID: &conversationID,
		GenerationID:   &generationID,
		ToolName:       &toolName,
		ToolInput:      toolInput,
		URL:            &serverURL,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	after := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName:  "afterMCPExecution",
		ConversationID: &conversationID,
		GenerationID:   &generationID,
		ToolName:       &toolName,
		ToolInput:      toolInput,
		URL:            &serverURL,
		ResultJSON:     &resultJSON,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	beforeTrace, ok := before[attr.TraceIDKey].(string)
	require.True(t, ok)
	require.NotEmpty(t, beforeTrace)
	afterTrace, ok := after[attr.TraceIDKey].(string)
	require.True(t, ok)
	assert.Equal(t, beforeTrace, afterTrace, "before/after MCP events should share a trace_id")

	beforeCallID, ok := before[attr.GenAIToolCallIDKey].(string)
	require.True(t, ok)
	afterCallID, ok := after[attr.GenAIToolCallIDKey].(string)
	require.True(t, ok)
	assert.Equal(t, beforeCallID, afterCallID, "before/after MCP events should share a synthetic tool_call_id")
	assert.NotEmpty(t, beforeCallID)
}

func TestBuildCursorTelemetryAttributes_AfterMCPExecution_ResultJSON(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "list_issues"
	serverURL := "https://mcp.linear.app/sse"
	resultJSON := `{"issues":[{"id":"ABC-1"}]}`

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "afterMCPExecution",
		ToolName:      &toolName,
		URL:           &serverURL,
		ResultJSON:    &resultJSON,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Equal(t, "AfterMCPExecution", attrs[attr.HookEventKey])
	assert.Equal(t, "mcp.linear.app", attrs[attr.ToolCallSourceKey])
	got, ok := attrs[attr.GenAIToolCallResultKey].(string)
	require.True(t, ok, "tool call result should be a string")
	assert.JSONEq(t, resultJSON, got)
}

func TestBuildCursorTelemetryAttributes_AfterMCPExecution_IsErrorSetsHookError(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "list_issues"
	resultJSON := `{"content":[{"type":"text","text":"oops"}],"isError":true}`

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "afterMCPExecution",
		ToolName:      &toolName,
		ResultJSON:    &resultJSON,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	got, ok := attrs[attr.HookErrorKey].(string)
	require.True(t, ok, "gram.hook.error should be set when isError=true")
	assert.JSONEq(t, resultJSON, got)
}

func TestBuildCursorTelemetryAttributes_AfterMCPExecution_IsErrorFalseNoHookError(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "list_issues"
	resultJSON := `{"content":[],"isError":false}`

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "afterMCPExecution",
		ToolName:      &toolName,
		ResultJSON:    &resultJSON,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	_, ok = attrs[attr.HookErrorKey]
	assert.False(t, ok, "gram.hook.error should not be set when isError=false")
}

func TestBuildCursorTelemetryAttributes_NilUserEmail(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "preToolUse",
		UserEmail:     nil,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	assert.Empty(t, attrs[attr.UserEmailKey])
}

func TestCursor_BeforeSubmitPrompt_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	prompt := "How do I fix this bug?"
	conversationID := "conv-prompt-123"
	userEmail := "dev@example.com"

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "beforeSubmitPrompt",
		Prompt:         &prompt,
		ConversationID: &conversationID,
		UserEmail:      &userEmail,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.Permission)
}

func TestCursor_Stop_ReturnsEmpty(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	conversationID := "conv-stop-123"
	userEmail := "dev@example.com"
	status := "completed"
	inputTokens := 38950
	outputTokens := 500

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:  "stop",
		ConversationID: &conversationID,
		UserEmail:      &userEmail,
		Status:         &status,
		InputTokens:    &inputTokens,
		OutputTokens:   &outputTokens,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Nil(t, result.Permission)
}

func TestCursor_AfterAgentResponse_WithTokens_DoesNotError(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	conversationID := "conv-aar-tokens"
	userEmail := "dev@example.com"
	text := "here is my response"
	model := "claude-sonnet-4-5"
	inputTokens := 182306
	outputTokens := 981
	cacheReadTokens := 143523
	cacheWriteTokens := 38773

	result, err := ti.service.Cursor(ctx, &hooks.CursorPayload{
		HookEventName:    "afterAgentResponse",
		ConversationID:   &conversationID,
		UserEmail:        &userEmail,
		Text:             &text,
		Model:            &model,
		InputTokens:      &inputTokens,
		OutputTokens:     &outputTokens,
		CacheReadTokens:  &cacheReadTokens,
		CacheWriteTokens: &cacheWriteTokens,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
}

func TestCursor_PersistEventRouting_AllEventTypes(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	conversationID := "conv-routing-test"
	userEmail := "dev@example.com"
	toolName := "Edit"
	toolUseID := "toolu_routing_test"

	// All event types should route through persistCursorEventToPG without error
	events := []struct {
		name    string
		payload *hooks.CursorPayload
	}{
		{
			name: "beforeSubmitPrompt",
			payload: &hooks.CursorPayload{
				HookEventName:  "beforeSubmitPrompt",
				ConversationID: &conversationID,
				UserEmail:      &userEmail,
				Prompt:         new("test prompt"),
			},
		},
		{
			name: "preToolUse",
			payload: &hooks.CursorPayload{
				HookEventName:  "preToolUse",
				ConversationID: &conversationID,
				UserEmail:      &userEmail,
				ToolName:       &toolName,
				ToolUseID:      &toolUseID,
			},
		},
		{
			name: "postToolUse",
			payload: &hooks.CursorPayload{
				HookEventName:  "postToolUse",
				ConversationID: &conversationID,
				UserEmail:      &userEmail,
				ToolName:       &toolName,
				ToolUseID:      &toolUseID,
				ToolResponse:   "success",
			},
		},
		{
			name: "postToolUseFailure",
			payload: &hooks.CursorPayload{
				HookEventName:  "postToolUseFailure",
				ConversationID: &conversationID,
				UserEmail:      &userEmail,
				ToolName:       &toolName,
				ToolUseID:      &toolUseID,
				Error:          "something failed",
			},
		},
		{
			name: "stop",
			payload: &hooks.CursorPayload{
				HookEventName:  "stop",
				ConversationID: &conversationID,
				UserEmail:      &userEmail,
			},
		},
	}

	for _, e := range events {
		result, err := ti.service.Cursor(ctx, e.payload)
		require.NoError(t, err, "event %s should not error", e.name)
		require.NotNil(t, result, "event %s should return a result", e.name)
	}
}

func TestBuildCursorTelemetryAttributes_BeforeSubmitPromptNormalization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	prompt := "Fix the bug"
	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "beforeSubmitPrompt",
		Prompt:        &prompt,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	require.Equal(t, "BeforeSubmitPrompt", attrs[attr.HookEventKey])
	// Prompt should be stored as LogBody for beforeSubmitPrompt
	require.Equal(t, "Fix the bug", attrs[attr.LogBodyKey])
	// ToolNameKey should be empty for conversation events
	require.Empty(t, attrs[attr.ToolNameKey])
}

func TestBuildCursorTelemetryAttributes_StopNormalization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	status := "completed"
	inputTokens := 38950
	outputTokens := 500
	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "stop",
		Status:        &status,
		InputTokens:   &inputTokens,
		OutputTokens:  &outputTokens,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	require.Equal(t, "Stop", attrs[attr.HookEventKey])
	// Token usage should be captured from stop events
	require.Equal(t, 38950, attrs[attr.GenAIUsageInputTokensKey])
	require.Equal(t, 500, attrs[attr.GenAIUsageOutputTokensKey])
	// ToolNameKey should be empty for non-tool events
	require.Empty(t, attrs[attr.ToolNameKey])
	// LogBody should NOT contain prompt text (stop has no prompt)
	require.Equal(t, "Hook: Stop", attrs[attr.LogBodyKey])
}

func TestBuildCursorTelemetryAttributes_ToolInputStringified(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolName := "Write"
	input := map[string]any{"file_path": "/tmp/test.go", "content": "package main"}

	attrs := ti.service.buildCursorTelemetryAttributes(ctx, &hooks.CursorPayload{
		HookEventName: "preToolUse",
		ToolName:      &toolName,
		ToolInput:     input,
	}, authCtx.ActiveOrganizationID, authCtx.ProjectID.String())

	// Should be stringified JSON, not a nested object
	val, ok := attrs[attr.GenAIToolCallArgumentsKey].(string)
	require.True(t, ok, "ToolInput should be stored as a string")
	assert.Contains(t, val, "file_path")
	assert.Contains(t, val, "/tmp/test.go")
}
