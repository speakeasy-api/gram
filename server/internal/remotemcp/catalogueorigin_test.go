package remotemcp_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	mcpregistryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// createOriginServer creates a server at url naming specifier and version,
// and returns its stored row.
func createOriginServer(t *testing.T, ctx context.Context, ti *testInstance, url string, specifier, version *string) (*repo.RemoteMcpServer, error) {
	t.Helper()
	created, err := ti.service.CreateServer(ctx, &gen.CreateServerPayload{
		SessionToken:      nil,
		ApikeyToken:       nil,
		ProjectSlugInput:  nil,
		Name:              nil,
		URL:               url,
		TransportType:     "streamable-http",
		RegistrySpecifier: specifier,
		RegistryVersion:   version,
	})
	if err != nil {
		return nil, fmt.Errorf("create server: %w", err)
	}
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	row, err := repo.New(ti.conn).GetServerByID(ctx, repo.GetServerByIDParams{ID: uuid.MustParse(created.ID), ProjectID: *authCtx.ProjectID})
	require.NoError(t, err)
	return &row, nil
}

func TestCreateServerRecordsCatalogueOrigin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	entries, err := catalogue.Load()
	require.NoError(t, err)
	var entry catalogue.Entry
	var remoteURL string
	for _, e := range entries {
		v, ok, err := catalogue.FindVersion(entries, e.Name, e.DefaultVersion)
		require.NoError(t, err)
		if ok && len(v.Remotes) > 0 && !strings.Contains(v.Remotes[0].URL, "{") {
			entry, remoteURL = e, v.Remotes[0].URL
			break
		}
	}
	require.NotEmpty(t, remoteURL)

	row, err := createOriginServer(t, ctx, ti, remoteURL, &entry.Name, &entry.DefaultVersion)
	require.NoError(t, err)
	require.Equal(t, pgtype.Text{String: entry.Name, Valid: true}, row.RegistrySpecifier)
	require.Equal(t, pgtype.Text{String: entry.DefaultVersion, Valid: true}, row.RegistryVersion)

	// An entry from another registry installs without recording anything.
	other := "io.example.other/mcp"
	row, err = createOriginServer(t, ctx, ti, remoteURL, &other, new("1.0.0"))
	require.NoError(t, err)
	require.False(t, row.RegistrySpecifier.Valid)
	require.False(t, row.RegistryVersion.Valid)

	row, err = createOriginServer(t, ctx, ti, remoteURL, &entry.Name, new("0.0.0-missing"))
	require.NoError(t, err)
	require.False(t, row.RegistrySpecifier.Valid, "an unknown version records nothing")

	row, err = createOriginServer(t, ctx, ti, "https://mcp.example.com", &entry.Name, &entry.DefaultVersion)
	require.NoError(t, err)
	require.False(t, row.RegistrySpecifier.Valid, "a URL the version doesn't list records nothing")

	row, err = createOriginServer(t, ctx, ti, remoteURL, nil, nil)
	require.NoError(t, err)
	require.False(t, row.RegistrySpecifier.Valid)
}

func TestCreateServerRejectsHalfACatalogueOrigin(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	name := "io.example/mcp"

	for _, tc := range []struct{ specifier, version *string }{
		{&name, nil},
		{nil, new("1.0.0")},
		{new(""), new("1.0.0")},
	} {
		_, err := createOriginServer(t, ctx, ti, "https://mcp.example.com", tc.specifier, tc.version)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	}
}

func TestResolveCatalogueOriginRefusesEntriesMissingASecret(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	entries, err := catalogue.Load()
	require.NoError(t, err)
	var name, version, remoteURL string
	for _, e := range entries {
		v, ok, err := catalogue.FindVersion(entries, e.Name, e.DefaultVersion)
		require.NoError(t, err)
		if ok && len(v.Remotes) > 0 && !strings.Contains(v.Remotes[0].URL, "{") {
			name, version, remoteURL = e.Name, e.DefaultVersion, v.Remotes[0].URL
			break
		}
	}
	require.NotEmpty(t, remoteURL)
	slots := map[string][]mcpregistry.SecretSlot{
		name: {{Key: "oauth_client", Description: "x", Required: true, Kind: mcpregistry.SecretKindOAuthClient, Issuer: "vendor-for-origin"}},
	}

	_, err = remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, slots, &name, &version, remoteURL)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeConflict, oopsErr.Code)

	// Another registry's entry with the same name but a different endpoint
	// isn't the code entry, so it installs as before and records nothing.
	origin, err := remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, slots, &name, &version, "https://other.example.test/mcp")
	require.NoError(t, err)
	require.False(t, origin.Specifier.Valid)
	origin, err = remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, slots, &name, new("0.0.0-other"), remoteURL)
	require.NoError(t, err)
	require.False(t, origin.Specifier.Valid)

	// Entries without slots, and installs naming no entry, are unaffected.
	_, err = remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, map[string][]mcpregistry.SecretSlot{}, &name, &version, remoteURL)
	require.NoError(t, err)
	_, err = remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, slots, nil, nil, remoteURL)
	require.NoError(t, err)

	// Once the global issuer has a global client, the install goes ahead.
	registry := mcpregistryrepo.New(ti.conn)
	issuer, err := registry.InsertGlobalIssuerFixture(ctx, mcpregistryrepo.InsertGlobalIssuerFixtureParams{Slug: "vendor-for-origin", Issuer: "https://vendor.example.test"})
	require.NoError(t, err)
	require.NoError(t, registry.InsertGlobalIssuerClientFixture(ctx, mcpregistryrepo.InsertGlobalIssuerClientFixtureParams{RemoteSessionIssuerID: issuer, Deleted: false, TokenEndpointAuthMethod: pgtype.Text{String: "", Valid: false}, ClientSecretEncrypted: pgtype.Text{String: "", Valid: false}}))
	origin, err = remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, slots, &name, &version, remoteURL)
	require.NoError(t, err)
	require.Equal(t, pgtype.Text{String: name, Valid: true}, origin.Specifier)
}

func TestResolveCatalogueOriginPreservesPublishedOverlay(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	name, version, remoteURL := "app.linear/mcp", "1.0.0", "https://mcp.linear.app/mcp"
	slots := map[string][]mcpregistry.SecretSlot{
		name: {{Key: "oauth_client", Description: "x", Required: true, Kind: mcpregistry.SecretKindOAuthClient, Issuer: "vendor-for-overlay-origin"}},
	}
	resolve := func(url string) (remotemcp.CatalogueOrigin, error) {
		return remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, slots, &name, &version, url)
	}
	assertGated := func(t *testing.T, url string) {
		t.Helper()
		_, err := resolve(url)
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, oops.CodeConflict, shareable.Code)
	}
	assertGated(t, remoteURL)

	registry := mcpregistryrepo.New(ti.conn)
	overlay, err := registry.CreateEntry(ctx, mcpregistryrepo.CreateEntryParams{
		Data:              fmt.Appendf(nil, `{"server":{"name":%q,"version":%q,"remotes":[{"type":"streamable-http","url":%q}]}}`, name, version, remoteURL),
		Published:         true,
		PublishedAt:       pgtype.Timestamptz{},
		Source:            mcpregistry.SourceOverlay,
		StoredRecordLimit: mcpregistry.StoredRecordByteLimit,
	})
	require.NoError(t, err)

	// Follow the same row from live overlay to unpublished to code-owned.
	origin, err := resolve(remoteURL)
	require.NoError(t, err)
	require.Equal(t, remotemcp.CatalogueOrigin{}, origin)
	assertGated(t, remoteURL+"/") // Not advertised by the overlay.

	require.NoError(t, registry.SetRegistryEntryPublishedFixture(ctx, mcpregistryrepo.SetRegistryEntryPublishedFixtureParams{ID: overlay.ID, Published: false}))
	assertGated(t, remoteURL)
	require.NoError(t, registry.SetEntrySource(ctx, mcpregistryrepo.SetEntrySourceParams{ID: overlay.ID, Source: mcpregistry.SourceCode}))
	require.NoError(t, registry.SetRegistryEntryPublishedFixture(ctx, mcpregistryrepo.SetRegistryEntryPublishedFixtureParams{ID: overlay.ID, Published: true}))
	assertGated(t, remoteURL)

	origin, err = remotemcp.ResolveCatalogueOriginWithSlots(ctx, ti.conn, nil, &name, &version, remoteURL)
	require.NoError(t, err)
	require.Equal(t, remotemcp.CatalogueOrigin{
		Specifier: pgtype.Text{String: name, Valid: true},
		Version:   pgtype.Text{String: version, Valid: true},
	}, origin)
}

func TestBackfillCatalogueOrigins(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	projectID := *authCtx.ProjectID

	entries, err := catalogue.LoadFS(fstest.MapFS{
		"example.test/one/entry.json":             {Data: []byte(`{"published":true,"defaultVersion":"2.0.0"}`)},
		"example.test/one/versions/1.0.0.json":    {Data: []byte(`{"server":{"name":"example.test/one","description":"One","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/one"}]}}`)},
		"example.test/one/versions/2.0.0.json":    {Data: []byte(`{"server":{"name":"example.test/one","description":"One","version":"2.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/one/v2"}]}}`)},
		"example.test/twin-a/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0"}`)},
		"example.test/twin-a/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/twin-a","description":"A","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/twin"}]}}`)},
		"example.test/twin-b/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0"}`)},
		"example.test/twin-b/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/twin-b","description":"B","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/twin"}]}}`)},
		"example.test/steady/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.1.0"}`)},
		"example.test/steady/versions/1.0.0.json": {Data: []byte(`{"server":{"name":"example.test/steady","description":"S","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/steady"}]}}`)},
		"example.test/steady/versions/1.1.0.json": {Data: []byte(`{"server":{"name":"example.test/steady","description":"S","version":"1.1.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/steady"}]}}`)},
		"example.test/esc/entry.json":             {Data: []byte(`{"published":true,"defaultVersion":"1.0.0"}`)},
		"example.test/esc/versions/1.0.0.json":    {Data: []byte(`{"server":{"name":"example.test/esc","description":"E","version":"1.0.0","remotes":[{"type":"streamable-http","url":"https://mcp.example.test/esc/fm"}]}}`)},
	})
	require.NoError(t, err)

	q := repo.New(ti.conn)
	insertWith := func(url string, specifier, version pgtype.Text) uuid.UUID {
		t.Helper()
		id := uuid.New()
		_, err := q.CreateServer(ctx, repo.CreateServerParams{
			ID: id, ProjectID: projectID, Name: pgtype.Text{String: "", Valid: false}, Slug: pgtype.Text{String: id.String(), Valid: true},
			TransportType: "streamable-http", Url: url, RegistrySpecifier: specifier, RegistryVersion: version,
		})
		require.NoError(t, err)
		return id
	}
	insert := func(url string, origin pgtype.Text) uuid.UUID { return insertWith(url, origin, origin) }
	none := pgtype.Text{String: "", Valid: false}
	matched := insert("https://MCP.example.test/one/", none)
	movedURL := insert("https://mcp.example.test/one/v2", none)
	twin := insert("https://mcp.example.test/twin", none)
	steady := insert("https://mcp.example.test/steady", none)
	byURL := insert("https://mcp.elsewhere.test/mcp", none)
	escaped := insert("https://mcp.example.test/esc%2Ffm", none)
	recorded := insert("https://mcp.example.test/one", pgtype.Text{String: "kept", Valid: true})
	partial := insertWith("https://mcp.example.test/one", none, pgtype.Text{String: "9.9.9", Valid: true})

	var kept []remotemcp.RecordedOrigin
	keep := func(r remotemcp.RecordedOrigin) error {
		kept = append(kept, r)
		return nil
	}

	report, err := remotemcp.BackfillCatalogueOrigins(ctx, ti.conn, entries, false, keep)
	require.NoError(t, err)
	require.Equal(t, remotemcp.CatalogueOriginReport{Matched: 2, Unmatched: 2, Ambiguous: 2, Changed: 0, Recorded: 0}, report)
	require.Empty(t, kept)

	get := func(id uuid.UUID) repo.RemoteMcpServer {
		t.Helper()
		row, err := q.GetServerByID(ctx, repo.GetServerByIDParams{ID: id, ProjectID: projectID})
		require.NoError(t, err)
		return row
	}
	require.False(t, get(matched).RegistrySpecifier.Valid, "a dry run writes nothing")

	failed := errors.New("output closed")
	report, err = remotemcp.BackfillCatalogueOrigins(ctx, ti.conn, entries, true, func(remotemcp.RecordedOrigin) error { return failed })
	require.ErrorIs(t, err, failed, "a row that can't be kept stops the run")
	require.Equal(t, 1, report.Recorded)
	first := matched
	if !get(matched).RegistrySpecifier.Valid {
		first = movedURL
	}
	kept = append(kept, remotemcp.RecordedOrigin{ServerID: first, Specifier: get(first).RegistrySpecifier.String, Version: get(first).RegistryVersion.String})

	report, err = remotemcp.BackfillCatalogueOrigins(ctx, ti.conn, entries, true, keep)
	require.NoError(t, err)
	require.Equal(t, 1, report.Matched, "the stopped run's write is not repeated")
	require.ElementsMatch(t, []remotemcp.RecordedOrigin{
		{ServerID: matched, Specifier: "example.test/one", Version: "1.0.0"},
		{ServerID: movedURL, Specifier: "example.test/one", Version: "2.0.0"},
	}, kept)

	row := get(matched)
	require.Equal(t, "example.test/one", row.RegistrySpecifier.String)
	require.Equal(t, "1.0.0", row.RegistryVersion.String)
	row = get(movedURL)
	require.Equal(t, "example.test/one", row.RegistrySpecifier.String)
	require.Equal(t, "2.0.0", row.RegistryVersion.String, "the version whose remote matched is recorded")
	require.False(t, get(twin).RegistrySpecifier.Valid, "a URL two entries share is not guessed")
	require.False(t, get(steady).RegistrySpecifier.Valid, "a URL two versions share is not guessed")
	require.False(t, get(byURL).RegistrySpecifier.Valid)
	require.Equal(t, "kept", get(recorded).RegistrySpecifier.String, "a recorded origin is never overwritten")
	require.False(t, get(escaped).RegistrySpecifier.Valid, "an escaped slash is not a path delimiter")
	require.Equal(t, "9.9.9", get(partial).RegistryVersion.String, "a partly recorded origin is left alone")
	require.False(t, get(partial).RegistrySpecifier.Valid)

	report, err = remotemcp.BackfillCatalogueOrigins(ctx, ti.conn, entries, true, keep)
	require.NoError(t, err)
	require.Zero(t, report.Matched, "a later run finds nothing left to record")
}
