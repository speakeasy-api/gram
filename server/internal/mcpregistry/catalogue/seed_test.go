package catalogue_test

import (
	"context"
	"encoding/json"
	"log"
	"maps"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	assetrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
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

// The behaviour tests use fixed fixtures so they do not depend on which
// authored entry sorts first or which fields it has.
const (
	vendorName    = "example.test/vendor"
	vendorVersion = `{"server":{"name":"example.test/vendor","title":"Vendor","description":"Vendor MCP","version":"1.0.0","icons":[{"mimeType":"image/png","src":"https://icons.example.test/vendor.png"}],"remotes":[{"type":"streamable-http","url":"https://mcp.example.test/vendor"}]},"_meta":{"com.speakeasy.ai/catalog":{"documentationUrl":"https://docs.example.test/vendor","supportsDcr":true},"com.speakeasy.ai/okta":{"oinNames":["example_vendor"],"xaaIssuer":"https://auth.example.test","xaaSignOnModes":["SAML_2_0"]}}}`
	// plainName sorts before vendorName and has no Okta mapping.
	plainName    = "example.test/a-plain"
	plainRecord  = `{"server":{"name":"example.test/a-plain","description":"Plain","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/plain"}]}}`
	publishedOne = `{"published":true,"defaultVersion":"1.0.0"}`
)

// fixture loads the given files as a catalogue.
func fixture(t *testing.T, files fstest.MapFS) []catalogue.Entry {
	t.Helper()
	entries, err := catalogue.LoadFS(files)
	require.NoError(t, err)
	return entries
}

// vendor returns the vendor fixture and its seed fields.
func vendor(t *testing.T) ([]catalogue.Entry, catalogue.SeedFields) {
	t.Helper()
	entries := fixture(t, fstest.MapFS{
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
	})
	f, err := entries[0].SeedFields()
	require.NoError(t, err)
	require.NotNil(t, f.Mapping)
	require.NotEmpty(t, f.IconURL)
	require.NotEmpty(t, f.DocumentationURL)
	require.True(t, f.SupportsDCR)
	return entries, f
}

func remotesOf(f catalogue.SeedFields) []map[string]string {
	remotes := make([]map[string]string, 0, len(f.Remotes))
	for _, r := range f.Remotes {
		remotes = append(remotes, map[string]string{"type": r.Type, "url": r.URL})
	}
	return remotes
}

func newService(t *testing.T, dbName string) (*mcpregistry.Service, *mcpregistry.Validator, *registryrepo.Queries, *assetrepo.Queries) {
	t.Helper()
	v, err := mcpregistry.LoadValidator()
	require.NoError(t, err)
	db, err := infra.CloneTestDatabase(t, dbName)
	require.NoError(t, err)
	return mcpregistry.New(db, v), v, registryrepo.New(db), assetrepo.New(db)
}

// TestApplyEmbeddedCatalogue applies the authored catalogue to an empty
// registry and checks a second run changes nothing.
func TestApplyEmbeddedCatalogue(t *testing.T) {
	t.Parallel()
	svc, v, _, _ := newService(t, "catalogueembeddedtestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	entries, err := catalogue.Load()
	require.NoError(t, err)
	require.NotEmpty(t, entries)

	result, err := catalogue.Apply(ctx, logger, svc, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: len(entries), Updated: 0, Unchanged: 0}, result)
	for _, entry := range entries {
		f, err := entry.SeedFields()
		require.NoError(t, err)
		e, err := svc.GetByName(ctx, f.Name)
		require.NoError(t, err)
		require.Empty(t, v.ValidateStored(e.Data), f.Name)
		require.Equal(t, entry.Published, e.Published, f.Name)
		if f.Mapping != nil {
			mapping, err := mcpregistry.ParseOktaMapping(e.Data)
			require.NoError(t, err)
			require.Equal(t, *f.Mapping, mapping)
		}
		if f.IconURL != "" {
			require.Contains(t, string(e.Data), f.IconURL)
		}
		recorded, _ := storedSupportsDCR(t, e.Data)
		require.Equal(t, f.SupportsDCR, recorded, f.Name)
	}

	result, err = catalogue.Apply(ctx, logger, svc, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 0, Unchanged: len(entries)}, result)
}

func TestApplyIsAtomicAndCodeWins(t *testing.T) {
	t.Parallel()
	svc, _, queries, assetQueries := newService(t, "catalogueconflicttestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	_, first := vendor(t)
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
	})

	// An Okta name another entry already claims fails the sync, and nothing
	// is written, not even the entry that sorts first.
	claim := `{"server":{"name":"example.test/squatter","description":"Squatter","version":"1","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/okta":{"oinNames":[` + strconv.Quote(first.Mapping.OINNames[0]) + `]}}}`
	squatter, err := svc.Create(ctx, json.RawMessage(claim))
	require.NoError(t, err)
	_, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	var invalid *mcpregistry.InvalidError
	require.ErrorAs(t, err, &invalid)
	require.Contains(t, invalid.Issues[0].Message, "example.test/squatter")
	_, err = svc.GetByName(ctx, plainName)
	require.ErrorIs(t, err, mcpregistry.ErrNotFound)
	_, err = svc.GetByName(ctx, vendorName)
	require.ErrorIs(t, err, mcpregistry.ErrNotFound)
	_, err = svc.Save(ctx, squatter.ID, mcpregistry.Token(squatter), json.RawMessage(`{"server":{"name":"example.test/squatter","description":"Squatter","version":"1","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`))
	require.NoError(t, err)

	result, err := catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 2, Updated: 0, Unchanged: 0}, result)

	base, err := url.Parse("https://assets.example")
	require.NoError(t, err)
	svc.WithAssetBaseURL(base)
	iconAsset, err := assetQueries.CreatePlatformAsset(ctx, assetrepo.CreatePlatformAssetParams{Name: "icon.svg", Url: "icon.svg", Sha256: conv.ToPGText("icon"), Kind: "image", ContentType: "image/svg+xml", ContentLength: 10})
	require.NoError(t, err)
	icon := &mcpregistry.CatalogIcon{Src: assets.ServeImageURL(base, iconAsset.ID), MimeType: "image/svg+xml", Sizes: []string{"any"}}

	// Edits made outside the repository, here through a service without the
	// code-owned guard on a row that predates source tracking, are replaced
	// by the next sync.
	created, err := svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.SourceCode, created.Source)
	require.NoError(t, queries.SetEntrySource(ctx, registryrepo.SetEntrySourceParams{ID: created.ID, Source: mcpregistry.SourceDatabase}))
	var root map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(created.Data, &root))
	var meta map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(root["_meta"], &meta))
	meta["com.speakeasy.ai/catalog"] = json.RawMessage(`{"documentationUrl":"https://docs.example.test/edited"}`)
	meta[mcpregistry.OktaNamespace] = json.RawMessage(`{"oinNames":["staff-added"],"xaaSignOnModes":[]}`)
	rawMeta, err := json.Marshal(meta)
	require.NoError(t, err)
	root["_meta"] = rawMeta
	var server map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(root["server"], &server))
	server["icons"] = json.RawMessage(`[{"src":"https://upstream.example/icon.png"}]`)
	root["server"], err = json.Marshal(server)
	require.NoError(t, err)
	edited, err := json.Marshal(root)
	require.NoError(t, err)
	edited, err = mcpregistry.WithCatalogIcons(edited, mcpregistry.CatalogIcons{Default: icon, Dark: icon})
	require.NoError(t, err)
	saved, err := svc.Save(ctx, created.ID, mcpregistry.Token(created), edited)
	require.NoError(t, err)
	_, err = svc.SetPublished(ctx, saved.ID, mcpregistry.Token(saved), false)
	require.NoError(t, err)

	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 1, Unchanged: 1}, result)
	e, err := svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	require.Equal(t, created.ID, e.ID, "the row ID installations reference is kept")
	require.Equal(t, mcpregistry.SourceCode, e.Source, "the sync claims the row back for code")
	require.True(t, e.Published)
	require.Equal(t, created.PublishedAt, e.PublishedAt, "the first publication time is kept")
	require.NotContains(t, string(e.Data), "https://docs.example.test/edited")
	require.NotContains(t, string(e.Data), "https://upstream.example/icon.png")
	require.Contains(t, string(e.Data), first.IconURL)
	link, _ := storedDocumentationURL(t, e.Data)
	require.Equal(t, first.DocumentationURL, link)
	mapping, err := mcpregistry.ParseOktaMapping(e.Data)
	require.NoError(t, err)
	require.Equal(t, *first.Mapping, mapping)
	// The code catalogue does not serve SVG icons yet, so staff uploads stay.
	icons, err := mcpregistry.ParseCatalogIcons(e.Data)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.CatalogIcons{Default: icon, Dark: icon}, icons)

	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 0, Unchanged: 2}, result)
}

func TestApplyValidatesEveryVersionBeforeWriting(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "cataloguevalidatetestdb")
	ctx := t.Context()

	// The invalid version is historical, so only full validation finds it.
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
		vendorName + "/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0"}`)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
		vendorName + "/versions/0.9.0.json": {Data: []byte(`{"server":{"name":"example.test/vendor","version":"0.9.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/old"}]}}`)},
	})

	_, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
	require.ErrorContains(t, err, vendorName+"@0.9.0")
	_, err = svc.GetByName(ctx, plainName)
	require.ErrorIs(t, err, mcpregistry.ErrNotFound, "nothing is written when any version is invalid")
}

func TestApplyEntriesWithoutOktaMappingAndUnpublished(t *testing.T) {
	t.Parallel()
	svc, _, queries, _ := newService(t, "cataloguenooktatestdb")
	ctx := t.Context()

	entries := fixture(t, fstest.MapFS{
		"example.test/plain/entry.json":          {Data: []byte(`{"published":false,"defaultVersion":"1.0.0"}`)},
		"example.test/plain/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/plain","description":"Plain","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`)},
	})

	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 1, Updated: 0, Unchanged: 0}, result)
	e, err := svc.GetByName(ctx, "example.test/plain")
	require.NoError(t, err)
	require.False(t, e.Published)
	// Created unpublished in one write: it was never published.
	require.True(t, e.PublishedAt.IsZero())
	require.NotContains(t, string(e.Data), "com.speakeasy.ai/registry")
	_, err = mcpregistry.ParseOktaMapping(e.Data)
	require.ErrorIs(t, err, mcpregistry.ErrNoOktaMapping)

	// Code owns publication: an entry published outside the repository (by
	// a build that predates source tracking) is unpublished again, keeping
	// when it was first published.
	require.NoError(t, queries.SetEntrySource(ctx, registryrepo.SetEntrySourceParams{ID: e.ID, Source: mcpregistry.SourceDatabase}))
	published, err := svc.SetPublished(ctx, e.ID, mcpregistry.Token(e), true)
	require.NoError(t, err)
	require.False(t, published.PublishedAt.IsZero())
	result, err = catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 1, Unchanged: 0}, result)
	e, err = svc.GetByName(ctx, "example.test/plain")
	require.NoError(t, err)
	require.False(t, e.Published)
	require.Equal(t, published.PublishedAt, e.PublishedAt)
}

func TestApplyRepairsNullMetadata(t *testing.T) {
	t.Parallel()
	svc, v, queries, _ := newService(t, "cataloguenulltestdb")
	ctx := t.Context()
	entries, first := vendor(t)

	// A legacy row that predates validation may hold "_meta": null; the seed
	// repairs it instead of panicking on a nil map.
	legacy, err := json.Marshal(map[string]any{
		"server": map[string]any{"name": first.Name, "description": "Legacy", "version": "1", "remotes": remotesOf(first)},
		"_meta":  nil,
	})
	require.NoError(t, err)
	require.NoError(t, queries.InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: legacy, Published: true}))

	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	e, err := svc.GetByName(ctx, first.Name)
	require.NoError(t, err)
	require.Empty(t, v.ValidateStored(e.Data))
	mapping, err := mcpregistry.ParseOktaMapping(e.Data)
	require.NoError(t, err)
	require.Equal(t, *first.Mapping, mapping)
	require.Contains(t, string(e.Data), first.IconURL)

	// A legacy published row with no publication time keeps none, so a
	// rerun has nothing to change.
	require.True(t, e.PublishedAt.IsZero())
	require.NotContains(t, string(e.Data), "com.speakeasy.ai/registry")
	result, err = catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged)
}

// TestApplyMovesAnOktaNameBetweenEntries checks claims are checked against
// the final catalogue, so a name can move to an entry that syncs earlier.
func TestApplyMovesAnOktaNameBetweenEntries(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueoktamovetestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	files := func(plain, vendor string) fstest.MapFS {
		return fstest.MapFS{
			plainName + "/entry.json":           {Data: []byte(publishedOne)},
			plainName + "/versions/1.0.0.json":  {Data: []byte(plain)},
			vendorName + "/entry.json":          {Data: []byte(publishedOne)},
			vendorName + "/versions/1.0.0.json": {Data: []byte(vendor)},
		}
	}
	_, err := catalogue.ApplyEntries(ctx, logger, svc, fixture(t, files(plainRecord, vendorVersion)), nil, time.Now())
	require.NoError(t, err)

	// plainName sorts first and takes the vendor's name.
	claimed := strings.TrimSuffix(plainRecord, "}") + `,"_meta":{"com.speakeasy.ai/okta":{"oinNames":["example_vendor"]}}}`
	released := strings.Replace(vendorVersion, `"oinNames":["example_vendor"]`, `"oinNames":["example_vendor_new"]`, 1)
	result, err := catalogue.ApplyEntries(ctx, logger, svc, fixture(t, files(claimed, released)), nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 2, result.Updated)
	e, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	mapping, err := mcpregistry.ParseOktaMapping(e.Data)
	require.NoError(t, err)
	require.Equal(t, []string{"example_vendor"}, mapping.OINNames)
}

// TestApplyReplacesStoredRecords checks the code copy replaces stored
// records the old gap-filling seed had to leave alone, keeping row IDs.
func TestApplyReplacesStoredRecords(t *testing.T) {
	t.Parallel()
	_, first := vendor(t)
	server := func(extra map[string]any) map[string]any {
		s := map[string]any{"name": first.Name, "description": "Legacy", "version": "1", "remotes": remotesOf(first)}
		maps.Copy(s, extra)
		return s
	}
	cases := map[string]map[string]any{
		"undecodable okta mapping": {"server": server(nil), "_meta": map[string]any{mcpregistry.OktaNamespace: map[string]any{"oinNames": "not-a-list"}}},
		"undecodable catalog":      {"server": server(nil), "_meta": map[string]any{"com.speakeasy.ai/catalog": "kept"}},
		"stale icon and flags":     {"server": server(map[string]any{"icons": []map[string]string{{"src": "https://icons.example.test/chosen.png"}}}), "_meta": map[string]any{"com.speakeasy.ai/catalog": map[string]any{"supportsDcr": false, "documentationUrl": "https://docs.example.test/curated"}}},
		"moved endpoint":           {"server": map[string]any{"name": first.Name, "description": "Legacy", "version": "1", "remotes": []map[string]string{{"type": "streamable-http", "url": "https://mcp.example.test/old"}}}},
	}
	i := 0
	for name, legacy := range cases {
		i++
		dbName := "cataloguereplace" + strconv.Itoa(i) + "testdb"
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, v, queries, _ := newService(t, dbName)
			ctx := t.Context()
			entries, _ := vendor(t)
			data, err := json.Marshal(legacy)
			require.NoError(t, err)
			id := uuid.New()
			require.NoError(t, queries.InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: id, Data: data, Published: true}))

			result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
			require.NoError(t, err)
			require.Equal(t, catalogue.Result{Created: 0, Updated: 1, Unchanged: 0}, result)
			e, err := svc.GetByName(ctx, first.Name)
			require.NoError(t, err)
			require.Equal(t, id, e.ID)
			require.Empty(t, v.ValidateStored(e.Data))
			require.Contains(t, string(e.Data), first.IconURL)
			require.Contains(t, string(e.Data), "https://mcp.example.test/vendor")
			require.NotContains(t, string(e.Data), "https://mcp.example.test/old")
			mapping, err := mcpregistry.ParseOktaMapping(e.Data)
			require.NoError(t, err)
			require.Equal(t, *first.Mapping, mapping)
			dcr, _ := storedSupportsDCR(t, e.Data)
			require.True(t, dcr)
			link, _ := storedDocumentationURL(t, e.Data)
			require.Equal(t, first.DocumentationURL, link)
		})
	}
}

// TestApplyWritesAnEmptySignOnModeList checks an authored empty mode list
// replaces stored modes rather than being dropped as absent.
func TestApplyWritesAnEmptySignOnModeList(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueemptymodestestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	files := func(version string) fstest.MapFS {
		return fstest.MapFS{
			vendorName + "/entry.json":          {Data: []byte(publishedOne)},
			vendorName + "/versions/1.0.0.json": {Data: []byte(version)},
		}
	}
	_, err := catalogue.ApplyEntries(ctx, logger, svc, fixture(t, files(vendorVersion)), nil, time.Now())
	require.NoError(t, err)

	emptied := strings.Replace(vendorVersion, `"xaaSignOnModes":["SAML_2_0"]`, `"xaaSignOnModes":[]`, 1)
	require.NotEqual(t, vendorVersion, emptied)
	result, err := catalogue.ApplyEntries(ctx, logger, svc, fixture(t, files(emptied)), nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	e, err := svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	mapping, err := mcpregistry.ParseOktaMapping(e.Data)
	require.NoError(t, err)
	require.NotNil(t, mapping.XAASignOnModes)
	require.Empty(t, mapping.XAASignOnModes)
}

// TestApplyRefusesAnOlderCatalogue checks a seed run from an earlier deploy
// that runs after a newer one changes nothing: it neither reverts entries
// nor releases ones only the newer catalogue has.
func TestApplyRefusesAnOlderCatalogue(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueolderrefusedtestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	older := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	newer := older.Add(time.Hour)

	newCatalogue := fixture(t, fstest.MapFS{
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
	})
	result, err := catalogue.ApplyEntries(ctx, logger, svc, newCatalogue, nil, newer)
	require.NoError(t, err)
	require.Equal(t, 2, result.Created)
	before := map[string]mcpregistry.Entry{}
	for _, name := range []string{plainName, vendorName} {
		before[name], err = svc.GetByName(ctx, name)
		require.NoError(t, err)
	}

	// The older catalogue lacks plainName and has an older vendor record.
	oldCatalogue := fixture(t, fstest.MapFS{
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(strings.Replace(vendorVersion, `"Vendor MCP"`, `"Old vendor MCP"`, 1))},
	})
	result, err = catalogue.ApplyEntries(ctx, logger, svc, oldCatalogue, nil, older)
	require.NoError(t, err, "a stale run completes, so the workflow does not retry it")
	require.Equal(t, catalogue.Result{Stale: true}, result)
	for name, want := range before {
		got, err := svc.GetByName(ctx, name)
		require.NoError(t, err)
		require.Equal(t, want, got, name)
	}

	// A retry of the newer run carries the same generation and still syncs.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, newCatalogue, nil, newer)
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Unchanged: 2}, result)

	// An unstamped build has the zero generation and never wins.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, oldCatalogue, nil, time.Time{})
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Stale: true}, result)
}

// TestApplyUnstampedBuildsSyncOverEachOther checks local, unstamped seeding
// keeps working: the zero generation round-trips and equal generations sync.
func TestApplyUnstampedBuildsSyncOverEachOther(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueunstampedtestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":          {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json": {Data: []byte(plainRecord)},
	})
	result, err := catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Time{})
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Time{})
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Unchanged: 1}, result)
}

func TestCodeOwnedEntriesRejectStaffWrites(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "cataloguecodeownedtestdb")
	ctx := t.Context()
	svc.WithCodeOwned(func(name string) bool { return name == vendorName })
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
	})

	// The sync itself is how code changes arrive, so the guard allows it.
	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 2, result.Created)

	owned, err := svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	var codeOwned *mcpregistry.CodeOwnedError
	var record struct {
		Server map[string]any  `json:"server"`
		Meta   json.RawMessage `json:"_meta,omitempty"`
	}
	require.NoError(t, json.Unmarshal(owned.Data, &record))
	record.Server["description"] = "Edited by staff."
	edited, err := json.Marshal(record)
	require.NoError(t, err)
	_, err = svc.Save(ctx, owned.ID, mcpregistry.Token(owned), edited)
	require.ErrorAs(t, err, &codeOwned)
	require.Contains(t, err.Error(), "server/internal/mcpregistry/catalogue/entries/"+vendorName)
	_, err = svc.SetPublished(ctx, owned.ID, mcpregistry.Token(owned), false)
	require.ErrorAs(t, err, &codeOwned)
	_, err = svc.Create(ctx, json.RawMessage(strings.Replace(plainRecord, plainName, vendorName, 1)))
	require.ErrorAs(t, err, &codeOwned)

	// A save that changes nothing keeps the edit token, so a pending icon
	// edit does not go stale.
	unchanged, err := svc.Save(ctx, owned.ID, mcpregistry.Token(owned), owned.Data)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.Token(owned), mcpregistry.Token(unchanged))

	// The stored source also guards an entry this build's catalogue does
	// not list, as when an admin pod rolls out before the worker that
	// synced it.
	synced, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.SourceCode, synced.Source)
	_, err = svc.SetPublished(ctx, synced.ID, mcpregistry.Token(synced), false)
	require.ErrorAs(t, err, &codeOwned)

	// Staff-created entries stay editable.
	staff, err := svc.Create(ctx, json.RawMessage(strings.Replace(plainRecord, plainName, "example.test/staff", 1)))
	require.NoError(t, err)
	require.Equal(t, mcpregistry.SourceDatabase, staff.Source)
	_, err = svc.SetPublished(ctx, staff.ID, mcpregistry.Token(staff), false)
	require.NoError(t, err)
}

// TestApplyRetiresOverlaysReplacedByCode checks a published code entry that
// lists a promotion overlay's endpoint unpublishes the overlay, while staff
// entries and overlays on other endpoints are left alone.
func TestApplyRetiresOverlaysReplacedByCode(t *testing.T) {
	t.Parallel()
	svc, _, queries, _ := newService(t, "catalogueoverlaytestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	entries, _ := vendor(t)

	create := func(name, endpoint string, source string) mcpregistry.Entry {
		t.Helper()
		record := `{"server":{"name":"` + name + `","description":"Promoted","version":"1.0.0","remotes":[{"type":"streamable-http","url":"` + endpoint + `"}]}}`
		e, err := svc.Create(ctx, json.RawMessage(record))
		require.NoError(t, err)
		require.NoError(t, queries.SetEntrySource(ctx, registryrepo.SetEntrySourceParams{ID: e.ID, Source: source}))
		e, err = svc.SetPublished(ctx, e.ID, mcpregistry.Token(e), true)
		require.NoError(t, err)
		return e
	}
	// Endpoints compare with the scheme and host case-insensitive.
	overlay := create("example.test/promoted", "https://MCP.example.test/vendor", mcpregistry.SourceOverlay)
	other := create("example.test/promoted-other", "https://mcp.example.test/other", mcpregistry.SourceOverlay)
	staff := create("example.test/staff", "https://mcp.example.test/vendor", mcpregistry.SourceDatabase)

	result, err := catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Retired)

	retired, err := svc.Get(ctx, overlay.ID)
	require.NoError(t, err)
	require.False(t, retired.Published)
	require.Equal(t, mcpregistry.SourceOverlay, retired.Source, "a retired overlay keeps its row and source")
	_, err = svc.SetPublished(ctx, retired.ID, mcpregistry.Token(retired), true)
	require.ErrorIs(t, err, mcpregistry.ErrConflict, "even a fresh token cannot republish a replaced overlay")
	for _, id := range []uuid.UUID{other.ID, staff.ID} {
		kept, err := svc.Get(ctx, id)
		require.NoError(t, err)
		require.True(t, kept.Published)
	}

	// A retired overlay stays retired on the next sync.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil, time.Now())
	require.NoError(t, err)
	require.Zero(t, result.Retired)
}

// TestApplyClaimsAndReleasesEntries checks the sync records which rows code
// owns: an existing staff row it syncs becomes code's, and a code row the
// catalogue drops is unpublished and goes back to staff.
func TestApplyClaimsAndReleasesEntries(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "cataloguesourcetestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	vendorOnly, _ := vendor(t)
	both := fixture(t, fstest.MapFS{
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
	})

	// A staff entry the catalogue later adds is claimed even though its
	// content already matches.
	staff, err := svc.Create(ctx, json.RawMessage(plainRecord))
	require.NoError(t, err)
	require.Equal(t, mcpregistry.SourceDatabase, staff.Source)
	result, err := catalogue.ApplyEntries(ctx, logger, svc, both, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, result.Created)
	require.Zero(t, result.Released)
	for _, name := range []string{plainName, vendorName} {
		e, err := svc.GetByName(ctx, name)
		require.NoError(t, err)
		require.Equal(t, mcpregistry.SourceCode, e.Source, name)
	}
	claimed, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Equal(t, staff.ID, claimed.ID)

	// Dropping an entry from the catalogue unpublishes it and hands it back
	// to staff, who can publish it again.
	published, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.True(t, published.Published)
	result, err = catalogue.ApplyEntries(ctx, logger, svc, vendorOnly, nil, time.Now())
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 0, Unchanged: 1, Released: 1}, result)
	released, err := svc.GetByName(ctx, plainName)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.SourceDatabase, released.Source)
	require.False(t, released.Published)
	require.NotEqual(t, mcpregistry.Token(published), mcpregistry.Token(released), "unpublishing moves the edit token")
	republished, err := svc.SetPublished(ctx, released.ID, mcpregistry.Token(released), true)
	require.NoError(t, err)
	require.True(t, republished.Published)
	kept, err := svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.SourceCode, kept.Source)
}

// storedSupportsDCR reads the catalog flag and whether the record sets it.
func storedSupportsDCR(t *testing.T, data json.RawMessage) (bool, bool) {
	t.Helper()
	var root struct {
		Meta map[string]map[string]json.RawMessage `json:"_meta"`
	}
	require.NoError(t, json.Unmarshal(data, &root))
	raw, ok := root.Meta["com.speakeasy.ai/catalog"]["supportsDcr"]
	if !ok {
		return false, false
	}
	var value bool
	require.NoError(t, json.Unmarshal(raw, &value))
	return value, true
}

// storedDocumentationURL reads the catalog documentation link and whether the
// record sets it.
func storedDocumentationURL(t *testing.T, data json.RawMessage) (string, bool) {
	t.Helper()
	var root struct {
		Meta map[string]map[string]json.RawMessage `json:"_meta"`
	}
	require.NoError(t, json.Unmarshal(data, &root))
	raw, ok := root.Meta["com.speakeasy.ai/catalog"]["documentationUrl"]
	if !ok {
		return "", false
	}
	var value string
	require.NoError(t, json.Unmarshal(raw, &value))
	return value, true
}
