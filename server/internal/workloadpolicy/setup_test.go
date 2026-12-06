package workloadpolicy_test

import (
	"context"
	"log"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agentmanagement"
	agentsRepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/workloadpolicy"
)

// A Claude Tag trust policy, which is the shape this API was reduced to serve:
// the organization is fixed, and the trailing agent id is minted per Slack
// channel and never shown in Anthropic's console, so it cannot be admitted
// exactly in advance.
const (
	anthropicIssuer = "https://identity.anthropic.com"
	anthropicJWKS   = "https://identity.anthropic.com/.well-known/jwks.json"
	fleetStem       = "wimse://identity.anthropic.com/org/org-abc/agent/"
	fleetRule       = fleetStem + "*"
	channelOne      = fleetStem + "agent-111"
)

// testServerURL is the deployment's server URL, where shared authorization
// servers are served.
const testServerURL = "https://gram.example.com"

// testAuthenticationHostURL is the deployment's authentication host, where
// shared authorization servers of issuers pinned to or opted in to it are
// served.
const testAuthenticationHostURL = "https://id.example.com"

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: false})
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

type testInstance struct {
	service *workloadpolicy.Service

	// agents is the agent management service over the same database, for
	// lifecycle changes that reach into the workload policy.
	agents *agentmanagement.Service

	conn      *pgxpool.Pool
	orgID     string
	projectID uuid.UUID
	userID    string
}

// newTestService builds the service against a cloned database and a dashboard
// session context with admin grants. Its incidental context project is not an
// explicit selection; resolve must ignore it unless the payload names a project.
func newTestService(t *testing.T) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)

	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("workloadpolicy-"+uuid.NewString()), billing.NewStubClient(logger, tracerProvider))
	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	service := workloadpolicy.NewService(logger, tracerProvider, conn, sessionManager, authzEngine, audit.NewLogger(), authserver.Hosts{ServerURL: testServerURL, AuthenticationHostBaseURL: testAuthenticationHostURL, PlatformHosts: nil}, ratelimit.NewRedisStore(redisClient))

	agents := agentmanagement.NewService(logger, tracerProvider, conn, sessionManager, authzEngine, audit.NewLogger(), nil, nil)

	return ctx, &testInstance{
		service:   service,
		agents:    agents,
		conn:      conn,
		orgID:     authCtx.ActiveOrganizationID,
		projectID: *authCtx.ProjectID,
		userID:    authCtx.UserID,
	}
}

// newAgent creates an agent whose policy grants what enrolling a device needs:
// org:device_agent_sync, and no hooks grant.
func newAgent(t *testing.T, ctx context.Context, ti *testInstance, name string) uuid.UUID {
	t.Helper()

	agentID := newAgentWithoutDeviceGrants(t, ctx, ti, name)
	seedAgentGrant(t, ctx, ti, agentID, authz.ScopeOrgDeviceAgentSync)
	return agentID
}

func newAgentWithoutDeviceGrants(t *testing.T, ctx context.Context, ti *testInstance, name string) uuid.UUID {
	t.Helper()

	agent, err := agentsRepo.New(ti.conn).CreateAgent(ctx, agentsRepo.CreateAgentParams{
		OrganizationID: ti.orgID,
		OwnerUserID:    ti.userID,
		ProjectID:      conv.ToNullUUID(ti.projectID),
		Name:           name,
	})
	require.NoError(t, err)

	return agent.ID
}

func seedAgentGrant(t *testing.T, ctx context.Context, ti *testInstance, agentID uuid.UUID, scope authz.Scope) {
	t.Helper()

	selectors, err := authz.NewSelector(scope, ti.orgID).MarshalJSON()
	require.NoError(t, err)
	_, err = accessrepo.New(ti.conn).UpsertPrincipalGrant(ctx, accessrepo.UpsertPrincipalGrantParams{
		OrganizationID: ti.orgID,
		PrincipalUrn:   urn.NewPrincipal(urn.PrincipalTypeAgent, agentID.String()),
		Scope:          string(scope),
		Selectors:      selectors,
	})
	require.NoError(t, err)
}

// withScopes replaces the caller's grants with exactly the ones named, so a
// test can assert what a workload:read holder can and cannot do.
func withScopes(t *testing.T, ctx context.Context, ti *testInstance, scopes ...authz.Scope) context.Context {
	t.Helper()

	grants := make([]authz.Grant, 0, len(scopes))
	for _, scope := range scopes {
		grants = append(grants, authz.NewGrant(scope, ti.orgID))
	}

	return authztest.WithExactGrants(t, ctx, grants...)
}

// withoutProject returns ctx with the caller's project cleared, as a dashboard
// session arrives before an explicit project header has been resolved.
func withoutProject(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	orgOnly := *authCtx
	orgOnly.ProjectID = nil
	orgOnly.ProjectSlug = nil

	return contextvalues.SetAuthContext(ctx, &orgOnly)
}

// selectedProject returns the test project's slug, for a session payload that
// selects the project explicitly and so reads and writes both tiers.
func selectedProject(t *testing.T, ctx context.Context, ti *testInstance) *string {
	t.Helper()

	project, err := projectsrepo.New(ti.conn).GetProjectByID(ctx, ti.projectID)
	require.NoError(t, err)

	return &project.Slug
}

// asAPIKey returns ctx as a legacy API key arrives: the key names the project
// already on the context, independently of an explicit header. A legacy key
// skips RBAC enforcement, so scope tests stay on the session context.
func asAPIKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()
	var shareErr *oops.ShareableError
	require.ErrorAs(t, err, &shareErr)
	require.Equal(t, code, shareErr.Code, "error: %v", err)
}
