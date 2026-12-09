package risk_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/transcriptstoretest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/judgemessage"
	"github.com/speakeasy-api/gram/server/internal/message"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
)

// In encrypted mode a finding is still revealed, and the judge's evidence
// window still holds the conversation: both open the transcript, the only
// copy of each body.
func TestEncryptedMode_RevealAndJudgeWindowOpenTranscripts(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID
	queries := riskrepo.New(ti.conn)
	chatID, err := queries.CreateChatForTest(ctx, riskrepo.CreateChatForTestParams{ProjectID: projectID, OrganizationID: orgID, UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{}})
	require.NoError(t, err)

	secret := "AKIAIOSFODNN7EXAMPLE"
	content := "please rotate " + secret + " before the audit"
	toolSecret := "sk_live_json_path_12345"
	args := `{"query":"select 1","credential":"` + toolSecret + `"}`
	ids := make([]uuid.UUID, 0, 7)
	for i := range 3 {
		id, err := queries.CreateChatMessageForTest(ctx, riskrepo.CreateChatMessageForTestParams{ChatID: chatID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, Content: fmt.Sprintf("message %d", i), UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{}})
		require.NoError(t, err)
		ids = append(ids, id)
	}
	contentID, err := queries.CreateChatMessageForTest(ctx, riskrepo.CreateChatMessageForTestParams{ChatID: chatID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, Content: content, UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{}})
	require.NoError(t, err)
	ids = append(ids, contentID)
	toolID, err := queries.CreateChatMessageWithToolCallsForTest(ctx, riskrepo.CreateChatMessageWithToolCallsForTestParams{
		ChatID: chatID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, Role: "assistant", Content: "running a query",
		ToolCalls: []byte(`[{"id":"call_77","function":{"name":"run_query","arguments":` + strconv.Quote(args) + `}}]`),
	})
	require.NoError(t, err)
	ids = append(ids, toolID)
	for i := range 2 {
		id, err := queries.CreateChatMessageForTest(ctx, riskrepo.CreateChatMessageForTestParams{ChatID: chatID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, Content: fmt.Sprintf("later %d", i), UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{}})
		require.NoError(t, err)
		ids = append(ids, id)
	}

	target := judgemessage.New(message.User, "", content)
	target.AnchorID, target.ChatID = contentID, chatID
	plainWindow, err := judgemessage.NewWindowLoader(ti.conn, nil).Load(ctx, orgID, projectID.String(), target)
	require.NoError(t, err)

	store := transcriptstoretest.NewStore(t, ti.conn, orgID)
	encrypted := transcriptstoretest.EncryptExisting(t, ti.conn, store, orgID, projectID, chatID, ids)
	ti.service.WithTranscripts(encrypted)

	encryptedWindow, err := judgemessage.NewWindowLoader(ti.conn, encrypted).Load(ctx, orgID, projectID.String(), target)
	require.NoError(t, err)
	require.Equal(t, plainWindow, encryptedWindow, "the judge sees the same evidence window")
	require.Len(t, encryptedWindow.Messages, 5)

	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.Grant{Scope: authz.ScopeOrgAdmin, Selector: authz.NewSelector(authz.ScopeOrgAdmin, orgID)},
		authz.NewGrant(authz.ScopeChatRead, chatID.String()),
	)
	start := strings.Index(content, secret)
	contentRow := insertUnmaskFinding(t, ti, unmaskFinding{
		orgID: orgID, projectID: projectID.String(), chatMessageID: contentID.String(), chatID: chatID.String(),
		startPos: int32(start), endPos: int32(start + len(secret)), matchLen: uint32(len(secret)),
		matchRedacted: "AKIA**************LE", surface: "content",
	})
	res, err := ti.service.UnmaskRiskResult(ctx, &gen.UnmaskRiskResultPayload{ID: contentRow.String()})
	require.NoError(t, err)
	require.Equal(t, secret, res.Match)
	require.Equal(t, "available", res.RevealState)

	argsStart := strings.Index(args, toolSecret)
	toolRow := insertUnmaskFinding(t, ti, unmaskFinding{
		orgID: orgID, projectID: projectID.String(), chatMessageID: toolID.String(), chatID: chatID.String(),
		startPos: int32(argsStart), endPos: int32(argsStart + len(toolSecret)), matchLen: uint32(len(toolSecret)),
		surface: "tool_args", field: "tool.args", toolCallID: "call_77",
	})
	res, err = ti.service.UnmaskRiskResult(ctx, &gen.UnmaskRiskResultPayload{ID: toolRow.String()})
	require.NoError(t, err)
	require.Equal(t, toolSecret, res.Match)
}
