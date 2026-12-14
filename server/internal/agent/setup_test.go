package agent_test

import (
	"context"
	"log"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/agent"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/aivendors/aivendorstest"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	directoryrepo "github.com/speakeasy-api/gram/server/internal/directory/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz/mcpauthztest"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	"github.com/speakeasy-api/gram/server/internal/plugins/marketplacetokens/marketplacetokenstest"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

const testServerURL = "https://app.getgram.ai"

// testSiteURL is the dashboard base that plugin server links are built on.
const testSiteURL = "https://dashboard.getgram.ai"

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true, Redis: true, ClickHouse: true})
	if err != nil {
		log.Fatalf("Failed to launch test infrastructure: %v", err)
		os.Exit(1)
	}
	infra = res
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("Failed to cleanup test infrastructure: %v", err)
		os.Exit(1)
	}
	os.Exit(code)
}

// stubProductFeatures controls org feature state without database rows. The
// session-portability endpoints are the only feature-gated agent surface;
// tests flip the field to exercise the gate.
type stubProductFeatures struct {
	sessionPortability bool
}

func (s *stubProductFeatures) IsFeatureEnabled(_ context.Context, _ string, feature productfeatures.Feature) (bool, error) {
	if feature == productfeatures.FeatureSessionPortability {
		return s.sessionPortability, nil
	}
	return false, nil
}

type testInstance struct {
	service   *agent.Service
	conn      *pgxpool.Pool
	chConn    clickhouse.Conn
	orgID     string
	projectID uuid.UUID
	features  *stubProductFeatures
	// blobs is the same store the service writes handoff documents to, so
	// tests can assert a burned handoff left nothing behind in it.
	blobs assets.BlobStore
	// deviceAgentTokens mints the device-agent tokens the service accepts.
	deviceAgentTokens *deviceagenttoken.Issuer
	// redis backs rate limiters a test attaches to the service.
	redis *redis.Client
	// sessions and authz are the dependencies an access service attached to
	// the agent service is built from.
	sessions *sessions.Manager
	authz    *authz.Engine
}

// newTestAgentService clones a fresh DB, seeds the mock org + a project (via
// InitAuthContext), and wires a real agent.Service. The agent handler reads
// only the auth context's org and queries the DB — it does not run authz
// checks — so no role grants are seeded.
func newTestAgentService(t *testing.T) (context.Context, *testInstance) {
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
	// The device agent authenticates with an org-scoped key, so the default
	// context represents the org install key (`agent` scope) — getPlugins treats
	// the vouched `email` param as authoritative on this path. Per-user-key
	// behavior is exercised explicitly via withPerUserKeyAuth.
	authCtx.APIKeyScopes = []string{"agent", "agent_user"}

	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient(), authz.EngineOpts{AdmitPrincipalCredential: runtimepolicy.AdmitPrincipalCredential, AdmitWorkloadSession: runtimepolicy.AdmitWorkloadSession})

	features := &stubProductFeatures{sessionPortability: true}
	blobs := assetstest.NewTestBlobStore(t)

	// A real telemetry logger over the test ClickHouse so AI scan reports can
	// be round-tripped through storage in tests.
	chConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)
	enabled := func(context.Context, string) (bool, error) { return true, nil }
	telemetryLogger := telemetry.NewLogger(ctx, logger, tracerProvider, testenv.NewMeterProvider(t), chConn, enabled, enabled, nil, telemetry.NewNoopLogPublisher(logger))

	serverURL, err := url.Parse(testServerURL)
	require.NoError(t, err)
	siteURL, err := url.Parse(testSiteURL)
	require.NoError(t, err)
	orgHosts := orghost.New(orghost.Config{ServerURL: serverURL, SiteURL: siteURL})
	deviceAgentTokens := deviceagenttoken.New(mcpauthztest.NewIssuer(t), conn)
	svc := agent.NewService(aivendorstest.NewStore(), logger, tracerProvider, conn, sessionManager, authzEngine, audit.NewLogger(), features, testServerURL, orgHosts, blobs, telemetryLogger, nil, deviceAgentTokens, marketplacetokenstest.Tokens(t, conn))

	return ctx, &testInstance{
		service:           svc,
		conn:              conn,
		chConn:            chConn,
		orgID:             authCtx.ActiveOrganizationID,
		projectID:         *authCtx.ProjectID,
		features:          features,
		blobs:             blobs,
		deviceAgentTokens: deviceAgentTokens,
		redis:             redisClient,
		sessions:          sessionManager,
		authz:             authzEngine,
	}
}

// withPlatformAdmin rewrites the request's auth context to look like a
// Speakeasy platform administrator, which is what allows editing the
// platform-admin-only configuration keys (update_channel, blocked_versions).
func withPlatformAdmin(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	clone := *authCtx
	clone.IsAdmin = true
	return contextvalues.SetAuthContext(ctx, &clone)
}

// withPerUserKeyAuth rewrites the request's auth context to look like a per-user
// device-agent key (minted by token-exchange or manual enrollment): it carries
// only the `agent_user` scope, and its owner email IS the enrolled developer.
// getPlugins must therefore attribute to the key owner and ignore any vouched
// `email` param.
func withPerUserKeyAuth(t *testing.T, ctx context.Context, ownerEmail string) context.Context {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	clone := *authCtx
	clone.Email = &ownerEmail
	clone.APIKeyScopes = []string{"agent_user"}
	clone.SessionID = nil
	return contextvalues.SetAuthContext(ctx, &clone)
}

// publishMarketplace gives a project a marketplace token, which is what makes
// its marketplace visible to the agent endpoint (the query requires one). An
// empty token leaves the connection without one.
func publishMarketplace(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, token string) {
	t.Helper()
	_, err := pluginsrepo.New(conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID:      projectID,
		InstallationID: 1,
		RepoOwner:      "speakeasy",
		RepoName:       "plugins-" + token, // unique per (installation, owner, repo)
	})
	require.NoError(t, err)
	// Most delivery tests model an already opted-in marketplace.
	_, err = pluginsrepo.New(conn).UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{
		ProjectID:               projectID,
		SetObservabilityEnabled: true,
		ObservabilityEnabled:    pgtype.Bool{Bool: true, Valid: true},
	})
	require.NoError(t, err)
	if token != "" {
		marketplacetokenstest.Plant(t, conn, projectID, token)
	}
}

// seedProject creates an additional project in an existing org, used to exercise
// multi-project orgs (e.g. the default-project selection in GetAgentPluginSet).
func seedProject(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID, slug string) uuid.UUID {
	t.Helper()
	p, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           slug,
		Slug:           slug,
		OrganizationID: orgID,
	})
	require.NoError(t, err)
	return p.ID
}

// setMarketplaceOverride sets a project's per-project marketplace name override,
// the same row UpdateMarketplaceSettings writes. Used to exercise the agent
// emitting a project's published (override) name rather than the org default.
func setMarketplaceOverride(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, name string) {
	t.Helper()
	_, err := pluginsrepo.New(conn).UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{
		ProjectID:               projectID,
		SetMarketplaceName:      true,
		MarketplaceName:         pgtype.Text{String: name, Valid: true},
		SetObservabilityEnabled: false,
		ObservabilityEnabled:    pgtype.Bool{},
	})
	require.NoError(t, err)
}

// disableObservability turns off a project's observability plugin without
// touching its marketplace name override.
func disableObservability(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID) {
	t.Helper()
	_, err := pluginsrepo.New(conn).UpsertMarketplaceSettings(ctx, pluginsrepo.UpsertMarketplaceSettingsParams{
		ProjectID:               projectID,
		SetMarketplaceName:      false,
		MarketplaceName:         pgtype.Text{},
		SetObservabilityEnabled: true,
		ObservabilityEnabled:    pgtype.Bool{Bool: false, Valid: true},
	})
	require.NoError(t, err)
}

func seedPlugin(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID string, projectID uuid.UUID, slug string) uuid.UUID {
	t.Helper()
	p, err := pluginsrepo.New(conn).CreatePlugin(ctx, pluginsrepo.CreatePluginParams{
		OrganizationID: orgID,
		ProjectID:      projectID,
		Name:           slug,
		Slug:           slug,
	})
	require.NoError(t, err)
	return p.ID
}

func assignPlugin(t *testing.T, ctx context.Context, conn *pgxpool.Pool, pluginID uuid.UUID, orgID, principalURN string) {
	t.Helper()
	_, err := pluginsrepo.New(conn).AddPluginAssignment(ctx, pluginsrepo.AddPluginAssignmentParams{
		PluginID:       pluginID,
		OrganizationID: orgID,
		PrincipalUrn:   principalURN,
	})
	require.NoError(t, err)
}

func seedDirectoryGroup(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID, workosID string) uuid.UUID {
	t.Helper()
	now := time.Now().UTC()
	id, err := directoryrepo.New(conn).UpsertDirectoryGroup(ctx, directoryrepo.UpsertDirectoryGroupParams{
		OrganizationID:         orgID,
		WorkosDirectoryGroupID: workosID,
		Name:                   workosID,
		Attributes:             []byte(`{}`),
		WorkosCreatedAt:        conv.ToPGTimestamptz(now),
		WorkosUpdatedAt:        conv.ToPGTimestamptz(now),
		WorkosLastEventID:      conv.ToPGText("event_" + workosID),
	})
	require.NoError(t, err)
	return id
}

func seedDirectoryUser(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID, workosID, email string) uuid.UUID {
	t.Helper()
	return seedDirectoryUserWithAttributes(t, ctx, conn, orgID, workosID, email, []byte(`{}`))
}

func seedDirectoryUserWithAttributes(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID, workosID, email string, attributes []byte) uuid.UUID {
	t.Helper()
	now := time.Now().UTC()
	id, err := directoryrepo.New(conn).UpsertDirectoryUser(ctx, directoryrepo.UpsertDirectoryUserParams{
		OrganizationID:        orgID,
		UserID:                conv.ToPGTextEmpty(""),
		WorkosDirectoryUserID: workosID,
		Email:                 conv.ToPGText(email),
		Attributes:            attributes,
		RestoreDeleted:        true,
		WorkosCreatedAt:       conv.ToPGTimestamptz(now),
		WorkosUpdatedAt:       conv.ToPGTimestamptz(now),
		WorkosLastEventID:     conv.ToPGText("event_" + workosID),
	})
	require.NoError(t, err)
	return id
}

func seedDirectoryGroupMembership(t *testing.T, ctx context.Context, conn *pgxpool.Pool, directoryUserID, directoryGroupID uuid.UUID, workosUserID, workosGroupID string) {
	t.Helper()
	_, err := directoryrepo.New(conn).OpenDirectoryUserGroupMembership(ctx, directoryrepo.OpenDirectoryUserGroupMembershipParams{
		DirectoryUserID:        directoryUserID,
		DirectoryGroupID:       directoryGroupID,
		WorkosDirectoryUserID:  workosUserID,
		WorkosDirectoryGroupID: workosGroupID,
		WorkosCreatedAt:        conv.ToPGTimestamptz(time.Now().UTC()),
	})
	require.NoError(t, err)
}

// assignUserToRole creates an org role and assigns userID to it, returning the
// role's principal URN (role:organization:<id>) — the same URN
// authz.ResolveUserPrincipals emits for a member of that role, so it can be used
// directly as a plugin assignment target.
func assignUserToRole(t *testing.T, ctx context.Context, conn *pgxpool.Pool, orgID, userID, slug string) string {
	t.Helper()

	q := accessrepo.New(conn)
	now := time.Now()
	role, err := q.CreateOrganizationRole(ctx, accessrepo.CreateOrganizationRoleParams{
		OrganizationID:    orgID,
		WorkosSlug:        slug,
		WorkosName:        slug,
		WorkosDescription: conv.ToPGText(""),
		WorkosCreatedAt:   conv.ToPGTimestamptz(now),
		WorkosUpdatedAt:   conv.ToPGTimestamptz(now),
		WorkosLastEventID: conv.ToPGText(""),
	})
	require.NoError(t, err)

	_, err = q.UpsertOrganizationRoleAssignment(ctx, accessrepo.UpsertOrganizationRoleAssignmentParams{
		OrganizationID:     orgID,
		WorkosUserID:       userID,
		UserID:             conv.ToPGText(userID),
		WorkosMembershipID: conv.ToPGText(""),
		WorkosUpdatedAt:    conv.ToPGTimestamptz(now),
		WorkosLastEventID:  conv.ToPGText(""),
		WorkosRoleSlug:     slug,
	})
	require.NoError(t, err)

	return role.RoleUrn
}

// seedSecondOrg creates a separate org with its own published marketplace +
// assigned plugin, used to prove the endpoint never leaks another org's data.
func seedSecondOrg(t *testing.T, ctx context.Context, conn *pgxpool.Pool) {
	t.Helper()
	const otherOrgID = "other-org-id"
	_, err := orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:   otherOrgID,
		Name: "Other Org",
		Slug: "other-org",
	})
	require.NoError(t, err)

	proj, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "other-proj",
		Slug:           "other-proj",
		OrganizationID: otherOrgID,
	})
	require.NoError(t, err)

	publishMarketplace(t, ctx, conn, proj.ID, "other-token")
	pid := seedPlugin(t, ctx, conn, otherOrgID, proj.ID, "other-plugin")
	assignPlugin(t, ctx, conn, pid, otherOrgID, "*")
}
