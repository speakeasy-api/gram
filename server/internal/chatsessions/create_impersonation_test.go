package chatsessions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	chatsessionsauth "github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Redis: true, Postgres: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
	}

	infra = res
	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("Failed to cleanup test infrastructure: %v", err)
	}

	os.Exit(code)
}

func TestCreate_RefusesLegacyImpersonatedSession(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		impersonatorEmail string
		wantStatus        int
	}{
		"member session":              {impersonatorEmail: "", wantStatus: http.StatusOK},
		"legacy impersonated session": {impersonatorEmail: "staff@example.com", wantStatus: http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			logger := testenv.NewLogger(t)
			tracerProvider := testenv.NewTracerProvider(t)
			conn, err := infra.CloneTestDatabase(t, "testdb")
			require.NoError(t, err)
			redisClient, err := infra.NewRedisClient(t, 0)
			require.NoError(t, err)
			sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billing.NewStubClient(logger, tracerProvider))
			ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, authCtx.SessionID)
			require.NotNil(t, authCtx.ProjectSlug)

			session, err := sessionManager.GetSession(ctx, *authCtx.SessionID)
			require.NoError(t, err)
			existing := session
			session.ImpersonatorEmail = tc.impersonatorEmail
			require.NoError(t, sessionManager.UpdateSession(ctx, existing, session))

			chatManager := chatsessionsauth.NewManager(logger, conn, redisClient, "test-jwt-secret", sessionManager)
			service := chatsessions.NewService(logger, tracerProvider, conn, sessionManager, chatManager,
				authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()))
			mux := goahttp.NewMuxer()
			chatsessions.Attach(mux, service)

			body, err := json.Marshal(map[string]any{"embed_origin": "https://example.com", "expires_after": 600})
			require.NoError(t, err)
			// The member holds the built-in Admin role's grants, as in a new
			// organization.
			req := httptest.NewRequestWithContext(authztest.WithAdminGrants(t.Context()), http.MethodPost, "/rpc/chatSessions.create", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(constants.SessionHeader, *authCtx.SessionID)
			req.Header.Set(constants.ProjectHeader, *authCtx.ProjectSlug)
			recorder := httptest.NewRecorder()
			mux.ServeHTTP(recorder, req)

			require.Equal(t, tc.wantStatus, recorder.Code, "body=%s", recorder.Body.String())
			if tc.wantStatus != http.StatusOK {
				require.NotContains(t, recorder.Body.String(), "client_token")
			}
		})
	}
}
