package externalmcp_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_registries"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	registryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
)

func TestNativeDashboardDetailsRejectUnpublishedSelection(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestExternalMCPService(t)
	require.NoError(t, catalogreader.EnsureNativeCatalogSource(ctx, ti.conn))
	id := uuid.New()
	raw := []byte(`{"server":{"name":"io.example/selection","description":"Selection","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://example.com/mcp"}]},"_meta":{"io.modelcontextprotocol.registry/official":{"status":"active"}}}`)
	require.NoError(t, registryrepo.New(ti.conn).InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: id, Data: raw, Published: true}))
	payload := &gen.GetServerDetailsPayload{RegistryID: catalogreader.NativeCatalogRegistryID.String(), ServerSpecifier: "io.example/selection"}
	_, err := ti.service.GetServerDetails(ctx, payload)
	require.NoError(t, err)
	err = registryrepo.New(ti.conn).SetRegistryEntryPublishedFixture(ctx, registryrepo.SetRegistryEntryPublishedFixtureParams{ID: id, Published: false})
	require.NoError(t, err)
	_, err = ti.service.GetServerDetails(ctx, payload)
	require.Error(t, err, "new preinstall details must recheck publication")
}
