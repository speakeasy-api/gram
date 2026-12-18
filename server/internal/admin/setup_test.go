package admin

import (
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/trialemails"
	"github.com/speakeasy-api/gram/server/internal/usage"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

var infra *testenv.Environment

// The compiled registry schema is immutable, so every fixture shares one
// instead of paying for a compile per test.
var loadRegistryValidator = sync.OnceValues(mcpregistry.LoadValidator)

// testOrganizationIssuerHosts are the hosts a new organization's MCP sign-in
// is served on in these tests.
var testOrganizationIssuerHosts = authserver.Hosts{ServerURL: "https://app.example.test", AuthenticationHostBaseURL: "https://id.example.test", PlatformHosts: nil}

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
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

// newTestAdminService builds the minimum Service needed to exercise admin
// handlers in tests. It wires the session store, login state cache, OIDC
// client, and verifier so handlers can run through auth-aware HTTP paths. The
// WorkOS field is left nil: a handler that needs it gets a service from
// newTestAdminServiceWithWorkOS instead.
func newTestAdminService(t *testing.T) (context.Context, *Service, *pgxpool.Pool) {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "admintestdb")
	require.NoError(t, err)

	return newTestAdminServiceOnDB(t, conn)
}

// newTestAdminServiceOnDB is newTestAdminService on a database the caller
// already cloned. Parallel cases that share one must not share organizations.
func newTestAdminServiceOnDB(t *testing.T, conn *pgxpool.Pool) (context.Context, *Service, *pgxpool.Pool) {
	t.Helper()

	ctx := t.Context()

	logger := testenv.NewLogger(t)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	adminCache := cache.NewRedisCacheAdapter(redisClient)
	enc, err := encryption.NewWithBytes(make([]byte, 32))
	require.NoError(t, err)
	sessions := NewSessionStore(
		cache.NewTypedObjectCache[Session](logger, adminCache, cache.SuffixNone),
		enc,
	)
	tracerProvider := testenv.NewTracerProvider(t)
	validator, err := loadRegistryValidator()
	require.NoError(t, err)
	svc := &Service{
		// Give each test service its own GitHub budget bucket in the shared Redis.
		pluginRepositoryGitHubLimit: ratelimit.New(ratelimit.NewRedisStore(redisClient), "admin-plugin-repository-github-test-"+uuid.NewString(), pluginRepositoryGitHubRate),

		registry:         mcpregistry.New(conn, validator),
		tracer:           tracerProvider.Tracer("admin_test"),
		logger:           logger,
		db:               conn,
		audit:            audit.NewLogger(),
		scopes:           remotemcp.NewStaffScopes(logger, conn, audit.NewLogger()),
		trial:            trialemails.NoopNotifier{},
		sessions:         sessions,
		loginStates:      cache.NewTypedObjectCache[LoginState](logger, adminCache, cache.SuffixNone),
		HookClientsCache: NewHookClientsCache(logger, adminCache, nil, nil),
		productFeatures:  productfeatures.NewClient(logger, tracerProvider, conn, redisClient),

		chatTranscriptBackfillSpeed: transcriptbackfill.NewSpeedLimit(redisClient),

		organizationIssuerHosts: testOrganizationIssuerHosts,
	}
	svc.oidc = newTestOIDCClient(t, userinfoOK("sub-admin", "operator@example.com"))
	svc.verifier = NewVerifier(logger, sessions, svc.oidc, adminCache)

	return ctx, svc, conn
}

func newTestAdminMeterService(t *testing.T) (context.Context, *Service, *pgxpool.Pool, clickhouse.Conn) {
	t.Helper()

	ctx, svc, db := newTestAdminService(t)
	meterConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	svc.billing = usage.NewBillingOperations(svc.logger, db, nil, nil, svc.audit, meterConn, staff.Organization{})
	return ctx, svc, db, meterConn
}

// newTestAdminServiceWithWorkOS is newTestAdminService with an identity provider
// attached, for the handlers that write to one.
func newTestAdminServiceWithWorkOS(t *testing.T, workos orgprovision.WorkOSVerifiedDomainCreator) (context.Context, *Service, *pgxpool.Pool) {
	t.Helper()

	ctx, svc, conn := newTestAdminService(t)
	svc.workos = workos

	return ctx, svc, conn
}

type fakeTrialNotifier struct {
	started     []string
	inactive    []string
	inactiveErr error
}

func newAdminWorkOSHTTPClient(t *testing.T, handler http.HandlerFunc) *workos.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	policy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), nil)
	require.NoError(t, err)
	return workos.NewClient(policy, "test-api-key", workos.ClientOpts{Endpoint: server.URL, ClientID: "test-client"})
}

func (f *fakeTrialNotifier) TrialStarted(_ context.Context, organizationID string) error {
	f.started = append(f.started, organizationID)
	return nil
}

func (f *fakeTrialNotifier) AdminAdded(context.Context, string, string) error {
	return nil
}

func (f *fakeTrialNotifier) TrialInactive(_ context.Context, organizationID string) error {
	f.inactive = append(f.inactive, organizationID)
	return f.inactiveErr
}
