package chat_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/chat"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const (
	demoChatMemberID   = "user_demo_member"
	demoChatVisitorAID = "user_visitor_alpha"
	demoChatVisitorBID = "user_visitor_beta"
)

// seedDemoChats seeds the demo organization with one chat each for a seeded
// member, another visitor, and the calling visitor. It returns a context acting
// as visitor B with the demo grant set, and each seeded user's chat id.
func seedDemoChats(t *testing.T, ti *chatTestInstance) (context.Context, map[string]uuid.UUID) {
	t.Helper()

	ctx := initSessionCtx(t, ti)
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          constants.DemoOrganizationID,
		Name:        "Acme Demo Workspace",
		Slug:        "acme-demo",
		WorkosID:    conv.ToPGTextEmpty(""),
		Whitelisted: conv.PtrToPGBool(nil),
	})
	require.NoError(t, err)

	for _, userID := range []string{demoChatMemberID, demoChatVisitorAID, demoChatVisitorBID} {
		_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{
			ID:          userID,
			Email:       userID + "@example.com",
			DisplayName: "Name of " + userID,
			PhotoUrl:    conv.PtrToPGText(nil),
			Admin:       false,
		})
		require.NoError(t, err)
	}
	_, err = orgrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, orgrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGText(demoChatMemberID),
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Acme Demo Project",
		Slug:           "acme-demo-project",
		OrganizationID: constants.DemoOrganizationID,
	})
	require.NoError(t, err)

	chatByUser := make(map[string]uuid.UUID, 3)
	for _, userID := range []string{demoChatMemberID, demoChatVisitorAID, demoChatVisitorBID} {
		chatID, err := repo.New(ti.conn).UpsertChat(ctx, repo.UpsertChatParams{
			ID:             uuid.New(),
			ProjectID:      project.ID,
			OrganizationID: constants.DemoOrganizationID,
			UserID:         conv.ToPGText(userID),
			ExternalUserID: conv.ToPGText("ext-" + userID),
			AgentID:        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			Title:          conv.ToPGText("chat of " + userID),
		})
		require.NoError(t, err)
		chatByUser[userID] = chatID

		accountID, err := riskrepo.New(ti.conn).CreateUserAccountForTest(ctx, riskrepo.CreateUserAccountForTestParams{
			OrganizationID:      constants.DemoOrganizationID,
			ExternalAccountUuid: uuid.NewString(),
			Email:               conv.ToPGText(userID + "@accounts.example.com"),
		})
		require.NoError(t, err)
		require.NoError(t, riskrepo.New(ti.conn).LinkChatUserAccountForTest(ctx, riskrepo.LinkChatUserAccountForTestParams{
			UserAccountID: uuid.NullUUID{UUID: accountID, Valid: true},
			ChatID:        chatID,
		}))

		_, err = testrepo.New(ti.conn).SeedCapturedAgentChatMessageFixture(ctx, testrepo.SeedCapturedAgentChatMessageFixtureParams{
			ChatID:          chatID,
			ProjectID:       uuid.NullUUID{UUID: project.ID, Valid: true},
			Role:            "user",
			Content:         "hello from " + userID,
			Generation:      0,
			ToolCalls:       nil,
			ContentRaw:      nil,
			UserID:          conv.ToPGText(userID),
			Source:          pgtype.Text{String: "", Valid: false},
			ContentAssetUrl: pgtype.Text{String: "", Valid: false},
			RiskAnalyzedAt:  pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
			CreatedAt:       pgtype.Timestamptz{Time: time.Now(), InfinityModifier: pgtype.Finite, Valid: true},
		})
		require.NoError(t, err)
	}

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	visitorB := *authCtx
	visitorB.ActiveOrganizationID = constants.DemoOrganizationID
	visitorB.OrganizationSlug = "acme-demo"
	visitorB.ProjectID = &project.ID
	visitorB.ProjectSlug = &project.Slug
	visitorB.UserID = demoChatVisitorBID
	visitorB.Email = new(demoChatVisitorBID + "@example.com")
	visitorB.AccountType = "demo"
	visitorBCtx := authz.GrantsToContext(contextvalues.SetAuthContext(ctx, &visitorB), authz.DemoScopeGrants())

	return visitorBCtx, chatByUser
}

func TestListChats_DemoOrganizationOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	visitorBCtx, chatByUser := seedDemoChats(t, ti)

	listed, err := ti.service.ListChats(visitorBCtx, defaultPayload())
	require.NoError(t, err)
	require.Len(t, listed.Chats, 3)

	byID := make(map[string]*gen.ChatOverview, len(listed.Chats))
	for _, chat := range listed.Chats {
		byID[chat.ID] = chat
	}

	visitorA := byID[chatByUser[demoChatVisitorAID].String()]
	require.NotNil(t, visitorA)
	require.Nil(t, visitorA.UserID)
	require.Nil(t, visitorA.ExternalUserID)
	require.Nil(t, visitorA.AccountEmail)

	for _, visibleID := range []string{demoChatMemberID, demoChatVisitorBID} {
		chat := byID[chatByUser[visibleID].String()]
		require.NotNil(t, chat)
		require.Equal(t, new(visibleID), chat.UserID)
		require.Equal(t, new("ext-"+visibleID), chat.ExternalUserID)
		require.Equal(t, new(visibleID+"@accounts.example.com"), chat.AccountEmail)
	}
}

func TestLoadChat_DemoOrganizationOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	visitorBCtx, chatByUser := seedDemoChats(t, ti)

	visitorA, err := ti.service.LoadChat(visitorBCtx, loadPayload(chatByUser[demoChatVisitorAID].String()))
	require.NoError(t, err)
	require.Nil(t, visitorA.UserID)
	require.Nil(t, visitorA.ExternalUserID)
	require.Nil(t, visitorA.AccountEmail)
	require.NotEmpty(t, visitorA.Messages)
	for _, msg := range visitorA.Messages {
		require.Nil(t, msg.UserID)
	}

	member, err := ti.service.LoadChat(visitorBCtx, loadPayload(chatByUser[demoChatMemberID].String()))
	require.NoError(t, err)
	require.Equal(t, new(demoChatMemberID), member.UserID)
	require.Equal(t, new("ext-"+demoChatMemberID), member.ExternalUserID)
	require.Equal(t, new(demoChatMemberID+"@accounts.example.com"), member.AccountEmail)
	require.NotEmpty(t, member.Messages)
	require.Equal(t, new(demoChatMemberID), member.Messages[0].UserID)

	own, err := ti.service.LoadChat(visitorBCtx, loadPayload(chatByUser[demoChatVisitorBID].String()))
	require.NoError(t, err)
	require.Equal(t, new(demoChatVisitorBID), own.UserID)
	require.Equal(t, new(demoChatVisitorBID+"@accounts.example.com"), own.AccountEmail)
}

func TestCountByUser_DemoOrganizationOmitsOtherVisitorIdentity(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	visitorBCtx, _ := seedDemoChats(t, ti)

	result, err := ti.service.CountByUser(visitorBCtx, &gen.CountByUserPayload{
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: nil,
		From:              nil,
		To:                nil,
		Limit:             10,
	})
	require.NoError(t, err)
	require.Equal(t, 3, result.Total)
	require.Len(t, result.Users, 3)

	visible := make(map[string]*gen.ChatUserSessionCount, 2)
	blanked := 0
	for _, user := range result.Users {
		require.Equal(t, 1, user.Count)
		if user.UserID == "" {
			blanked++
			require.Empty(t, user.Email)
			require.Empty(t, user.DisplayName)
			continue
		}
		visible[user.UserID] = user
	}
	require.Equal(t, 1, blanked, "another visitor's row keeps its count without identity")
	require.Len(t, visible, 2)
	for _, visibleID := range []string{demoChatMemberID, demoChatVisitorBID} {
		user := visible[visibleID]
		require.NotNil(t, user)
		require.Equal(t, visibleID+"@example.com", user.Email)
		require.Equal(t, "Name of "+visibleID, user.DisplayName)
	}
}

func TestListChats_DemoOrganizationIdentityFiltersSkipOtherVisitors(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	visitorBCtx, chatByUser := seedDemoChats(t, ti)

	list := func(mutate func(*gen.ListChatsPayload)) []string {
		t.Helper()
		payload := defaultPayload()
		mutate(payload)
		listed, err := ti.service.ListChats(visitorBCtx, payload)
		require.NoError(t, err)
		ids := make([]string, 0, len(listed.Chats))
		for _, chat := range listed.Chats {
			ids = append(ids, chat.ID)
		}
		return ids
	}

	require.Empty(t, list(func(p *gen.ListChatsPayload) { p.UserID = new(demoChatVisitorAID) }), "a filter on another visitor matches nothing")
	require.Empty(t, list(func(p *gen.ListChatsPayload) { p.ExternalUserID = new("ext-" + demoChatVisitorAID) }))
	require.Empty(t, list(func(p *gen.ListChatsPayload) { p.Search = new(demoChatVisitorAID + "@example.com") }), "search does not match another visitor's email")
	require.Empty(t, list(func(p *gen.ListChatsPayload) { p.Search = new(demoChatVisitorAID + "@accounts.example.com") }))

	member := chatByUser[demoChatMemberID].String()
	require.Equal(t, []string{member}, list(func(p *gen.ListChatsPayload) { p.UserID = new(demoChatMemberID) }))
	require.Equal(t, []string{member}, list(func(p *gen.ListChatsPayload) { p.Search = new(demoChatMemberID + "@example.com") }))
	own := chatByUser[demoChatVisitorBID].String()
	require.Equal(t, []string{own}, list(func(p *gen.ListChatsPayload) { p.Search = new(demoChatVisitorBID + "@accounts.example.com") }))

	// A chat with no internal owner is matched on identity only when its
	// external user id is visible.
	authCtx, ok := contextvalues.GetAuthContext(visitorBCtx)
	require.True(t, ok)
	unownedID := uuid.New()
	_, err := repo.New(ti.conn).UpsertChat(visitorBCtx, repo.UpsertChatParams{
		ID:             unownedID,
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: constants.DemoOrganizationID,
		UserID:         conv.ToPGTextEmpty(""),
		ExternalUserID: conv.ToPGText("external-visitor@example.com"),
		AgentID:        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Title:          conv.ToPGText("imported chat"),
	})
	require.NoError(t, err)
	require.Empty(t, list(func(p *gen.ListChatsPayload) { p.Search = new("external-visitor") }), "search does not match an unowned chat's hidden external id")
	require.Empty(t, list(func(p *gen.ListChatsPayload) { p.ExternalUserID = new("external-visitor@example.com") }))
	require.Len(t, list(func(p *gen.ListChatsPayload) { p.Search = new("imported chat") }), 1, "title search still matches")

	payload := defaultPayload()
	payload.Search = new("imported chat")
	listed, err := ti.service.ListChats(visitorBCtx, payload)
	require.NoError(t, err)
	require.Len(t, listed.Chats, 1)
	require.Nil(t, listed.Chats[0].ExternalUserID, "an unowned chat's hidden external id is not listed")

	loaded, err := ti.service.LoadChat(visitorBCtx, loadPayload(unownedID.String()))
	require.NoError(t, err)
	require.Nil(t, loaded.ExternalUserID, "an unowned chat's hidden external id is not loaded")
}

func TestCountByUser_DemoOrganizationCountsOtherVisitorsAsUnattributed(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	visitorBCtx, _ := seedDemoChats(t, ti)
	authCtx, ok := contextvalues.GetAuthContext(visitorBCtx)
	require.True(t, ok)
	for range 2 {
		_, err := repo.New(ti.conn).UpsertChat(visitorBCtx, repo.UpsertChatParams{
			ID:             uuid.New(),
			ProjectID:      *authCtx.ProjectID,
			OrganizationID: constants.DemoOrganizationID,
			UserID:         conv.ToPGText(demoChatVisitorAID),
			ExternalUserID: conv.ToPGText("ext-" + demoChatVisitorAID),
			AgentID:        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			Title:          conv.ToPGText("another chat"),
		})
		require.NoError(t, err)
	}

	result, err := ti.service.CountByUser(visitorBCtx, &gen.CountByUserPayload{
		SessionToken:      nil,
		ProjectSlugInput:  nil,
		ChatSessionsToken: nil,
		From:              nil,
		To:                nil,
		Limit:             1,
	})
	require.NoError(t, err)
	require.Equal(t, 5, result.Total)
	require.Len(t, result.Users, 1)
	require.Empty(t, result.Users[0].UserID, "another visitor's chats count as unattributed")
	require.Empty(t, result.Users[0].Email)
	require.Equal(t, 3, result.Users[0].Count)
}
