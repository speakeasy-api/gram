package chat_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/constants"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

func TestLoadChatPreservesAuthorityOutage(t *testing.T) {
	t.Parallel()
	assertChatLoadAuthorityOutage(t, "/rpc/chat.load")
}

func TestLoadChatOverviewPreservesAuthorityOutage(t *testing.T) {
	t.Parallel()
	assertChatLoadAuthorityOutage(t, "/rpc/chat.loadOverview")
}

func assertChatLoadAuthorityOutage(t *testing.T, path string) {
	t.Helper()
	ti := newTestChatService(t)
	ti.service.TestingCompletionTokens()
	_, err := usersrepo.New(ti.conn).UpsertUser(t.Context(), usersrepo.UpsertUserParams{ID: "outage-test-user", Email: "outage-test@example.invalid", DisplayName: "Outage test user"})
	require.NoError(t, err)
	raw, hash, prefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("test"))
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).CreateAPIKey(t.Context(), keysrepo.CreateAPIKeyParams{OrganizationID: ti.orgID, ProjectID: uuid.NullUUID{UUID: ti.projectID, Valid: true}, CreatedByUserID: "outage-test-user", Name: "outage-test", KeyPrefix: prefix, KeyHash: hash, Scopes: []string{"producer"}})
	require.NoError(t, err)
	chatID := seedChat(t, t.Context(), ti, "outage-test-user", "", "Outage test chat")
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	authorityDB, err := infra.CloneTestDatabase(t, "chat_authority_outage")
	require.NoError(t, err)
	authorityDB.Close()
	manager := chatsessions.NewManager(testenv.NewLogger(t), authorityDB, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	token, _, err := manager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{OrgID: ti.orgID, ProjectID: ti.projectID.String(), ProjectSlug: ti.projectSlug, APIKeyID: key.ID.String(), UserID: "outage-test-user"}, "https://example.invalid", 3600)
	require.NoError(t, err)
	mux := goahttp.NewMuxer()
	chat.Attach(mux, ti.service)
	call := func(apiKey, project string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path+"?id="+chatID.String(), nil)
		req.Header.Set(constants.ChatSessionsTokenHeader, token)
		req.Header.Set(constants.ProjectHeader, project)
		req.Header.Set(constants.APIKeyHeader, apiKey)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	missing := call("", ti.projectSlug)
	require.Equal(t, http.StatusServiceUnavailable, missing.Code, missing.Body.String())
	invalid := call("invalid-key", ti.projectSlug)
	require.Equal(t, http.StatusServiceUnavailable, invalid.Code, invalid.Body.String())
	alternate := call(raw, ti.projectSlug)
	require.Equal(t, http.StatusOK, alternate.Code, alternate.Body.String())
	wrongProject := call(raw, "unrelated-project")
	require.Equal(t, http.StatusForbidden, wrongProject.Code, wrongProject.Body.String())
	token = "invalid-token"
	invalidToken := call("", ti.projectSlug)
	require.Equal(t, http.StatusUnauthorized, invalidToken.Code, invalidToken.Body.String())
}
