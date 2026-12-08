package chatsessions_test

import (
	"context"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
	"log"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/testenv"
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

func newTestManager(t *testing.T) (*chatsessions.Manager, *sessions.Manager, *pgxpool.Pool) {
	t.Helper()

	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	logger := testenv.NewLogger(t)
	sessionManager := sessions.NewManager(logger, testenv.NewTracerProvider(t), nil, redisClient, cache.SuffixNone, nil, nil, nil)
	db := newAuthorityDatabase(t)
	return chatsessions.NewManager(logger, db, redisClient, "test-jwt-secret", sessionManager), sessionManager, db
}

const testProjectID = "10000000-0000-4000-8000-000000000001"

func newAuthorityDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db, err := infra.CloneTestDatabase(t, "chat_authority")
	require.NoError(t, err)
	_, err = orgrepo.New(db).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{ID: "org-123", Name: "Test organization", Slug: "test-org", Whitelisted: pgtype.Bool{Bool: true, Valid: true}})
	require.NoError(t, err)
	_, err = testrepo.New(db).CreateProjectFixture(t.Context(), testrepo.CreateProjectFixtureParams{ID: uuid.MustParse(testProjectID), Name: "Test project", Slug: "test-project", OrganizationID: "org-123"})
	require.NoError(t, err)
	_, err = usersrepo.New(db).UpsertUser(t.Context(), usersrepo.UpsertUserParams{ID: "user-123", Email: "user@example.invalid", DisplayName: "Test user"})
	require.NoError(t, err)
	_, err = keysrepo.New(db).CreateAPIKey(t.Context(), keysrepo.CreateAPIKeyParams{OrganizationID: "org-123", ProjectID: uuid.NullUUID{UUID: uuid.MustParse(testProjectID), Valid: true}, CreatedByUserID: "user-123", Name: "Test key", KeyPrefix: "test", KeyHash: "test-hash", Scopes: []string{"chat"}})
	require.NoError(t, err)
	return db
}

func authorityKey(t *testing.T, db *pgxpool.Pool) uuid.UUID {
	t.Helper()
	key, err := keysrepo.New(db).GetAPIKeyByKeyHash(t.Context(), "test-hash")
	require.NoError(t, err)
	return key.ID
}
