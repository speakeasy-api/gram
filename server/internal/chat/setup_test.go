package chat_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk/chatfindings"
	riskchrepo "github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	res, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{
		Postgres:   true,
		Redis:      true,
		ClickHouse: true,
	})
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

type chatTestInstance struct {
	service     *chat.Service
	writer      *chat.ChatMessageWriter
	sessions    *sessions.Manager
	conn        *pgxpool.Pool
	chConn      clickhouse.Conn
	projectID   uuid.UUID
	projectSlug string
	orgID       string
	assets      assets.BlobStore
}

// useTranscripts replaces the service's message writer with one that seals
// and opens transcripts for the projects transcripts serves.
func (ti *chatTestInstance) useTranscripts(t *testing.T, transcripts *transcriptstore.Transcripts) {
	t.Helper()
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, ti.assets, transcripts)
	t.Cleanup(func() { require.NoError(t, shutdown(context.Background())) })
	ti.writer = writer
	ti.service.WithMessageWriter(writer)
}

// newTestChatService builds a chat service with RBAC enforcement.
func newTestChatService(t *testing.T) *chatTestInstance {
	t.Helper()
	return newTestChatServiceWithOptions(t, nil)
}

// newTestChatServiceWithCompletion builds a chat service with a custom
// OpenRouter completion client (e.g. a mock for summarize tests).
func newTestChatServiceWithCompletion(t *testing.T, completionClient openrouter.CompletionClient) *chatTestInstance {
	t.Helper()
	return newTestChatServiceWithOptions(t, completionClient)
}

func newTestChatServiceWithOptions(t *testing.T, completionClient openrouter.CompletionClient) *chatTestInstance {
	t.Helper()

	ctx := t.Context()

	logger := testenv.NewLogger(t)
	tp := testenv.NewTracerProvider(t)

	conn, err := infra.CloneTestDatabase(t, "chattest")
	require.NoError(t, err)

	orgID := fmt.Sprintf("org-%s", uuid.NewString()[:8])

	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Test Org",
		Slug:        orgID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Test Project",
		Slug:           fmt.Sprintf("chat-%s", uuid.NewString()[:8]),
		OrganizationID: orgID,
	})
	require.NoError(t, err)

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	chConn, err := infra.NewClickhouseClient(t)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tp)
	mgr := testenv.NewTestManager(t, logger, tp, conn, redisClient, cache.Suffix("gram-local"), billingClient)

	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	assetStorage := assetstest.NewTestBlobStore(t)
	writer, shutdownWriter := chat.NewChatMessageWriter(logger, conn, assetStorage, nil)
	t.Cleanup(func() { require.NoError(t, shutdownWriter(context.Background())) })
	svc := chat.NewService(logger, tp, conn, mgr, nil, nil, completionClient, nil, nil, nil, assetStorage, authzEngine, nil, billingClient, audit.NewLogger(), staff.Organization{}).
		WithRiskFindings(chatfindings.New(conn, riskchrepo.New(chConn))).
		WithMessageWriter(writer)

	return &chatTestInstance{
		service:     svc,
		writer:      writer,
		sessions:    mgr,
		conn:        conn,
		chConn:      chConn,
		projectID:   project.ID,
		projectSlug: project.Slug,
		orgID:       orgID,
		assets:      assetStorage,
	}
}
