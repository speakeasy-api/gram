package catalogue_test

import (
	"context"
	"encoding/json"
	"log"
	"net/url"
	"os"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	assetrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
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

	result, err := catalogue.Apply(ctx, logger, svc, nil)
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

	result, err = catalogue.Apply(ctx, logger, svc, nil)
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 0, Unchanged: len(entries)}, result)
}

func TestApplyRecoversFromConflictAndPreservesStaffEdits(t *testing.T) {
	t.Parallel()
	svc, _, _, assetQueries := newService(t, "catalogueconflicttestdb")
	ctx := t.Context()
	logger := testenv.NewLogger(t)
	vendorEntries, first := vendor(t)
	entries := fixture(t, fstest.MapFS{
		plainName + "/entry.json":           {Data: []byte(publishedOne)},
		plainName + "/versions/1.0.0.json":  {Data: []byte(plainRecord)},
		vendorName + "/entry.json":          {Data: []byte(publishedOne)},
		vendorName + "/versions/1.0.0.json": {Data: []byte(vendorVersion)},
	})
	require.Len(t, vendorEntries, 1)

	// A name another entry already claims stops the seed at that entry.
	// Entries before it are created and count as unchanged on the retry.
	claim := `{"server":{"name":"example.test/squatter","description":"Squatter","version":"1","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]},"_meta":{"com.speakeasy.ai/okta":{"oinNames":[` + strconv.Quote(first.Mapping.OINNames[0]) + `]}}}`
	squatter, err := svc.Create(ctx, json.RawMessage(claim))
	require.NoError(t, err)
	_, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil)
	var invalid *mcpregistry.InvalidError
	require.ErrorAs(t, err, &invalid)
	require.Contains(t, invalid.Issues[0].Message, "example.test/squatter")
	_, err = svc.GetByName(ctx, vendorName)
	require.ErrorIs(t, err, mcpregistry.ErrNotFound)
	_, err = svc.Save(ctx, squatter.ID, mcpregistry.Token(squatter), json.RawMessage(`{"server":{"name":"example.test/squatter","description":"Squatter","version":"1","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`))
	require.NoError(t, err)

	result, err := catalogue.ApplyEntries(ctx, logger, svc, entries, nil)
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 1, Updated: 0, Unchanged: 1}, result)

	base, err := url.Parse("https://assets.example")
	require.NoError(t, err)
	svc.WithAssetBaseURL(base)
	iconAsset, err := assetQueries.CreatePlatformAsset(ctx, assetrepo.CreatePlatformAssetParams{Name: "icon.svg", Url: "icon.svg", Sha256: "icon", Kind: "image", ContentType: "image/svg+xml", ContentLength: 10})
	require.NoError(t, err)
	icon := &mcpregistry.CatalogIcon{Src: assets.ServeImageURL(base, iconAsset.ID), MimeType: "image/svg+xml", Sizes: []string{"any"}}
	// Staff edits survive a re-run, inside the namespace and outside it: the
	// seed adds its own names next to the one staff added.
	e, err := svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	var root map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(e.Data, &root))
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
	_, err = svc.Save(ctx, e.ID, mcpregistry.Token(e), edited)
	require.NoError(t, err)

	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil)
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 1, Unchanged: 1}, result)
	e, err = svc.GetByName(ctx, vendorName)
	require.NoError(t, err)
	require.Contains(t, string(e.Data), "https://docs.example.test/edited")
	require.Contains(t, string(e.Data), "https://upstream.example/icon.png")
	icons, err := mcpregistry.ParseCatalogIcons(e.Data)
	require.NoError(t, err)
	require.Equal(t, mcpregistry.CatalogIcons{Default: icon, Dark: icon}, icons)
	mapping, err := mcpregistry.ParseOktaMapping(e.Data)
	require.NoError(t, err)
	require.Equal(t, append([]string{"staff-added"}, first.Mapping.OINNames...), mapping.OINNames)
	require.NotNil(t, mapping.XAASignOnModes)
	require.Empty(t, mapping.XAASignOnModes, "an explicitly empty mode list is a staff decision")
	require.Equal(t, first.Mapping.XAAIssuer, mapping.XAAIssuer)

	// With nothing left to add, the staff edits do not count as drift.
	result, err = catalogue.ApplyEntries(ctx, logger, svc, entries, nil)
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

	_, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.ErrorContains(t, err, vendorName+"@0.9.0")
	_, err = svc.GetByName(ctx, plainName)
	require.ErrorIs(t, err, mcpregistry.ErrNotFound, "nothing is written when any version is invalid")
}

func TestApplyEntriesWithoutOktaMappingAndUnpublished(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "cataloguenooktatestdb")
	ctx := t.Context()

	entries := fixture(t, fstest.MapFS{
		"example.test/plain/entry.json":          {Data: []byte(`{"published":false,"defaultVersion":"1.0.0"}`)},
		"example.test/plain/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/plain","description":"Plain","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/mcp"}]}}`)},
	})

	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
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

	// An existing entry's publication is left to staff until code owns it.
	published, err := svc.SetPublished(ctx, e.ID, mcpregistry.Token(e), true)
	require.NoError(t, err)
	require.False(t, published.PublishedAt.IsZero())
	result, err = catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.NoError(t, err)
	require.Equal(t, catalogue.Result{Created: 0, Updated: 0, Unchanged: 1}, result)
	e, err = svc.GetByName(ctx, "example.test/plain")
	require.NoError(t, err)
	require.True(t, e.Published)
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

	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	e, err := svc.GetByName(ctx, first.Name)
	require.NoError(t, err)
	require.Empty(t, v.ValidateStored(e.Data))
	mapping, err := mcpregistry.ParseOktaMapping(e.Data)
	require.NoError(t, err)
	require.Equal(t, *first.Mapping, mapping)
	require.Contains(t, string(e.Data), first.IconURL)
}

func TestApplyKeepsExistingIcon(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "catalogueicontestdb")
	ctx := t.Context()
	entries, first := vendor(t)

	const chosen = "https://icons.example.test/chosen.png"
	stored, err := json.Marshal(map[string]any{
		"server": map[string]any{"name": first.Name, "description": "Curated", "version": "1", "remotes": remotesOf(first), "icons": []map[string]string{{"src": chosen}}},
		"_meta":  map[string]any{mcpregistry.OktaNamespace: first.Mapping, "com.speakeasy.ai/catalog": map[string]any{"supportsDcr": false, "documentationUrl": "https://docs.example.test/curated"}},
	})
	require.NoError(t, err)
	_, err = svc.Create(ctx, stored)
	require.NoError(t, err)

	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.NoError(t, err)
	require.Equal(t, 1, result.Unchanged)
	e, err := svc.GetByName(ctx, first.Name)
	require.NoError(t, err)
	require.Contains(t, string(e.Data), chosen)
	require.NotContains(t, string(e.Data), first.IconURL)
	recorded, present := storedSupportsDCR(t, e.Data)
	require.True(t, present)
	require.False(t, recorded)
}

func TestApplyAddsMissingDocumentationURL(t *testing.T) {
	t.Parallel()
	svc, v, _, _ := newService(t, "cataloguedocsaddtestdb")
	ctx := t.Context()
	entries, f := vendor(t)

	// An entry created before the seed had a documentation link gets it.
	stored, err := json.Marshal(map[string]any{
		"server": map[string]any{"name": f.Name, "description": "Seeded", "version": "1", "remotes": remotesOf(f)},
		"_meta":  map[string]any{mcpregistry.OktaNamespace: f.Mapping, "com.speakeasy.ai/catalog": map[string]any{"supportsDcr": f.SupportsDCR}},
	})
	require.NoError(t, err)
	_, err = svc.Create(ctx, stored)
	require.NoError(t, err)

	result, err := catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.NoError(t, err)
	require.Equal(t, 1, result.Updated)
	e, err := svc.GetByName(ctx, f.Name)
	require.NoError(t, err)
	require.Empty(t, v.ValidateStored(e.Data))
	link, present := storedDocumentationURL(t, e.Data)
	require.True(t, present)
	require.Equal(t, f.DocumentationURL, link)
}

func TestApplyKeepsStaffDocumentationURL(t *testing.T) {
	t.Parallel()
	svc, _, _, _ := newService(t, "cataloguedocskeeptestdb")
	ctx := t.Context()
	entries, f := vendor(t)

	const chosen = "https://docs.example.test/staff-chosen"
	stored, err := json.Marshal(map[string]any{
		"server": map[string]any{"name": f.Name, "description": "Curated", "version": "1", "remotes": remotesOf(f), "icons": []map[string]string{{"src": "https://icons.example.test/chosen.png"}}},
		"_meta":  map[string]any{mcpregistry.OktaNamespace: f.Mapping, "com.speakeasy.ai/catalog": map[string]any{"supportsDcr": f.SupportsDCR, "documentationUrl": chosen}},
	})
	require.NoError(t, err)
	_, err = svc.Create(ctx, stored)
	require.NoError(t, err)

	_, err = catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.NoError(t, err)
	e, err := svc.GetByName(ctx, f.Name)
	require.NoError(t, err)
	link, present := storedDocumentationURL(t, e.Data)
	require.True(t, present)
	require.Equal(t, chosen, link)
}

func TestApplyLeavesAnUndecodableOktaMappingAlone(t *testing.T) {
	t.Parallel()
	svc, _, queries, _ := newService(t, "cataloguemappingtestdb")
	ctx := t.Context()
	entries, first := vendor(t)

	// A legacy row whose namespace does not decode is for staff to repair;
	// the seed must not write over it.
	legacy, err := json.Marshal(map[string]any{
		"server": map[string]any{"name": first.Name, "description": "Legacy", "version": "1", "remotes": remotesOf(first)},
		"_meta":  map[string]any{mcpregistry.OktaNamespace: map[string]any{"oinNames": "not-a-list"}},
	})
	require.NoError(t, err)
	require.NoError(t, queries.InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: legacy, Published: true}))

	_, err = catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.ErrorContains(t, err, "decode okta mapping")
	e, err := svc.GetByName(ctx, first.Name)
	require.NoError(t, err)
	require.JSONEq(t, string(legacy), string(e.Data))
}

func TestApplyRefusesUndecodableCatalogMetadata(t *testing.T) {
	t.Parallel()
	svc, _, queries, _ := newService(t, "cataloguecatalogtestdb")
	ctx := t.Context()
	entries, f := vendor(t)

	// A legacy row whose catalog namespace is not an object is left alone
	// rather than replaced with only the seeded flag.
	legacy, err := json.Marshal(map[string]any{
		"server": map[string]any{"name": f.Name, "description": "Legacy", "version": "1", "remotes": remotesOf(f)},
		"_meta":  map[string]any{"com.speakeasy.ai/catalog": "kept"},
	})
	require.NoError(t, err)
	require.NoError(t, queries.InsertRegistryEntryFixture(ctx, registryrepo.InsertRegistryEntryFixtureParams{ID: uuid.New(), Data: legacy, Published: true}))

	_, err = catalogue.ApplyEntries(ctx, testenv.NewLogger(t), svc, entries, nil)
	require.ErrorContains(t, err, "decode catalog metadata")
	e, err := svc.GetByName(ctx, f.Name)
	require.NoError(t, err)
	require.JSONEq(t, string(legacy), string(e.Data))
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
