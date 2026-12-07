package mcpmetadata_test

import (
	"context"
	"log"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	mcpendpoints_repo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	usersessions_repo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var (
	infra *testenv.Environment
	// redisDBCounter assigns each parallel test its own Redis DB to prevent
	// cache key collisions between concurrent test auth setups.
	redisDBCounter atomic.Int32
)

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

type testInstance struct {
	service        *mcpmetadata.Service
	conn           *pgxpool.Pool
	sessionManager *sessions.Manager
	serverURL      *url.URL
	siteURL        *url.URL
	toolsetRepo    *toolsets_repo.Queries
}

func newTestMCPMetadataService(t *testing.T) (context.Context, *testInstance) {
	t.Helper()
	return newTestMCPMetadataServiceWithAdmission(t, nil)
}

func newTestMCPMetadataServiceWithAdmission(t *testing.T, admission func(context.Context, string) error) (context.Context, *testInstance) {
	t.Helper()

	ctx := t.Context()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	conn, err := infra.CloneTestDatabase(t, "mcpmetadatatest")
	require.NoError(t, err)

	redisDB := int(redisDBCounter.Add(1) % 16)
	redisClient, err := infra.NewRedisClient(t, redisDB)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)

	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-test"), billingClient)

	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)

	serverURL, err := url.Parse("http://0.0.0.0")
	require.NoError(t, err)

	siteURL, err := url.Parse("http://dashboard.test")
	require.NoError(t, err)

	cacheAdapter := cache.NewRedisCacheAdapter(redisClient)

	auditLogger := audit.NewLogger()

	svc := mcpmetadata.NewService(logger, tracerProvider, testenv.NewMeterProvider(t), conn, sessionManager, serverURL, siteURL, cacheAdapter, authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient()), auditLogger, admission)

	return ctx, &testInstance{
		service:        svc,
		conn:           conn,
		sessionManager: sessionManager,
		serverURL:      serverURL,
		siteURL:        siteURL,
		toolsetRepo:    toolsets_repo.New(conn),
	}
}

// mcpServerFixtureOptions tunes the fixture pair created by
// createMcpServerWithEndpoint. ToolsetID is non-Nil for toolset-backed
// mcp_servers (the dual-source bridge path); RemoteMcpServerID and
// TunneledMcpServerID select their respective remote backends.
type mcpServerFixtureOptions struct {
	name                string
	visibility          string
	endpointSlug        string
	toolsetID           uuid.NullUUID
	remoteMcpServerID   uuid.NullUUID
	tunneledMcpServerID uuid.NullUUID
	customDomainID      uuid.NullUUID
	userSessionIssuerID uuid.NullUUID
	networkAccessMode   networkaccess.Mode
}

func createMcpServerWithEndpoint(
	t *testing.T,
	ctx context.Context,
	ti *testInstance,
	opts mcpServerFixtureOptions,
) (mcpservers_repo.McpServer, mcpendpoints_repo.McpEndpoint) {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	if opts.name == "" {
		opts.name = "Test MCP Server"
	}
	if opts.visibility == "" {
		opts.visibility = mcpservers.VisibilityPrivate
	}
	if opts.endpointSlug == "" {
		opts.endpointSlug = "test-endpoint-" + uuid.NewString()[:8]
	}

	if !opts.toolsetID.Valid && !opts.remoteMcpServerID.Valid && !opts.tunneledMcpServerID.Valid {
		toolset, err := toolsets_repo.New(ti.conn).CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
			OrganizationID:         authCtx.ActiveOrganizationID,
			ProjectID:              *authCtx.ProjectID,
			Name:                   "Fixture Toolset",
			Slug:                   "fixture-toolset-" + uuid.NewString()[:8],
			Description:            conv.ToPGText("Fixture toolset for mcp_server backend"),
			DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
		})
		require.NoError(t, err)
		opts.toolsetID = uuid.NullUUID{UUID: toolset.ID, Valid: true}
	}

	id, err := uuid.NewV7()
	require.NoError(t, err)

	server, err := mcpservers_repo.New(ti.conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID:                  id,
		ProjectID:           *authCtx.ProjectID,
		Name:                conv.ToPGText(opts.name),
		Slug:                conv.ToPGText("mcp-server-" + uuid.NewString()[:8]),
		EnvironmentID:       uuid.NullUUID{},
		UserSessionIssuerID: opts.userSessionIssuerID,
		RemoteMcpServerID:   opts.remoteMcpServerID,
		TunneledMcpServerID: opts.tunneledMcpServerID,
		ToolsetID:           opts.toolsetID,
		Visibility:          opts.visibility,
		NetworkAccessMode:   networkaccess.Storage(opts.networkAccessMode),
	})
	require.NoError(t, err)

	endpoint, err := mcpendpoints_repo.New(ti.conn).CreateMCPEndpoint(ctx, mcpendpoints_repo.CreateMCPEndpointParams{
		ProjectID:      *authCtx.ProjectID,
		CustomDomainID: opts.customDomainID,
		McpServerID:    uuid.NullUUID{UUID: server.ID, Valid: true},
		Slug:           opts.endpointSlug,
	})
	require.NoError(t, err)

	return server, endpoint
}

// createUserSessionIssuer inserts a bare user_session_issuer row in the
// project. The install-page security mode only reads UserSessionIssuerID.Valid
// off the toolset/mcp_server, so no remote_session_issuer/client wiring is
// needed here.
func createUserSessionIssuer(t *testing.T, ctx context.Context, ti *testInstance, projectID uuid.UUID) usersessions_repo.UserSessionIssuer {
	t.Helper()
	project, err := projectsrepo.New(ti.conn).GetProjectByID(ctx, projectID)
	require.NoError(t, err)

	usi, err := usersessions_repo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessions_repo.CreateUserSessionIssuerParams{
		ProjectID:          projectID,
		OrganizationID:     conv.ToPGText(project.OrganizationID),
		Slug:               "usi-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration: pgtype.Interval{
			Microseconds: int64(time.Hour / time.Microsecond),
			Days:         0,
			Months:       0,
			Valid:        true,
		},
	})
	require.NoError(t, err)

	return usi
}

// servedToolsetOptions describes a toolset served at mcpSlug by its canonical MCP server.
type servedToolsetOptions struct {
	name           string
	slug           string
	mcpSlug        string
	description    string
	visibility     string
	issuerID       uuid.NullUUID
	customDomainID uuid.NullUUID
	organizationID string
	projectID      uuid.UUID
}

// createServedToolset creates a toolset and its canonical MCP server, reachable at opts.mcpSlug.
func createServedToolset(t *testing.T, ctx context.Context, ti *testInstance, opts servedToolsetOptions) toolsets_repo.Toolset {
	t.Helper()

	if opts.organizationID == "" {
		authCtx, ok := contextvalues.GetAuthContext(ctx)
		require.True(t, ok)
		require.NotNil(t, authCtx.ProjectID)
		opts.organizationID = authCtx.ActiveOrganizationID
		opts.projectID = *authCtx.ProjectID
	}
	if opts.slug == "" {
		opts.slug = opts.mcpSlug
	}
	if opts.name == "" {
		opts.name = opts.slug
	}
	if opts.visibility == "" {
		opts.visibility = mcpservers.VisibilityPrivate
	}

	toolset, err := toolsets_repo.New(ti.conn).CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         opts.organizationID,
		ProjectID:              opts.projectID,
		Name:                   opts.name,
		Slug:                   opts.slug,
		Description:            pgtype.Text{String: opts.description, Valid: opts.description != ""},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	createCanonicalWrapper(t, ctx, ti, toolset, opts.visibility)

	hosted := testenv.HostedMCP{Visibility: "", UserSessionIssuerID: nil, Slug: opts.mcpSlug, CustomDomainID: opts.customDomainID}
	if opts.issuerID.Valid {
		hosted.UserSessionIssuerID = &opts.issuerID
	}
	testenv.SetHostedMCP(t, ctx, ti.conn, toolset.ProjectID, toolset.ID, hosted)

	toolset, err = toolsets_repo.New(ti.conn).GetToolsetByIDAndProject(ctx, toolsets_repo.GetToolsetByIDAndProjectParams{ID: toolset.ID, ProjectID: toolset.ProjectID})
	require.NoError(t, err)
	return toolset
}

// signedInContext returns parent carrying a session already validated for
// this request, for a user whose active organization is organizationID.
func signedInContext(parent context.Context, organizationID string) context.Context {
	return contextvalues.WithValidatedGramSession(parent, &contextvalues.AuthContext{
		ActiveOrganizationID: organizationID,
		UserID:               "install-page-visitor",
		SessionID:            new("install-page-session"),
	}, false)
}
