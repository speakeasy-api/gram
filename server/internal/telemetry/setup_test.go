package telemetry_test

import (
	"context"
	"log"
	"log/slog"
	"os"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"

	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/telemetry/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

var (
	infra *testenv.Environment
)

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res

	code := m.Run()

	if err = cleanup(); err != nil {
		log.Fatalf("Failed to cleanup test infrastructure: %v", err)
	}

	os.Exit(code)
}

type testInstance struct {
	coverage           *telemetry.SupportCoverage
	telemLogger        *telemetry.Logger
	service            *telemetry.Service
	authz              *authz.Engine
	features           *feature.InMemory
	logger             *slog.Logger
	conn               *pgxpool.Pool
	chConn             clickhouse.Conn
	chClient           *repo.Queries
	sessionManager     *sessions.Manager
	orgID              string
	projectID          string
	disabledLogsOrgID  string
	enabledToolIOOrgID string
}

func newTestLogsService(t *testing.T) (context.Context, *testInstance) {
	t.Helper()

	return newTestLogsServiceWithSessionCapture(t, true)
}

func newTestLogsServiceWithSessionCapture(t *testing.T, sessionCapture bool) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)

	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-test"), billingClient)

	chatSessionsManager := chatsessions.NewManager(logger, conn, redisClient, "test-jwt-secret", sessionManager)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	chConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)

	chClient := repo.New(chConn)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context should be set")

	// log:read and chat:read are held by no system role, so the admin fixture is
	// granted them on its project explicitly, as an administrator would through
	// a custom role.
	ctx = authztest.WithAdminGrants(ctx,
		authz.NewGrant(authz.ScopeLogRead, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeChatRead, authCtx.ProjectID.String()),
	)

	disabledLogsOrgID := uuid.New().String()
	logsEnabled := func(_ context.Context, orgID string) (bool, error) {
		if orgID == disabledLogsOrgID {
			return false, nil
		}

		return true, nil
	}

	enabledToolIOOrgID := uuid.New().String()
	toolIOLogsEnabled := func(_ context.Context, orgID string) (bool, error) {
		if orgID == enabledToolIOOrgID {
			return true, nil
		}
		return false, nil
	}

	sessionCaptureEnabled := func(_ context.Context, _ string) (bool, error) {
		return sessionCapture, nil
	}

	posthogClient := posthog.New(ctx, logger, "test-posthog-key", "test-posthog-host", "")

	telemLogger := telemetry.NewLogger(ctx, logger, testenv.NewTracerProvider(t), testenv.NewMeterProvider(t), chConn, logsEnabled, toolIOLogsEnabled, telemetry.NewUserInfoResolver(logger, conn, cache.NewRedisCacheAdapter(redisClient)), telemetry.NewNoopLogPublisher(testenv.NewLogger(t)))
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	coverage := telemetry.NewSupportCoverage(conn, chConn)
	features := &feature.InMemory{}
	svc := telemetry.NewService(logger, tracerProvider, conn, chConn, chConn, sessionManager, chatSessionsManager, logsEnabled, sessionCaptureEnabled, posthogClient, authzEngine, features)

	return ctx, &testInstance{
		service:            svc,
		authz:              authzEngine,
		features:           features,
		coverage:           coverage,
		telemLogger:        telemLogger,
		logger:             logger,
		conn:               conn,
		chConn:             chConn,
		chClient:           chClient,
		sessionManager:     sessionManager,
		orgID:              authCtx.ActiveOrganizationID,
		projectID:          authCtx.ProjectID.String(),
		disabledLogsOrgID:  disabledLogsOrgID,
		enabledToolIOOrgID: enabledToolIOOrgID,
	}
}

func switchOrganizationInCtx(t *testing.T, ctx context.Context, newOrgID string) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context should be set")

	// Use a different org ID which won't have logs enabled
	// This org won't have the logs feature enabled
	authCtx.ActiveOrganizationID = newOrgID
	authCtx.OrganizationSlug = "organization-456"

	return contextvalues.SetAuthContext(ctx, authCtx)
}
