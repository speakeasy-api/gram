package analytics

import (
	"context"
	"log"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

var infra *testenv.Environment

const (
	// fixtureDaysAgo is how many days before today fixture events start.
	// ClickHouse drops telemetry rows 90 days after their timestamp, so
	// fixtures must stay recent. Two days leaves room for events a day and an
	// hour after the base without reaching the future.
	fixtureDaysAgo = 2

	// fixtureHourOfDay places the base mid-morning UTC, so events up to a day
	// and a few hours later stay on the next calendar day for day buckets.
	fixtureHourOfDay = 10
)

// recentFixtureTime returns 10:00 UTC two days ago, a base time for fixture
// events that stays inside ClickHouse's telemetry TTL whenever the tests run.
func recentFixtureTime() time.Time {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	return today.AddDate(0, 0, -fixtureDaysAgo).Add(fixtureHourOfDay * time.Hour)
}

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}

	infra = res
	code := m.Run()

	if err := cleanup(); err != nil {
		log.Fatalf("cleanup test infrastructure: %v", err)
	}

	os.Exit(code)
}

func newTestClickhouse(t *testing.T) clickhouse.Conn {
	t.Helper()

	conn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	return conn
}

type testInstance struct {
	service        *Service
	ch             clickhouse.Conn
	db             *pgxpool.Pool
	organizationID string
	projectID      string
	userID         string
}

// newTestService builds the service against a cloned database, a real
// ClickHouse, and an auth context with a project selected and admin grants.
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
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-test"), billingClient)
	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok, "auth context should be set")
	require.NotNil(t, authCtx.ProjectID, "auth context should select a project")

	chConn := newTestClickhouse(t)
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	return ctx, &testInstance{
		service:        NewService(logger, tracerProvider, conn, chConn, aivendorstest.NewStore(), sessionManager, authzEngine, nil),
		ch:             chConn,
		db:             conn,
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      authCtx.ProjectID.String(),
		userID:         authCtx.UserID,
	}
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, code, shareable.Code, "error: %v", err)
}
