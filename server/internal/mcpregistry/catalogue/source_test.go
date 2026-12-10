package catalogue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	assetrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	registryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
)

// storeIcon writes data to the blob store and records it as a platform
// image asset with the given content type.
func storeIcon(t *testing.T, db *pgxpool.Pool, storage assets.BlobStore, name, contentType, data string) uuid.UUID {
	t.Helper()
	w, location, err := storage.Write(t.Context(), name, contentType, int64(len(data)))
	require.NoError(t, err)
	_, err = w.Write([]byte(data))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	asset, err := assetrepo.New(db).CreatePlatformAsset(t.Context(), assetrepo.CreatePlatformAssetParams{
		Name: name, Url: location.String(), Sha256: conv.ToPGText(name), Kind: "image", ContentType: contentType, ContentLength: int64(len(data)),
	})
	require.NoError(t, err)
	return asset.ID
}

func TestDBSourceReadsEntriesPromotionAndEligibleIcons(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "cataloguesourcedb")
	require.NoError(t, err)
	storage := assetstest.NewTestBlobStore(t)
	assetBase, err := url.Parse("https://assets.example.test")
	require.NoError(t, err)

	svgID := storeIcon(t, db, storage, "light.svg", "image/svg+xml", svgIcon)
	pngID := storeIcon(t, db, storage, "dark.svg", "image/png", svgIcon)
	icon := func(id uuid.UUID) *mcpregistry.CatalogIcon {
		return &mcpregistry.CatalogIcon{Src: assets.ServeImageURL(assetBase, id), MimeType: "image/svg+xml", Sizes: []string{"any"}}
	}
	plain := `{"server":{"name":"example.test/plain","description":"Plain","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/plain"}]}}`
	withIcons, err := mcpregistry.WithCatalogIcons(json.RawMessage(strings.ReplaceAll(plain, "plain", "icons")), mcpregistry.CatalogIcons{Default: icon(svgID), Dark: icon(pngID)})
	require.NoError(t, err)
	promoted := strings.ReplaceAll(plain, "plain", "promoted")

	q := registryrepo.New(db)
	ids := map[string]uuid.UUID{}
	for name, data := range map[string]string{"example.test/plain": plain, "example.test/icons": string(withIcons), "example.test/promoted": promoted} {
		id := uuid.New()
		ids[name] = id
		require.NoError(t, q.InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: id, Data: []byte(data), Published: name != "example.test/plain"}))
	}
	require.NoError(t, q.InsertPromotionCandidateFixture(ctx, registryrepo.InsertPromotionCandidateFixtureParams{RegistryEntryID: uuid.NullUUID{UUID: ids["example.test/promoted"], Valid: true}, Promoted: true}))
	// A candidate that was never promoted does not mark its entry.
	require.NoError(t, q.InsertPromotionCandidateFixture(ctx, registryrepo.InsertPromotionCandidateFixtureParams{RegistryEntryID: uuid.NullUUID{UUID: ids["example.test/plain"], Valid: true}, Promoted: false}))

	snap, err := catalogue.ReadSnapshot(ctx, db, assetBase)
	require.NoError(t, err)
	records := snap.Records
	// Blob reads happen after the snapshot transaction has finished, so a
	// slow read cannot expire it.
	fetch := snap.IconFetcher(readerFunc(func(ctx context.Context, u *url.URL) (io.ReadCloser, error) {
		require.Zero(t, db.Stat().AcquiredConns(), "snapshot connection released before reading blobs")
		return storage.Read(ctx, u)
	}))
	got := map[string]catalogue.ExportRecord{}
	for _, r := range records {
		got[r.Name] = r
	}
	require.Len(t, got, 3)
	require.False(t, got["example.test/plain"].Published)
	require.False(t, got["example.test/plain"].Promoted)
	require.True(t, got["example.test/promoted"].Promoted)
	require.JSONEq(t, string(withIcons), string(got["example.test/icons"].Data))

	data, err := fetch(ctx, *icon(svgID))
	require.NoError(t, err)
	require.Equal(t, svgIcon, string(data))

	for name, bad := range map[string]mcpregistry.CatalogIcon{
		"asset is not an SVG":           *icon(pngID),
		"asset does not exist":          *icon(uuid.New()),
		"source on another origin":      {Src: strings.Replace(icon(svgID).Src, "assets.example.test", "evil.example.test", 1), MimeType: "image/svg+xml", Sizes: []string{"any"}},
		"source is not canonical":       {Src: icon(svgID).Src + "&extra=1", MimeType: "image/svg+xml", Sizes: []string{"any"}},
		"metadata does not name an SVG": {Src: icon(svgID).Src, MimeType: "image/png", Sizes: []string{"any"}},
	} {
		_, err := fetch(ctx, bad)
		require.Error(t, err, name)
		require.NotContains(t, err.Error(), "example.test", "%s: errors never include the source", name)
	}

	// Storage errors can carry restricted storage paths; they are replaced.
	failing := snap.IconFetcher(readerFunc(func(context.Context, *url.URL) (io.ReadCloser, error) {
		return nil, errors.New("storage-path-marker")
	}))
	_, err = failing(ctx, *icon(svgID))
	require.Error(t, err)
	require.NotContains(t, err.Error(), "storage-path-marker")

	// End to end: the eligible icon is written and the ineligible one is
	// reported missing, failing the run.
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	dir := t.TempDir()
	report, err := catalogue.Export(ctx, dir, records, catalogue.ExportOptions{Convert: nil, FetchIcon: fetch, FetchServerIcon: nil, Validator: v})
	require.NoError(t, err)
	require.Equal(t, []string{"example.test/promoted"}, report.Promoted)
	require.Equal(t, []string{"example.test/icons: icon-dark.svg: icon is not a public platform SVG asset"}, report.MissingIcons)
	require.Equal(t, svgIcon, readFile(t, dir, "example.test/icons/icon.svg"))
	require.True(t, report.Incomplete())
}

func TestDBSourceResolvesAValidIconBesideAMalformedOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "cataloguesourcesiblingdb")
	require.NoError(t, err)
	storage := assetstest.NewTestBlobStore(t)
	assetBase, err := url.Parse("https://assets.example.test")
	require.NoError(t, err)

	svgID := storeIcon(t, db, storage, "light.svg", "image/svg+xml", svgIcon)
	light, err := json.Marshal(mcpregistry.CatalogIcon{Src: assets.ServeImageURL(assetBase, svgID), MimeType: "image/svg+xml", Sizes: []string{"any"}})
	require.NoError(t, err)
	data := fmt.Sprintf(`{"server":{"name":"example.test/sibling","description":"Sibling","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/sibling"}]},"_meta":{%q:{"default":%s,"dark":{"src":5}}}}`, mcpregistry.IconsNamespace, light)
	require.NoError(t, registryrepo.New(db).InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: []byte(data), Published: true}))

	snap, err := catalogue.ReadSnapshot(ctx, db, assetBase)
	require.NoError(t, err)
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	dir := t.TempDir()
	report, err := catalogue.Export(ctx, dir, snap.Records, catalogue.ExportOptions{Convert: nil, FetchIcon: snap.IconFetcher(storage), FetchServerIcon: snap.ServerIconFetcher(storage), Validator: v})
	require.NoError(t, err)
	require.Equal(t, svgIcon, readFile(t, dir, "example.test/sibling/icon.svg"))
	require.Equal(t, []string{"example.test/sibling: icon-dark.svg: icon metadata is unreadable"}, report.MissingIcons)
}

func TestDBSourceIsReadOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "cataloguesourcerodb")
	require.NoError(t, err)
	assetBase, err := url.Parse("https://assets.example.test")
	require.NoError(t, err)
	var mode registryrepo.TransactionModeFixtureRow
	_, err = catalogue.ReadSnapshotForTest(ctx, db, assetBase, func(tx pgx.Tx) error {
		var err error
		mode, err = registryrepo.New(tx).TransactionModeFixture(ctx)
		if err != nil {
			return fmt.Errorf("read transaction mode: %w", err)
		}
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "on", mode.ReadOnly)
	require.Equal(t, "repeatable read", mode.Isolation)
	require.Zero(t, db.Stat().AcquiredConns(), "the snapshot is finished when ReadSnapshot returns")
}

// readerFunc adapts a function to blobio.Reader.
type readerFunc func(context.Context, *url.URL) (io.ReadCloser, error)

func (f readerFunc) Read(ctx context.Context, u *url.URL) (io.ReadCloser, error) { return f(ctx, u) }
