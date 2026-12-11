package catalogue_test

import (
	"net/url"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func squareSVG(size string) []byte {
	return []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 2 2"><rect width="` + size + `" height="` + size + `"/></svg>`)
}

// TestApplyPublishesCatalogIcons checks the seed serves an entry's icon.svg
// as its light catalog icon, keeps a staff-uploaded dark icon the repository
// doesn't ship, and that staff can then change only the slot code doesn't own.
func TestApplyPublishesCatalogIcons(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	db, err := infra.CloneTestDatabase(t, "cataloguecatalogiconstestdb")
	require.NoError(t, err)
	base, err := url.Parse("https://assets.example.test")
	require.NoError(t, err)
	svc := mcpregistry.New(db, v).WithAssetBaseURL(base)
	store := catalogue.NewPlatformIconStore(assets.NewPlatformService(logger, testenv.NewTracerProvider(t), nil, db, assetstest.NewTestBlobStore(t)), base, logger)
	icon := func(data []byte) *mcpregistry.CatalogIcon {
		src, err := store.StoreIcon(ctx, data, "image/svg+xml")
		require.NoError(t, err)
		return &mcpregistry.CatalogIcon{Src: src, MimeType: "image/svg+xml", Sizes: []string{"any"}}
	}
	files := fstest.MapFS{
		plainName + "/entry.json":          {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json": {Data: []byte(plainRecord)},
	}

	// Staff uploaded both icons before the repository had any.
	_, err = catalogue.ApplyEntries(ctx, logger, svc, fixture(t, files), store, time.Now())
	require.NoError(t, err)
	stored, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	staffLight, staffDark := icon(squareSVG("1")), icon(squareSVG("2"))
	withStaff, err := mcpregistry.WithCatalogIcons(stored.Data, mcpregistry.CatalogIcons{Default: staffLight, Dark: staffDark})
	require.NoError(t, err)
	_, err = svc.Save(ctx, stored.ID, mcpregistry.Token(stored), withStaff)
	require.NoError(t, err)

	// The repository now ships icon.svg only: it replaces the light icon and
	// the staff dark icon stays.
	repoLight := squareSVG("1.5")
	files[plainName+"/icon.svg"] = &fstest.MapFile{Data: repoLight}
	entries := fixture(t, files)
	result, err := catalogue.ApplyEntries(ctx, logger, svc, entries, store, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	stored, err = svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	got, err := mcpregistry.ParseCatalogIcons(stored.Data)
	require.NoError(t, err)
	require.Equal(t, icon(repoLight), got.Default)
	require.Equal(t, staffDark, got.Dark)

	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, store, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged, "rerunning stores the same bytes at the same URL")

	// Without a store the seed keeps what is stored rather than dropping it.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged)

	// With the guards the admin server uses, staff can replace the dark icon
	// but not the light one icon.svg owns.
	svc.WithCodeOwned(func(name string) bool { return name == plainName })
	svc.WithCodeIcons(func(name string) (bool, bool) { return name == plainName, false })
	save := func(icons mcpregistry.CatalogIcons) (mcpregistry.Entry, error) {
		current, err := svc.GetByName(ctx, plainName)
		require.NoError(t, err)
		data, err := mcpregistry.WithCatalogIcons(current.Data, icons)
		require.NoError(t, err)
		return svc.Save(ctx, current.ID, mcpregistry.Token(current), data)
	}
	_, err = save(mcpregistry.CatalogIcons{Default: staffLight, Dark: got.Dark})
	var codeOwned *mcpregistry.CodeOwnedError
	require.ErrorAs(t, err, &codeOwned)
	require.Equal(t, mcpregistry.CodeIconFile, codeOwned.File)
	require.Contains(t, err.Error(), "entries/"+plainName+"/icon.svg")
	_, err = save(mcpregistry.CatalogIcons{Default: nil, Dark: got.Dark})
	require.ErrorAs(t, err, &codeOwned, "removing an owned icon is refused too")

	newDark := icon(squareSVG("0.5"))
	saved, err := save(mcpregistry.CatalogIcons{Default: got.Default, Dark: newDark})
	require.NoError(t, err)
	after, err := mcpregistry.ParseCatalogIcons(saved.Data)
	require.NoError(t, err)
	require.Equal(t, newDark, after.Dark)

	// The Admin MCP's icon replacement is refused the same way.
	tx := testenv.BeginTx(t, ctx, db)
	_, err = svc.CheckCatalogIconsTx(ctx, tx, saved.ID, mcpregistry.Token(saved), mcpregistry.CatalogIcons{Default: staffLight, Dark: newDark})
	require.ErrorAs(t, err, &codeOwned)
	_, err = svc.SetCatalogIconsTx(ctx, tx, saved.ID, mcpregistry.Token(saved), mcpregistry.CatalogIcons{Default: staffLight, Dark: newDark})
	require.ErrorAs(t, err, &codeOwned)
}

func TestCodeIconsReportsShippedSlots(t *testing.T) {
	t.Parallel()
	icons, err := catalogue.CodeIcons()
	require.NoError(t, err)
	entries, err := catalogue.Load()
	require.NoError(t, err)
	for _, e := range entries {
		light, dark := icons(e.Name)
		require.Equal(t, e.Icons.Light != nil, light, e.Name)
		require.Equal(t, e.Icons.Dark != nil, dark, e.Name)
	}
	light, dark := icons("example.test/not-in-catalogue")
	require.False(t, light)
	require.False(t, dark)
}
