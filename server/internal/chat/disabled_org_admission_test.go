package chat_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/constants"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"github.com/stretchr/testify/require"
)

func TestLegacyChatAdmission_DisabledOrganization(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ti.service.TestingCompletionTokens()
	ctx := t.Context()
	_, err := usersrepo.New(ti.conn).UpsertUser(ctx, usersrepo.UpsertUserParams{ID: "chat-owner", Email: "chat-owner@example.invalid", DisplayName: "Chat owner"})
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{OrganizationID: ti.orgID, ProjectID: uuid.NullUUID{UUID: ti.projectID, Valid: true}, CreatedByUserID: "chat-owner", Name: "chat-test", KeyPrefix: "test", KeyHash: "test-hash", Scopes: []string{"chat"}})
	require.NoError(t, err)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	manager := chatsessions.NewManager(testenv.NewLogger(t), ti.conn, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	claims := chatsessions.ChatSessionClaims{OrgID: ti.orgID, ProjectID: ti.projectID.String(), ProjectSlug: ti.projectSlug, APIKeyID: key.ID.String(), UserID: "chat-owner"}
	token, jti, err := manager.GenerateToken(ctx, claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	request := httptest.NewRequest(http.MethodPost, "/rpc/chat.completions", nil)
	request.Header.Set(constants.ChatSessionsTokenHeader, token)
	request.Header.Set(constants.ProjectHeader, ti.projectSlug)

	assertAdmission := func(allowed bool) {
		t.Helper()
		for _, completion := range []bool{false, true} {
			_, _, err := ti.service.TestingAuthorizeCompletion(request, completion)
			if allowed {
				require.NoError(t, err)
			} else {
				var shareable *oops.ShareableError
				require.ErrorAs(t, err, &shareable)
				require.Equal(t, oops.CodeUnauthorized, shareable.Code)
			}
		}
	}
	assertAdmission(true)
	_, err = adminrepo.New(ti.conn).AdminDisableOrganization(ctx, ti.orgID)
	require.NoError(t, err)
	// Authorization reads the organization on every request, so a disable
	// applies at once even while the token's cached authority is still warm.
	assertAdmission(false)
	// A fresh manager exercises the cold denial too.
	manager = chatsessions.NewManager(testenv.NewLogger(t), ti.conn, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	assertAdmission(false)
	// Temporary staff suspension remains reversible; no credentials are deleted.
	_, err = adminrepo.New(ti.conn).AdminEnableOrganization(ctx, ti.orgID)
	require.NoError(t, err)
	// The disabled snapshot is bounded too; cold admission sees re-enablement.
	assertAdmission(false)
	manager = chatsessions.NewManager(testenv.NewLogger(t), ti.conn, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	assertAdmission(true)
	request.Header.Set(constants.ProjectHeader, "foreign-project")
	assertAdmission(false)
	request.Header.Set(constants.ProjectHeader, ti.projectSlug)
	require.NoError(t, manager.RevokeToken(ctx, jti))
	assertAdmission(false)
	expired, _, err := manager.GenerateToken(ctx, claims, "https://example.invalid", -60)
	require.NoError(t, err)
	request.Header.Set(constants.ChatSessionsTokenHeader, expired)
	assertAdmission(false)

	fresh, _, err := manager.GenerateToken(ctx, claims, "https://example.invalid", 3600)
	require.NoError(t, err)
	request.Header.Set(constants.ChatSessionsTokenHeader, fresh)
	assertAdmission(true)
	_, err = keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: ti.orgID})
	require.NoError(t, err)
	assertAdmission(true)
	manager = chatsessions.NewManager(testenv.NewLogger(t), ti.conn, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	assertAdmission(false)
}
