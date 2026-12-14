package triggers_test

import (
	"context"
	"log"
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authclients"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/triggers"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
		os.Exit(1)
	}

	infra = res

	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
		os.Exit(1)
	}

	os.Exit(code)
}

type stubEnvLoader struct {
	values map[string]string
}

func (s stubEnvLoader) Load(_ context.Context, _ uuid.UUID, _ toolconfig.SlugOrID) (map[string]string, error) {
	return s.values, nil
}

type testInstance struct {
	service        *triggers.Service
	app            *bgtriggers.App
	authClientsSvc *authclients.Service
	conn           *pgxpool.Pool
	enc            *encryption.Client
	organizationID string
	projectID      uuid.UUID
	environmentID  uuid.UUID
}

func newTestService(t *testing.T) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	ctx = authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeProjectRead, authCtx.ProjectID.String()),
		authz.NewGrant(authz.ScopeProjectWrite, authCtx.ProjectID.String()),
		authz.NewGrantWithSelector(authz.ScopeEnvironmentRead, authz.Selector{
			"resource_kind": "environment",
			"resource_id":   authz.WildcardResource,
			"project_id":    authCtx.ProjectID.String(),
		}),
	)

	envRow, err := environmentsrepo.New(conn).CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           "test",
		Slug:           "test-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	loader := stubEnvLoader{values: map[string]string{"SLACK_SIGNING_SECRET": "test-secret"}}

	serverURL, err := url.Parse("https://gram.test.local")
	require.NoError(t, err)

	auditLogger := audit.NewLogger()
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	enc := testenv.NewEncryptionClient(t)
	slackAppCreds := authclients.NewSlackAppCredentialStore(conn, authzEngine, enc)
	authClientsSvc := authclients.NewService(logger, tracerProvider, conn, sessionManager, authzEngine, auditLogger, enc)

	app := bgtriggers.NewApp(
		logger,
		conn,
		nil,
		loader,
		bgtriggers.NewTriggerDeliveryLogger(func(_ context.Context, _ bgtriggers.TriggerDeliveryLog) {}),
		auditLogger,
		serverURL,
		nil,
		nil,
		nil,
		cache.NoopCache,
		assistantidentity.New("https://platform.example.invalid", auditLogger),
	)
	app.SetSlackAppAuthClientLoader(slackAppCreds)

	svc := triggers.NewService(
		logger,
		tracerProvider,
		conn,
		sessionManager,
		authzEngine,
		app,
		auditLogger,
	)

	return ctx, &testInstance{
		service:        svc,
		app:            app,
		authClientsSvc: authClientsSvc,
		conn:           conn,
		enc:            enc,
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      *authCtx.ProjectID,
		environmentID:  envRow.ID,
	}
}
