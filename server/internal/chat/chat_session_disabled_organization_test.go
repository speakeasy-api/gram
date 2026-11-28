package chat_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgstatus"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// A chat session token minted before its organization was disabled is refused
// on the next request, and is admitted again once the organization is enabled.
func TestChatSession_RefusesTokenOfDisabledOrganization(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	manager := chatsessions.NewManager(testenv.NewLogger(t), redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	token, _, err := manager.GenerateToken(t.Context(), chatsessions.ChatSessionClaims{
		OrgID: ti.orgID, ProjectID: ti.projectID.String(), UserID: uuid.NewString(), SessionID: new(uuid.NewString()),
	}, "https://example.com", 3600)
	require.NoError(t, err)

	_, err = manager.Authorize(t.Context(), token)
	require.NoError(t, err)

	rows, err := adminrepo.New(ti.conn).AdminDisableOrganization(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be disabled")

	_, err = manager.Authorize(t.Context(), token)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	require.ErrorIs(t, err, orgstatus.ErrDisabled)

	request := httptest.NewRequest(http.MethodPost, "/rpc/chat.completions", nil)
	request.Header.Set(constants.ChatSessionsTokenHeader, token)
	_, _, _, err = ti.service.TestingAuthorizeCompletion(request, false)
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	require.ErrorIs(t, err, orgstatus.ErrDisabled)

	rows, err = adminrepo.New(ti.conn).AdminEnableOrganization(t.Context(), ti.orgID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be enabled")

	_, err = manager.Authorize(t.Context(), token)
	require.NoError(t, err)
}
