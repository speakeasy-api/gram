package chat_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/chat"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// supportSessionCtx turns ctx into a support session on the caller's active
// organization holding an unrestricted chat:read grant.
func supportSessionCtx(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = support.ActiveOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	return authztest.WithExactGrants(t, supportCtx, authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource))
}

func redactedTitle(chatID uuid.UUID) string {
	return "Session " + chatID.String()[:8]
}

func TestListChats_SupportSessionRedactsTitles(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)

	canary := "canary-" + uuid.NewString()
	chatID := seedChat(t, ctx, ti, "someone-else", "", "title "+canary)

	res, err := ti.service.ListChats(supportSessionCtx(t, ctx), defaultPayload())
	require.NoError(t, err)
	require.Len(t, res.Chats, 1)
	require.Equal(t, chatID.String(), res.Chats[0].ID)
	require.Equal(t, redactedTitle(chatID), res.Chats[0].Title)
	for _, chat := range res.Chats {
		require.NotContains(t, chat.Title, canary)
	}
}

func TestListChats_SupportSessionRefusesSearch(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)

	canary := "canary-" + uuid.NewString()
	seedChat(t, ctx, ti, "someone-else", "", "title "+canary)

	payload := defaultPayload()
	payload.Search = &canary
	res, err := ti.service.ListChats(supportSessionCtx(t, ctx), payload)
	requireOopsCode(t, err, oops.CodeForbidden)
	require.Nil(t, res)
}

func TestListChats_GrantedSessionReturnsTitlesAndSearch(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)

	canary := "canary-" + uuid.NewString()
	chatID := seedChat(t, ctx, ti, "someone-else", "", "title "+canary)
	seedChat(t, ctx, ti, "someone-else", "", "unrelated")

	granted := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource))
	payload := defaultPayload()
	payload.Search = &canary
	res, err := ti.service.ListChats(granted, payload)
	require.NoError(t, err)
	require.Len(t, res.Chats, 1)
	require.Equal(t, chatID.String(), res.Chats[0].ID)
	require.Equal(t, "title "+canary, res.Chats[0].Title)
}

func TestListSessionLinks_SupportSessionRedactsTitles(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ctx := initSessionCtx(t, ti)

	canary := "canary-" + uuid.NewString()
	parentID := seedChat(t, ctx, ti, "someone-else", "", "parent "+canary)
	childID := seedChat(t, ctx, ti, "someone-else", "", "child "+canary)
	seedSessionLink(t, ctx, ti, parentID, &childID, "claude-code")

	res, err := ti.service.ListSessionLinks(supportSessionCtx(t, ctx), &gen.ListSessionLinksPayload{
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: nil,
		ChatIds:           []string{parentID.String()},
	})
	require.NoError(t, err)
	require.Len(t, res.Links, 1)
	link := res.Links[0]
	require.NotNil(t, link.ParentTitle)
	require.Equal(t, redactedTitle(parentID), *link.ParentTitle)
	require.NotNil(t, link.ChildTitle)
	require.Equal(t, redactedTitle(childID), *link.ChildTitle)
	require.NotContains(t, *link.ParentTitle+*link.ChildTitle, canary)
}
