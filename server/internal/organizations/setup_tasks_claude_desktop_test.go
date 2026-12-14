package organizations_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/chat"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// Transcript capture completes optional observability, not MCP distribution.
func TestService_ListSetupTasksCompletesClaudeDesktopOnceACoworkTranscriptArrives(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	platformAuth := *ac
	platformAuth.IsAdmin = true
	ctx = contextvalues.SetAuthContext(ctx, &platformAuth)
	require.NotNil(t, ac.ProjectID)
	// Claude.ai syncs the published marketplace, so a real organization that
	// receives Cowork transcripts has already published it.
	_, err := pluginsrepo.New(ti.conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: *ac.ProjectID, InstallationID: 9001, RepoOwner: "example", RepoName: "setup-board",
		PublishedMcpFingerprints: nil, PublishedHooksVersion: pgtype.Text{}, PublishedHooksConfig: nil,
	})
	require.NoError(t, err)
	marketplacetokenstest.Plant(t, ti.conn, *ac.ProjectID, "synthetic-marketplace-token")

	chats := chatrepo.New(ti.conn)
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, nil)
	t.Cleanup(func() { _ = shutdown(t.Context()) })
	storeMessage := func(origin string) {
		t.Helper()
		chatID, err := chats.UpsertChat(ctx, chatrepo.UpsertChatParams{
			ID: uuid.New(), ProjectID: *ac.ProjectID, OrganizationID: ac.ActiveOrganizationID,
			UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{}, Title: pgtype.Text{},
		})
		require.NoError(t, err)
		_, err = writer.Write(ctx, *ac.ProjectID, []chat.MessageWrite{{Params: chatrepo.CreateChatMessageParams{
			ID: uuid.New(), ChatID: chatID, Role: "user", ProjectID: *ac.ProjectID, Content: "hello",
			ContentRaw: nil, ContentAssetUrl: pgtype.Text{}, StorageError: pgtype.Text{}, Model: pgtype.Text{},
			MessageID: pgtype.Text{}, ToolCallID: pgtype.Text{}, UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{},
			FinishReason: pgtype.Text{}, ToolCalls: nil, PromptTokens: 0, CompletionTokens: 0, TotalTokens: 0,
			Origin: conv.ToPGText(origin), UserAgent: pgtype.Text{}, IpAddress: pgtype.Text{}, Source: pgtype.Text{},
			ContentHash: nil, Generation: 0, Replayed: false, CreatedAt: pgtype.Timestamptz{},
		}, UserEmail: ""}})
		require.NoError(t, err)
	}
	cards := func() (*gen.SetupTask, *gen.SetupTask) {
		t.Helper()
		result, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{IncludeHidden: conv.PtrEmpty(true)})
		require.NoError(t, err)
		registration := setupTask(result.Tasks, "claude-plugin-registration")
		instructions := setupTask(result.Tasks, "claude-org-instructions")
		require.NotNil(t, registration)
		require.NotNil(t, instructions)
		return registration, instructions
	}

	_, instructions := cards()
	require.Equal(t, "todo", instructions.Status)
	require.False(t, instructions.CompletedByFact)
	require.Empty(t, instructions.BlockedBy)

	// Messages from other sources prove nothing about Cowork.
	storeMessage("anthropic-inference")
	registration, instructions := cards()
	require.False(t, registration.CompletedByFact)
	require.False(t, instructions.CompletedByFact)

	// Store the row with the origin transcript ingest writes, so the check's
	// SQL literal can't drift from it unnoticed.
	storeMessage(chat.OriginClaudeTranscript)
	registration, instructions = cards()
	require.Equal(t, "todo", registration.Status)
	require.False(t, registration.CompletedByFact)
	require.Equal(t, "done", instructions.Status)
	require.True(t, instructions.CompletedByFact)
	require.Empty(t, instructions.BlockedBy)
	_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-plugin-registration", Status: conv.PtrEmpty("done")})
	require.NoError(t, err)
	registration, instructions = cards()
	require.Equal(t, "done", registration.Status)
	require.False(t, registration.CompletedByFact)
	require.Equal(t, "done", instructions.Status)
	require.Empty(t, instructions.BlockedBy)
}

func TestService_ListSetupTasksShowsOptionalDesktopCaptureForClaudeTeamAndEnterprise(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	staff := *ac
	staff.IsAdmin = true
	staffCtx := contextvalues.SetAuthContext(ctx, &staff)
	_, err := ti.service.UpdateSetupTask(staffCtx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Hidden: new(false)})
	require.NoError(t, err)

	// Enterprise may opt into Desktop capture independently of its other APIs.
	recordStack(ctx, t, ti, ac.ActiveOrganizationID, [2]string{"Anthropic", "anthropic-enterprise"})
	keys := listedSetupTaskKeys(ctx, t, ti)
	require.Contains(t, keys, "claude-plugin-registration")
	require.Contains(t, keys, "claude-org-instructions")

	recordStack(ctx, t, ti, ac.ActiveOrganizationID, [2]string{"Anthropic", "anthropic-team"})
	keys = listedSetupTaskKeys(ctx, t, ti)
	require.Contains(t, keys, "claude-plugin-registration")
	require.Contains(t, keys, "claude-org-instructions")
}

func TestService_ListSetupTasksKeepsLegacyCaptureProgressSeparateFromDistribution(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"todo", "in_progress", "done"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestOrganizationsService(t)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			staff := *ac
			staff.IsAdmin = true
			ctx = contextvalues.SetAuthContext(ctx, &staff)
			repo := orgrepo.New(ti.conn)
			legacy, err := repo.UpsertOrganizationSetupTask(ctx, orgrepo.UpsertOrganizationSetupTaskParams{
				OrganizationID: ac.ActiveOrganizationID, TaskKey: "claude-plugin-registration", Status: status,
				AssigneeEmail: conv.ToPGText("setup@example.com"), HiddenAt: conv.PtrToPGTimestamptz(conv.PtrEmpty(time.Now())),
			})
			require.NoError(t, err)
			want := status
			if status == "done" {
				want = "in_progress"
			}
			result, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{IncludeHidden: conv.PtrEmpty(true)})
			require.NoError(t, err)
			capture := setupTask(result.Tasks, "claude-org-instructions")
			require.Equal(t, want, capture.Status)
			require.False(t, capture.CompletedByFact)
			require.True(t, capture.Hidden)
			require.NotNil(t, capture.Assignee)
			_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Status: conv.PtrEmpty("done")})
			require.Error(t, err, "registration alone cannot verify capture")
			// A non-status first edit must not silently copy registration Done.
			platformAuth := *ac
			platformAuth.IsAdmin = true
			ctx = contextvalues.SetAuthContext(ctx, &platformAuth)
			migrated, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Hidden: conv.PtrEmpty(true)})
			require.NoError(t, err)
			require.Equal(t, want, migrated.Status)
			require.NotNil(t, migrated.Assignee)
			original, err := repo.GetOrganizationSetupTask(ctx, orgrepo.GetOrganizationSetupTaskParams{OrganizationID: ac.ActiveOrganizationID, TaskKey: "claude-plugin-registration"})
			require.NoError(t, err)
			require.Equal(t, legacy, original)
		})
	}
}

func TestService_ListSetupTasksReopensUnverifiedExplicitCaptureDone(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	staff := *ac
	staff.IsAdmin = true
	ctx = contextvalues.SetAuthContext(ctx, &staff)
	_, err := orgrepo.New(ti.conn).UpsertOrganizationSetupTask(ctx, orgrepo.UpsertOrganizationSetupTaskParams{
		OrganizationID: ac.ActiveOrganizationID, TaskKey: "claude-org-instructions", Status: "done",
	})
	require.NoError(t, err)
	listed, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{IncludeHidden: conv.PtrEmpty(true)})
	require.NoError(t, err)
	capture := setupTask(listed.Tasks, "claude-org-instructions")
	require.NotNil(t, capture)
	require.Equal(t, "in_progress", capture.Status)
	require.False(t, capture.CompletedByFact)
	_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Status: conv.PtrEmpty("done")})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestService_ListSetupTasksCoworkStopReplyEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, source, role, content, key string
		toolCalls                        []byte
		toolID, origin                   pgtype.Text
		metadataFixture                  bool
		contentBytes, toolCallCount      pgtype.Int4
		want                             bool
	}{
		{name: "Stop fallback", source: "cowork", role: "assistant", content: "Done.", key: "claude-reply:1234", want: true},
		{name: "noncanonical assistant", source: "cowork", role: "assistant", content: "Done.", key: "other-reply:1234"},
		{name: "noncanonical origin", source: "cowork", role: "assistant", content: "Done.", key: "claude-reply:1234", origin: conv.ToPGText("other-origin")},
		{name: "assistant tool call ID", source: "cowork", role: "assistant", content: "Done.", key: "claude-reply:1234", toolID: conv.ToPGText("tool-1")},
		{name: "Claude Code", source: "claude-code", role: "assistant", content: "Done.", key: "claude-reply:1234"},
		{name: "Claude Desktop Code", source: "claude-code-desktop", role: "assistant", content: "Done.", key: "claude-reply:1234"},
		{name: "tool call", source: "cowork", role: "assistant", content: "Calling tool", key: "claude-reply:1234", toolCalls: []byte(`[{"id":"tool-1","type":"function","function":{"name":"list","arguments":"{}"}}]`)},
		{name: "tool result", source: "cowork", role: "tool", content: "Done.", key: "claude-tool-result:1234", toolID: conv.ToPGText("tool-1")},
		{name: "prompt", source: "cowork", role: "user", content: "hello", key: "claude-prompt:1234"},
		{name: "empty reply", source: "cowork", role: "assistant", content: "", key: "claude-reply:1234"},
		// Canonical ingestion trims whitespace and rejects blank replies. Zero
		// content metadata, rather than synthetic whitespace, models emptiness.
		{name: "encrypted reply", source: "cowork", role: "assistant", key: "claude-reply:1234", metadataFixture: true, contentBytes: pgtype.Int4{Int32: 5, Valid: true}, toolCallCount: pgtype.Int4{Int32: 0, Valid: true}, want: true},
		{name: "encrypted tool call", source: "cowork", role: "assistant", key: "claude-reply:1234", metadataFixture: true, contentBytes: pgtype.Int4{Int32: 5, Valid: true}, toolCallCount: pgtype.Int4{Int32: 1, Valid: true}},
		{name: "historical canonical reply", source: "cowork", role: "assistant", key: "claude-reply:1234", metadataFixture: true, want: true},
		{name: "known empty historical tool count", source: "cowork", role: "assistant", key: "claude-reply:1234", metadataFixture: true, contentBytes: pgtype.Int4{Int32: 0, Valid: true}},
		{name: "known tool call historical content", source: "cowork", role: "assistant", key: "claude-reply:1234", metadataFixture: true, toolCallCount: pgtype.Int4{Int32: 1, Valid: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestOrganizationsService(t)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			staff := *ac
			staff.IsAdmin = true
			ctx = contextvalues.SetAuthContext(ctx, &staff)
			chats := chatrepo.New(ti.conn)
			chatID, err := chats.UpsertChat(ctx, chatrepo.UpsertChatParams{ID: uuid.New(), ProjectID: *ac.ProjectID, OrganizationID: ac.ActiveOrganizationID})
			require.NoError(t, err)
			writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, nil)
			t.Cleanup(func() { _ = shutdown(t.Context()) })
			messageID := uuid.New()
			_, err = writer.WriteExternal(ctx, *ac.ProjectID, []chat.ExternalMessageWrite{{Params: chatrepo.CreateExternalChatMessageParams{
				ID: messageID, ChatID: chatID, ProjectID: *ac.ProjectID, Role: tc.role, Content: tc.content,
				Source: conv.ToPGText(tc.source), Origin: tc.origin, ExternalMessageID: conv.ToPGText(tc.key), ToolCalls: tc.toolCalls, ToolCallID: tc.toolID,
			}}})
			require.NoError(t, err)
			if tc.metadataFixture {
				err = orgrepo.New(ti.conn).SetSetupTaskReplyMetadataFixture(ctx, orgrepo.SetSetupTaskReplyMetadataFixtureParams{
					ProjectID: conv.ToNullUUID(*ac.ProjectID), ID: messageID,
					ContentBytes: tc.contentBytes, ToolCallCount: tc.toolCallCount,
				})
				require.NoError(t, err)
			}
			result, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{IncludeHidden: conv.PtrEmpty(true)})
			require.NoError(t, err)
			require.Equal(t, tc.want, setupTask(result.Tasks, "claude-org-instructions").CompletedByFact)
			require.False(t, setupTask(result.Tasks, "claude-plugin-registration").CompletedByFact)
		})
	}
}

// This is an organization Admin role, not a platform/staff administrator.
func TestService_ListSetupTasksExactOptionalCaptureForOrganizationAdmin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsServiceRBAC(t)
	seedOnboardingCatalog(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.False(t, ac.IsAdmin)
	key := "claude-org-instructions"
	for _, plan := range []string{"anthropic-team", "anthropic-enterprise"} {
		recordStack(ctx, t, ti, ac.ActiveOrganizationID, [2]string{"Anthropic", plan})
		listed, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{IncludeHidden: new(true)})
		require.NoError(t, err)
		require.Nil(t, setupTask(listed.Tasks, key), "the hidden list stays staff-only")
		exact, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{TaskKey: &key})
		require.NoError(t, err)
		require.Len(t, exact.Tasks, 1)
		require.Equal(t, key, exact.Tasks[0].Key)
		require.True(t, exact.Tasks[0].Hidden, "lookup does not change visibility")
		_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: key, Hidden: new(false)})
		requireOopsCode(t, err, oops.CodeForbidden)
	}
	// The exception is exact and allowlisted, not a way to read any hidden task.
	other, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{TaskKey: new("private-network"), IncludeHidden: new(true)})
	require.NoError(t, err)
	require.Empty(t, other.Tasks)
	denied, err := ti.service.ListSetupTasks(authztest.WithExactGrants(t, ctx), &gen.ListSetupTasksPayload{TaskKey: &key})
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Nil(t, denied)
	for _, vendors := range [][][2]string{nil, {{"Cursor", "cursor-teams"}}} {
		recordStack(ctx, t, ti, ac.ActiveOrganizationID, vendors...)
		ineligible, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{TaskKey: &key})
		require.NoError(t, err)
		require.Empty(t, ineligible.Tasks)
	}
	// A legacy vendor-only stack does not establish capture plan eligibility.
	recordStack(ctx, t, ti, ac.ActiveOrganizationID)
	require.NoError(t, orgrepo.New(ti.conn).InsertOrganizationOnboardingVendor(ctx, orgrepo.InsertOrganizationOnboardingVendorParams{
		OrganizationID: ac.ActiveOrganizationID, Vendor: "Anthropic", PlanSlug: pgtype.Text{},
	}))
	ineligible, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{TaskKey: &key})
	require.NoError(t, err)
	require.Empty(t, ineligible.Tasks)
}
