package anthropicinference

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/contentmac"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	environment, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true})
	if err != nil {
		log.Fatalf("launch test infrastructure: %v", err)
	}
	infra = environment
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatalf("clean up test infrastructure: %v", err)
	}
	os.Exit(code)
}

func newTestStore(t *testing.T) (*postgresStore, *pgxpool.Pool, Config) {
	t.Helper()
	db, err := infra.CloneTestDatabase(t, "anthropicinferencetest")
	require.NoError(t, err)
	orgID := "org_" + uuid.NewString()
	_, err = orgrepo.New(db).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID: orgID, Name: "Inference Example", Slug: orgID, WorkosID: pgtype.Text{String: orgID, Valid: true}, Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)
	project, err := projectsrepo.New(db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{Name: "Inference Example", Slug: "example", OrganizationID: orgID})
	require.NoError(t, err)
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), db, assetstest.NewTestBlobStore(t))
	t.Cleanup(func() { require.NoError(t, shutdown(context.WithoutCancel(t.Context()))) })
	return &postgresStore{db: db, writer: writer, logger: testenv.NewLogger(t), hasher: testHasher(t, "v1", "v1")}, db, Config{ID: "example", OrganizationID: orgID, ProjectID: project.ID, TenantID: "tenant-example", SigningSecrets: nil}
}

// testHasher hashes message identities under a keyring holding the given
// pepper versions, with current as the version that keys new hashes.
func testHasher(tb testing.TB, current string, versions ...string) contentmac.Hasher {
	tb.Helper()
	keys := make(map[string]string, len(versions))
	for _, version := range versions {
		keys[version] = base64.StdEncoding.EncodeToString(fmt.Appendf(nil, "EXAMPLE pepper %s padding", version))
	}
	raw, err := json.Marshal(map[string]any{"current": current, "keys": keys})
	require.NoError(tb, err)
	keyring, err := risk.ParsePepperKeyRing(raw)
	require.NoError(tb, err)
	return contentmac.New(keyring, identityPurpose)
}
