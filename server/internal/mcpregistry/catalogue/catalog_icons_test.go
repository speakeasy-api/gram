package catalogue_test

import (
	"context"
	"errors"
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

func TestLoadFSReadsCatalogIconClears(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{
		plainName + "/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0","clearIcons":{"dark":true}}`)},
		plainName + "/versions/1.0.0.json": {Data: []byte(plainRecord)},
		plainName + "/icon.svg":            {Data: squareSVG("1")},
	}
	entries := fixture(t, files)
	require.Equal(t, mcpregistry.CatalogIconClears{Light: false, Dark: true}, entries[0].ClearIcons)

	// Programmatic callers of Validate get the same protection as LoadFS.
	entries[0].Icons.Dark = squareSVG("1")
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	require.ErrorContains(t, errors.Join(catalogue.Validate(entries, v)...), "clearIcons.dark cannot be true when icon-dark.svg exists")

	files[plainName+"/icon-dark.svg"] = &fstest.MapFile{Data: squareSVG("1")}
	_, err = catalogue.LoadFS(files)
	require.ErrorContains(t, err, "clearIcons.dark cannot be true when icon-dark.svg exists")

	files[plainName+"/entry.json"].Data = []byte(`{"published":true,"defaultVersion":"1.0.0","clearIcons":{"light":true}}`)
	_, err = catalogue.LoadFS(files)
	require.ErrorContains(t, err, "clearIcons.light cannot be true when icon.svg exists")

	files[plainName+"/entry.json"].Data = []byte(`{"published":true,"defaultVersion":"1.0.0","clearIcons":{"server":true}}`)
	_, err = catalogue.LoadFS(files)
	require.ErrorContains(t, err, `unknown field "server"`)
}

type failingIconStore struct{}

func (failingIconStore) StoreIcon(context.Context, []byte, string) (string, error) {
	return "", errors.New("icon storage unavailable")
}

// TestApplyPublishesCatalogIcons checks the seed serves an entry's icon.svg
// as its light catalog icon, keeps a staff-uploaded dark icon the repository
// doesn't ship, and prevents further staff changes to either slot.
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

	// A staff-managed entry has both icons before the code catalogue takes over.
	stored, err := svc.Create(ctx, []byte(plainRecord))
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

	// The stored source alone protects both slots, including the one with no file.
	var codeOwned *mcpregistry.CodeOwnedError
	replacement := mcpregistry.CatalogIcons{Default: got.Default, Dark: icon(squareSVG("0.5"))}
	data, err := mcpregistry.WithCatalogIcons(stored.Data, replacement)
	require.NoError(t, err)
	_, err = svc.Save(ctx, stored.ID, mcpregistry.Token(stored), data)
	require.ErrorAs(t, err, &codeOwned)
	require.Contains(t, err.Error(), "entries/"+plainName)

	tx := testenv.BeginTx(t, ctx, db)
	for _, icons := range []mcpregistry.CatalogIcons{replacement, {Default: nil, Dark: nil}} {
		_, err = svc.CheckCatalogIconsTx(ctx, tx, stored.ID, mcpregistry.Token(stored), icons)
		require.ErrorAs(t, err, &codeOwned)
		_, err = svc.SetCatalogIconsTx(ctx, tx, stored.ID, mcpregistry.Token(stored), icons)
		require.ErrorAs(t, err, &codeOwned)
	}
	require.NoError(t, tx.Rollback(ctx))

	// An explicit dark clear is not applied if storing the new light icon
	// fails. Without a store the clear needs no upload and can still apply.
	files[plainName+"/entry.json"].Data = []byte(`{"published":true,"defaultVersion":"1.0.0","clearIcons":{"dark":true}}`)
	files[plainName+"/icon.svg"].Data = squareSVG("0.5")
	entries = fixture(t, files)
	_, err = catalogue.ApplyEntries(ctx, logger, svc, entries, failingIconStore{}, time.Now())
	require.ErrorContains(t, err, "icon storage unavailable")
	afterFailure, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.Token(stored), mcpregistry.Token(afterFailure))

	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	stored, err = svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	got, err = mcpregistry.ParseCatalogIcons(stored.Data)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.CatalogIcons{Default: icon(repoLight), Dark: nil}, got)

	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged, "clearing a slot is idempotent")
}
