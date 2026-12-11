package catalogue_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	registryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

const platformIconSrc = "https://assets.example.test/rpc/assets.serveImage?id=00000000-0000-4000-8000-000000000001"

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))))
	return buf.Bytes()
}

type fakeIconStore struct {
	calls int
	data  []byte
}

func (f *fakeIconStore) StoreIcon(_ context.Context, data []byte, contentType string) (string, error) {
	f.calls++
	f.data = data
	if contentType != "image/png" {
		return "", context.Canceled
	}
	return platformIconSrc, nil
}

func TestLoadFSReadsServerIcon(t *testing.T) {
	t.Parallel()
	icon := testPNG(t, 32, 32)
	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
		"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
		"example.test/mcp/server-icon.png":     {Data: icon},
	})
	require.NoError(t, err)
	require.Equal(t, icon, entries[0].ServerIcon)
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	require.Empty(t, catalogue.Validate(entries, v))
}

func TestLoadFSRejectsBadServerIcons(t *testing.T) {
	t.Parallel()
	good := testPNG(t, 32, 32)
	for name, tc := range map[string]struct {
		data []byte
		want string
	}{
		"not a png":  {[]byte(svgIcon), "is not a PNG file"},
		"truncated":  {good[:len(good)-12], "not a complete PNG image"},
		"too small":  {testPNG(t, 8, 8), "between 16 and 1024 pixels"},
		"too large":  {testPNG(t, 1025, 16), "between 16 and 1024 pixels"},
		"empty file": {nil, "between 1 byte"},
		"trailing":   {append(slices.Clone(good), []byte("trailing data")...), "data after the end of the PNG image"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := catalogue.LoadFS(fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(plainVersion)},
				"example.test/mcp/server-icon.png":     {Data: tc.data},
			})
			require.ErrorContains(t, err, "example.test/mcp/server-icon.png: ")
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestLoadFSRejectsPlatformImageReferences(t *testing.T) {
	t.Parallel()
	encoded := strings.Replace(platformIconSrc, "assets.serveImage", "assets%2EserveImage", 1)
	escaped := strings.Replace(platformIconSrc, "assets.serveImage", `assets\u002eserveImage`, 1)
	for name, field := range map[string]string{
		"icon":            `"icons":[{"src":"` + platformIconSrc + `"}]`,
		"encoded icon":    `"icons":[{"src":"` + encoded + `"}]`,
		"escaped icon":    `"icons":[{"src":"` + escaped + `"}]`,
		"encoded website": `"websiteUrl":"` + encoded + `"`,
		"escaped website": `"websiteUrl":"` + escaped + `"`,
		"percent prose":   `"description":"100% uptime, see ` + encoded + `"`,
		"huge number":     `"websiteUrl":"` + encoded + `","_meta":{"com.example/x":{"n":1e400}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			version := strings.Replace(plainVersion, `"version":"1.0.0"`, `"version":"1.0.0",`+field, 1)
			_, err := catalogue.LoadFS(fstest.MapFS{
				"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
				"example.test/mcp/versions/1.0.0.json": {Data: []byte(version)},
			})
			require.ErrorContains(t, err, "example.test/mcp/versions/1.0.0.json: record must not reference a platform-hosted image")
		})
	}
}

func TestValidateRejectsUnusedServerIcon(t *testing.T) {
	t.Parallel()
	withIcons := strings.Replace(plainVersion, `"version":"1.0.0"`, `"version":"1.0.0","icons":[{"src":"https://icons.example.test/mcp.png"}]`, 1)
	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/mcp/entry.json":          {Data: []byte(plainEntry)},
		"example.test/mcp/versions/1.0.0.json": {Data: []byte(withIcons)},
		"example.test/mcp/server-icon.png":     {Data: testPNG(t, 32, 32)},
	})
	require.NoError(t, err)
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	errs := catalogue.Validate(entries, v)
	require.Len(t, errs, 1)
	require.ErrorContains(t, errs[0], "server-icon.png is unused")
}

func storedIcons(t *testing.T, data json.RawMessage) []map[string]any {
	t.Helper()
	var record struct {
		Server struct {
			Icons []map[string]any `json:"icons"`
		} `json:"server"`
	}
	require.NoError(t, json.Unmarshal(data, &record))
	return record.Server.Icons
}

func TestApplyPublishesServerIcon(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueservericontestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	icon := testPNG(t, 48, 32)
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":          {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json": {Data: []byte(plainRecord)},
		plainName + "/server-icon.png":     {Data: icon},
	})

	// Without a store the entry is still created, just without the icon.
	result, err := catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	stored, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Empty(t, storedIcons(t, stored.Data))

	// A later run with a store fills the gap.
	store := &fakeIconStore{}
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, store, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	require.Equal(t, icon, store.data)
	stored, err = svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Equal(t, []map[string]any{{"src": platformIconSrc, "mimeType": "image/png", "sizes": []any{"48x32"}}}, storedIcons(t, stored.Data))

	// A rerun stores the same bytes again, which the store deduplicates to
	// the same URL, so the record is unchanged.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, store, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged)
	require.Equal(t, 2, store.calls)

	// A run without a store keeps the stored icon rather than stripping it.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged)
	stored, err = svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Len(t, storedIcons(t, stored.Data), 1)
}

func TestApplyCreatesEntryWithServerIcon(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueservericoncreatetestdb")
	ctx := t.Context()
	store := &fakeIconStore{}
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":          {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json": {Data: []byte(plainRecord)},
		plainName + "/server-icon.png":     {Data: testPNG(t, 32, 32)},
	})
	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, store, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	stored, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	icons := storedIcons(t, stored.Data)
	require.Len(t, icons, 1)
	require.Equal(t, platformIconSrc, icons[0]["src"])
}

func platformIconRecord(icons string) string {
	return `{"server":{"name":"example.test/mcp","description":"Example","version":"1.0.0","icons":` + icons + `,"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`
}

func TestExportLocalisesPlatformServerIcon(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	icon := testPNG(t, 32, 32)
	report, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
		{Name: "example.test/mcp", Published: true, Data: json.RawMessage(platformIconRecord(`[{"src":"` + platformIconSrc + `","mimeType":"image/png","sizes":["32x32"]}]`)), Promoted: false},
	}, exportOptions(t, map[string]string{platformIconSrc: string(icon)}))
	require.NoError(t, err)
	require.Empty(t, report.MissingIcons)
	require.Empty(t, report.Invalid)
	require.Equal(t, string(icon), readFile(t, dir, "example.test/mcp/server-icon.png"))
	version := readFile(t, dir, "example.test/mcp/versions/1.0.0.json")
	require.NotContains(t, version, "icons")
	require.NotContains(t, version, "serveImage")
}

func TestExportNeverWritesPlatformImageURLs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		record  string
		missing string
		failed  string
	}{
		"fetch fails": {
			record:  platformIconRecord(`[{"src":"` + platformIconSrc + `","mimeType":"image/png"}]`),
			missing: "example.test/mcp: server-icon.png: not found",
		},
		"beside another icon": {
			record:  platformIconRecord(`[{"src":"https://icons.example.test/mcp.png"},{"SRC":"` + strings.ToUpper(platformIconSrc) + `"}]`),
			missing: "example.test/mcp: server.icons[1]: a platform-hosted icon is only exported",
		},
		"outside server.icons": {
			record: strings.Replace(plainVersion, `"version":"1.0.0"`, `"version":"1.0.0","websiteUrl":"`+platformIconSrc+`"`, 1),
			failed: "example.test/mcp: record references a platform-hosted image outside server.icons",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			report, err := catalogue.Export(t.Context(), dir, []catalogue.ExportRecord{
				{Name: "example.test/mcp", Published: true, Data: json.RawMessage(tc.record), Promoted: false},
			}, exportOptions(t, nil))
			require.NoError(t, err)
			if tc.failed != "" {
				require.Equal(t, []string{tc.failed}, report.Failed)
				require.Empty(t, report.Written)
				return
			}
			require.Len(t, report.MissingIcons, 1)
			require.Contains(t, report.MissingIcons[0], tc.missing)
			require.NotContains(t, strings.ToLower(readFile(t, dir, "example.test/mcp/versions/1.0.0.json")), "serveimage")
		})
	}
}

// TestPlatformIconStoreRoundTrip stores an icon the way the seed does and
// reads it back the way the export does.
func TestPlatformIconStoreRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "catalogueservericonstoredb")
	require.NoError(t, err)
	storage := assetstest.NewTestBlobStore(t)
	assetBase, err := url.Parse("https://assets.example.test")
	require.NoError(t, err)
	logger := testenv.NewLogger(t)
	store := catalogue.NewPlatformIconStore(assets.NewPlatformService(logger, testenv.NewTracerProvider(t), nil, db, storage), assetBase, logger)
	icon := testPNG(t, 32, 32)
	src, err := store.StoreIcon(ctx, icon, "image/png")
	require.NoError(t, err)
	again, err := store.StoreIcon(ctx, icon, "image/png")
	require.NoError(t, err)
	require.Equal(t, src, again, "storing the same icon reuses the asset")

	data := platformIconRecord(`[{"src":"` + src + `","mimeType":"image/png"}]`)
	require.NoError(t, registryrepo.New(db).InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: []byte(data), Published: true}))
	snap, err := catalogue.ReadSnapshot(ctx, db, assetBase)
	require.NoError(t, err)
	got, err := snap.ServerIconFetcher(storage)(ctx, mcpregistry.CatalogIcon{Src: src, MimeType: "image/png", Sizes: nil})
	require.NoError(t, err)
	require.Equal(t, icon, got)
}

func TestSnapshotServerIconFetcher(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "catalogueservericonsourcedb")
	require.NoError(t, err)
	storage := assetstest.NewTestBlobStore(t)
	assetBase, err := url.Parse("https://assets.example.test")
	require.NoError(t, err)
	icon := testPNG(t, 32, 32)
	pngID := storeIcon(t, db, storage, "icon.png", "image/png", string(icon))
	svgID := storeIcon(t, db, storage, "icon.svg", "image/svg+xml", svgIcon)
	pngSrc := assets.ServeImageURL(assetBase, pngID)
	svgSrc := assets.ServeImageURL(assetBase, svgID)
	data := platformIconRecord(`[{"src":"` + pngSrc + `","mimeType":"image/png"},{"src":"` + svgSrc + `","mimeType":"image/png"}]`)
	require.NoError(t, registryrepo.New(db).InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: []byte(data), Published: true}))

	snap, err := catalogue.ReadSnapshot(ctx, db, assetBase)
	require.NoError(t, err)
	fetch := snap.ServerIconFetcher(storage)
	got, err := fetch(ctx, mcpregistry.CatalogIcon{Src: pngSrc, MimeType: "image/png", Sizes: nil})
	require.NoError(t, err)
	require.Equal(t, icon, got)
	_, err = fetch(ctx, mcpregistry.CatalogIcon{Src: svgSrc, MimeType: "image/png", Sizes: nil})
	require.EqualError(t, err, "icon is not a public platform PNG asset")
	_, err = fetch(ctx, mcpregistry.CatalogIcon{Src: pngSrc, MimeType: "image/svg+xml", Sizes: nil})
	require.EqualError(t, err, "icon metadata does not name a PNG")
}
