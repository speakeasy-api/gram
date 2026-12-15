package aiintegrations

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/chat"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/contentmac/contentmactest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/stretchr/testify/require"
)

func TestGeminiImportStoresTranscriptsIdempotentlyAndLinksOwner(t *testing.T) {
	t.Parallel()
	ctx, conn, store, orgID := newStoreTestDB(t)
	matterID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	created := upsertGeminiConfigWithTx(t, ctx, conn, store, orgID, geminiTestSettings(), true)
	cfg := created.Config
	user, err := usersrepo.New(conn).UpsertUser(ctx, usersrepo.UpsertUserParams{ID: "user_" + uuid.NewString(), Email: "person@example.com", DisplayName: "Example Person", PhotoUrl: conv.ToPGTextEmpty(""), Admin: false})
	require.NoError(t, err)
	require.NoError(t, testrepo.New(conn).CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: orgID, UserID: conv.ToPGText(user.ID)}))
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), conn, nil)
	t.Cleanup(func() { _ = shutdown(context.Background()) })
	beats := 0
	svc := NewGeminiImportService(testenv.NewLogger(t), conn, nil, writer, func(context.Context, string, int) { beats++ }, contentmactest.Keyring{})
	earlier := strings.ReplaceAll(syntheticGeminiDocument("person@example.com", "conversation-1", syntheticGeminiTurn), "Synthetic &amp; example", "Earlier title")
	laterTurn := strings.ReplaceAll(syntheticGeminiTurn, "2026-01-02T03:04:05+0000", "2026-01-03T03:04:05+0000")
	later := strings.ReplaceAll(syntheticGeminiDocument("person@example.com", "conversation-1", laterTurn), "Synthetic &amp; example", "Latest title")
	// Latest archive deliberately arrives first; creation and last-activity
	// metadata must not depend on Google's file ordering.
	files := []geminiExportFile{syntheticGeminiZIP(t,
		geminiExportFile{Name: "later.xml", Content: []byte(later)},
		geminiExportFile{Name: "earlier.xml", Content: []byte(earlier)},
	)}
	require.NoError(t, svc.writeExport(ctx, cfg, files))
	require.NoError(t, svc.writeExport(ctx, cfg, files))
	chats, err := chatrepo.New(conn).ListChats(ctx, chatrepo.ListChatsParams{ProjectID: cfg.ProjectID, ExternalUserID: "", UserID: "", Search: "", AssistantID: "", SortBy: "created_at", SortOrder: "desc", MinRiskScore: -1, PageLimit: 10})
	require.NoError(t, err)
	require.Len(t, chats, 1)
	chatID := chats[0].ID
	chatRow, err := chatrepo.New(conn).GetChat(ctx, chatrepo.GetChatParams{ID: chatID, ProjectID: cfg.ProjectID})
	require.NoError(t, err)
	require.Equal(t, user.ID, chatRow.UserID.String)
	require.Equal(t, geminiExternalChatID(matterID, "person@example.com", "conversation-1"), chatRow.ExternalChatID.String)
	require.Equal(t, "Latest title", chatRow.Title.String)
	require.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), chatRow.CreatedAt.Time.UTC())
	require.Equal(t, time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC), chatRow.UpdatedAt.Time.UTC())
	messages, err := chatrepo.New(conn).ListChatMessages(ctx, chatrepo.ListChatMessagesParams{ChatID: chatID, ProjectID: cfg.ProjectID})
	require.NoError(t, err)
	require.Len(t, messages, 4, "overlapping exports must not duplicate turns")
	roles := map[string]bool{}
	for _, message := range messages {
		roles[message.Role] = true
		require.Equal(t, user.ID, message.UserID.String)
		require.Equal(t, "person@example.com", message.ExternalUserID.String)
		require.Equal(t, "gemini", message.Source.String)
		require.Equal(t, "synthetic-model", message.Model.String)
	}
	require.Equal(t, map[string]bool{"user": true, "assistant": true}, roles)
	require.Positive(t, beats)

	// Turns without a request id are keyed by their content, so the stored key
	// is a per-organization HMAC, not the unkeyed digest.
	type storedTurn struct {
		role string
		at   time.Time
	}
	legacyIDs := map[string]storedTurn{}
	require.NoError(t, parseGeminiExport(ctx, files, func(turn geminiTurn) error {
		for _, role := range []string{"user", "assistant"} {
			legacyIDs["gemini:"+turn.ID+":"+role] = storedTurn{role: role, at: turn.Timestamp}
		}
		return nil
	}))
	for _, message := range messages {
		require.True(t, strings.HasPrefix(message.ExternalMessageID.String, "gemini:mac:v2:"), message.ExternalMessageID.String)
		_, legacy := legacyIDs[message.ExternalMessageID.String]
		require.False(t, legacy)
	}

	// Rows imported before keying carry the unkeyed digest; a re-import must
	// still find them rather than add duplicates. An interrupted legacy import
	// can hold a prompt without its reply: the reply is written keyed.
	legacyDoc := strings.ReplaceAll(syntheticGeminiDocument("person@example.com", "conversation-2", syntheticGeminiTurn+laterTurn), "Synthetic &amp; example", "Legacy title")
	legacyFiles := []geminiExportFile{syntheticGeminiZIP(t, geminiExportFile{Name: "legacy.xml", Content: []byte(legacyDoc)})}
	legacyChat, err := chatrepo.New(conn).UpsertExternalChat(ctx, chatrepo.UpsertExternalChatParams{
		ID: uuid.New(), ProjectID: cfg.ProjectID, OrganizationID: cfg.OrganizationID,
		UserID: conv.ToPGText(user.ID), ExternalUserID: conv.ToPGText("person@example.com"),
		ExternalChatID: conv.ToPGText(geminiExternalChatID(matterID, "person@example.com", "conversation-2")), Title: conv.ToPGText("Legacy title"),
		CreatedAt: conv.ToPGTimestamptz(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), UpdatedAt: conv.ToPGTimestamptz(time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)), PreferStoredTitle: false,
	})
	require.NoError(t, err)
	var seeded []chat.ExternalMessageWrite
	promptOnlyID := ""
	require.NoError(t, parseGeminiExport(ctx, legacyFiles, func(turn geminiTurn) error {
		rows := geminiMessageRows(cfg, legacyChat.ID, user.ID, turn, map[string]string{"user": turn.ID, "assistant": turn.ID})
		if promptOnlyID == "" {
			promptOnlyID = turn.ID
			rows = rows[:1]
		}
		seeded = append(seeded, rows...)
		return nil
	}))
	require.Len(t, seeded, 3)
	_, err = writer.WriteExternal(ctx, cfg.ProjectID, seeded)
	require.NoError(t, err)

	require.NoError(t, svc.writeExport(ctx, cfg, legacyFiles))
	messages, err = chatrepo.New(conn).ListChatMessages(ctx, chatrepo.ListChatMessagesParams{ChatID: legacyChat.ID, ProjectID: cfg.ProjectID})
	require.NoError(t, err)
	require.Len(t, messages, 4, "a re-import matches turns stored under the unkeyed digest")
	for _, message := range messages {
		id := message.ExternalMessageID.String
		if strings.HasPrefix(id, "gemini:"+promptOnlyID+":") {
			require.Equal(t, "user", message.Role, "only the committed prompt keeps its unkeyed id")
			continue
		}
		if message.Role == "assistant" && strings.HasPrefix(id, "gemini:mac:") {
			require.True(t, strings.HasPrefix(id, "gemini:mac:v2:"), id)
		}
	}
	keyedReplies := 0
	for _, message := range messages {
		if strings.HasPrefix(message.ExternalMessageID.String, "gemini:mac:v2:") {
			keyedReplies++
		}
	}
	require.Equal(t, 1, keyedReplies, "the reply missing from the legacy import is written under the current key")
}
