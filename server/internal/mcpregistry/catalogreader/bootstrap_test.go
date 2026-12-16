package catalogreader_test

import (
	"context"
	"log"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	catalogrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader/repo"
	registryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

var infra *testenv.Environment

func TestMain(m *testing.M) {
	env, cleanup, err := testenv.Launch(context.Background(), testenv.LaunchOptions{Postgres: true})
	if err != nil {
		log.Fatal(err)
	}
	infra = env
	code := m.Run()
	if err := cleanup(); err != nil {
		log.Fatal(err)
	}
	os.Exit(code)
}

func TestNativeNamespaceBootstrap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	require.NoError(t, catalogreader.EnsureNativeCatalogSource(ctx, conn))
	require.NoError(t, catalogreader.EnsureNativeCatalogSource(ctx, conn))
	repository := catalogrepo.New(conn)
	row, err := repository.GetMCPRegistryByID(ctx, catalogreader.NativeCatalogRegistryID)
	require.NoError(t, err)
	require.Equal(t, catalogreader.NativeCatalogRegistryURL, row.Url)
	require.True(t, row.Enabled.Valid && row.Enabled.Bool)

	// An operator-disabled native catalogue stays disabled.
	require.NoError(t, repository.SetMCPRegistryEnabledFixture(ctx, catalogrepo.SetMCPRegistryEnabledFixtureParams{ID: catalogreader.NativeCatalogRegistryID, Enabled: pgtype.Bool{Bool: false, Valid: true}}))
	require.NoError(t, catalogreader.EnsureNativeCatalogSource(ctx, conn))
	row, err = repository.GetMCPRegistryByID(ctx, catalogreader.NativeCatalogRegistryID)
	require.NoError(t, err)
	require.True(t, row.Enabled.Valid)
	require.False(t, row.Enabled.Bool)
	validator, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	service := catalogreader.New(conn, catalogreader.NewNativeReader(mcpregistry.New(conn, validator)))
	_, err = service.SelectedSource(ctx, "org-id", "org-slug")
	require.ErrorIs(t, err, catalogreader.ErrCatalogSourceNotFound)
	_, err = service.IdentitySource(ctx, catalogreader.NativeCatalogRegistryID)
	require.ErrorIs(t, err, catalogreader.ErrCatalogSourceDisabled)

	require.NoError(t, repository.SetMCPRegistryURLFixture(ctx, catalogrepo.SetMCPRegistryURLFixtureParams{ID: catalogreader.NativeCatalogRegistryID, Url: "https://wrong.example"}))
	require.Error(t, catalogreader.EnsureNativeCatalogSource(ctx, conn))
}

func TestNativeRetainedEvidenceNotDiscovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	for _, row := range []struct{ name, status string }{{"retained", "active"}, {"deleted", "deleted"}} {
		raw := []byte(`{"server":{"name":"io.example/` + row.name + `","description":"Evidence","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"status":"` + row.status + `"}}}`)
		require.NoError(t, registryrepo.New(conn).InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: raw, Published: false}))
	}
	validator, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	reader := catalogreader.NewNativeReader(mcpregistry.New(conn, validator))
	registry := catalogreader.Registry{ID: catalogreader.NativeCatalogRegistryID}
	list, err := reader.ListServers(ctx, registry, catalogreader.ListServersParams{})
	require.NoError(t, err)
	require.Empty(t, list.Servers)
	evidence, err := reader.ListEvidenceServers(ctx, registry)
	require.NoError(t, err)
	require.Len(t, evidence.Servers, 1)
	require.Equal(t, "io.example/retained", evidence.Servers[0].RegistrySpecifier)
}

func TestNativeNamespaceBootstrapConflictingURL(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	repository := catalogrepo.New(conn)
	id, err := repository.CreateMCPRegistry(ctx, catalogrepo.CreateMCPRegistryParams{Name: "Existing", Url: catalogreader.NativeCatalogRegistryURL})
	require.NoError(t, err)
	require.Error(t, catalogreader.EnsureNativeCatalogSource(ctx, conn))
	row, err := repository.GetMCPRegistryByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, catalogreader.NativeCatalogRegistryURL, row.Url)
}
