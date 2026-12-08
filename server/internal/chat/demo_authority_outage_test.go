package chat_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
	"goa.design/goa/v3/security"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestSubmitFeedbackDemoAuthorityNeverBypassesReadOnly(t *testing.T) {
	t.Parallel()
	ti := newTestChatService(t)
	ti.service.TestingCompletionTokens()
	ctx := initSessionCtx(t, ti)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, err := orgrepo.New(ti.conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{ID: constants.DemoOrganizationID, Name: "Demo", Slug: "demo"})
	require.NoError(t, err)
	project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Demo project", Slug: "demo-project", OrganizationID: constants.DemoOrganizationID})
	require.NoError(t, err)
	ti.orgID, ti.projectID, ti.projectSlug = constants.DemoOrganizationID, project.ID, project.Slug
	chatID := seedChat(t, ctx, ti, ac.UserID, "", "Demo chat")
	sessionID := uuid.NewString()
	require.NoError(t, ti.sessions.StoreSession(ctx, sessions.Session{SessionID: sessionID, UserID: ac.UserID, ActiveOrganizationID: constants.DemoOrganizationID}))
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)
	manager := chatsessions.NewManager(testenv.NewLogger(t), ti.conn, redisClient, "test-secret", ti.sessions)
	ti.service.TestingSetChatSessions(manager)
	token, _, err := manager.GenerateToken(ctx, chatsessions.ChatSessionClaims{OrgID: ti.orgID, ProjectID: ti.projectID.String(), ProjectSlug: ti.projectSlug, UserID: ac.UserID, SessionID: &sessionID}, "https://example.invalid", 3600)
	require.NoError(t, err)
	mux := goahttp.NewMuxer()
	chat.Attach(mux, ti.service)
	call := func(session string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/rpc/chat.submitFeedback", strings.NewReader(`{"id":"`+chatID.String()+`","feedback":"success"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(constants.ChatSessionsTokenHeader, token)
		req.Header.Set(constants.SessionHeader, session)
		req.Header.Set(constants.ProjectHeader, ti.projectSlug)
		// The application middleware normally supplies the HTTP request context.
		req = req.WithContext(contextvalues.SetRequestContext(req.Context(), &contextvalues.RequestContext{Method: req.Method}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	// Both a fresh authority read and its cached allow must still run the gate.
	for range 2 {
		rec := call("")
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		require.Contains(t, rec.Body.String(), "read-only")
	}
	authorityDB, err := infra.CloneTestDatabase(t, "demo_authority_outage")
	require.NoError(t, err)
	authorityDB.Close()
	ti.service.TestingSetChatSessions(chatsessions.NewManager(testenv.NewLogger(t), authorityDB, redisClient, "test-secret", ti.sessions))
	// With no prior authenticated demo refusal, authority failure is a 503,
	// never permission to execute the write.
	unavailable := call("")
	require.Equal(t, http.StatusServiceUnavailable, unavailable.Code, unavailable.Body.String())
	// A demo session refuses first. JWT fallback must preserve that refusal,
	// even when its authority reader is unavailable.
	refused := call(sessionID)
	require.Equal(t, http.StatusForbidden, refused.Code, refused.Body.String())
	require.Contains(t, refused.Body.String(), "read-only")
	// Exercise the shared hooks in JWT-first order too. Today's producer-key
	// fallback endpoints are reads, but remembered outages must not erase a
	// later read-only refusal if these hooks are used for a write.
	writeCtx := contextvalues.SetRequestContext(t.Context(), &contextvalues.RequestContext{Method: http.MethodPost})
	writeCtx = context.WithValue(writeCtx, goa.ServiceKey, "chat")
	writeCtx = context.WithValue(writeCtx, goa.MethodKey, "submitFeedback")
	failedCtx, err := ti.service.JWTAuth(writeCtx, token, &security.JWTScheme{Name: constants.ChatSessionsTokenSecurityScheme})
	requireOopsCode(t, err, oops.CodeUnavailable)
	refusedCtx, err := ti.service.APIKeyAuth(failedCtx, sessionID, &security.APIKeyScheme{Name: constants.SessionSecurityScheme})
	// The outage currently masks the HTTP error code, not the refusal itself.
	requireOopsCode(t, err, oops.CodeUnavailable)
	require.ErrorIs(t, authz.PriorReadOnlyRefusal(refusedCtx), authz.ErrReadOnlyOrganization)
	_, err = ti.service.JWTAuth(refusedCtx, token, &security.JWTScheme{})
	require.ErrorIs(t, err, authz.ErrReadOnlyOrganization)
	requireOopsCode(t, err, oops.CodeForbidden)

	feedback, err := repo.New(ti.conn).ListUserFeedbackForChat(ctx, repo.ListUserFeedbackForChatParams{ChatID: chatID, ProjectID: ti.projectID})
	require.NoError(t, err)
	require.Empty(t, feedback)
}
