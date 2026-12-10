package remotemcp_test

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	moveEntry = "example.test/move"
	twinEntry = "example.test/twin"
	sharedURL = "https://mcp.example.test/shared"
)

// moveCatalogue is one entry with several versions: 2.0.0 only moves the
// URL, 3.0.0 also changes how installs sign in, 4.0.0 has a templated URL,
// 5.0.0 keeps 2.0.0's URL beside a new one, 6.0.0 has two new remotes, and
// 7.0.0 adds a header. 8.0.0 lists one URL twice and 9.0.0 lists it once.
// Another entry shares 1.0.0's second URL.
func moveCatalogue(t *testing.T) []catalogue.Entry {
	t.Helper()
	remote := func(url string) string { return `{"type":"streamable-http","url":"` + url + `"}` }
	version := func(name, v, dcr string, remotes ...string) []byte {
		list := ""
		for i, r := range remotes {
			if i > 0 {
				list += ","
			}
			list += r
		}
		return []byte(`{"server":{"name":"` + name + `","description":"Move","version":"` + v + `","remotes":[` + list + `]},"_meta":{"com.speakeasy.ai/catalog":{"supportsDcr":` + dcr + `}}}`)
	}
	entries, err := catalogue.LoadFS(fstest.MapFS{
		moveEntry + "/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"2.0.0"}`)},
		moveEntry + "/versions/1.0.0.json": {Data: version(moveEntry, "1.0.0", "true", remote("https://mcp.example.test/move/v1"), remote(sharedURL))},
		moveEntry + "/versions/2.0.0.json": {Data: version(moveEntry, "2.0.0", "true", remote("https://mcp.example.test/move/v2"))},
		moveEntry + "/versions/3.0.0.json": {Data: version(moveEntry, "3.0.0", "false", remote("https://mcp.example.test/move/v3"))},
		moveEntry + "/versions/4.0.0.json": {Data: version(moveEntry, "4.0.0", "true", remote("https://{tenant}.example.test/move"))},
		moveEntry + "/versions/5.0.0.json": {Data: version(moveEntry, "5.0.0", "true", remote("https://mcp.example.test/move/v5"), remote("https://mcp.example.test/move/v2"))},
		moveEntry + "/versions/6.0.0.json": {Data: version(moveEntry, "6.0.0", "true", remote("https://mcp.example.test/move/v6a"), remote("https://mcp.example.test/move/v6b"))},
		moveEntry + "/versions/7.0.0.json": {Data: version(moveEntry, "7.0.0", "true", `{"type":"streamable-http","url":"https://mcp.example.test/move/v7","headers":[{"name":"X-Tenant","isRequired":true}]}`)},
		moveEntry + "/versions/8.0.0.json": {Data: version(moveEntry, "8.0.0", "true", remote("https://mcp.example.test/move/v8"), remote("https://mcp.example.test/move/v8"))},
		moveEntry + "/versions/9.0.0.json": {Data: version(moveEntry, "9.0.0", "true", remote("https://mcp.example.test/move/v8"))},
		twinEntry + "/entry.json":          {Data: []byte(`{"published":true,"defaultVersion":"1.0.0"}`)},
		twinEntry + "/versions/1.0.0.json": {Data: version(twinEntry, "1.0.0", "true", remote(sharedURL))},
	})
	require.NoError(t, err)
	return entries
}

type moveFixture struct {
	ti             *testInstance
	q              *repo.Queries
	organizationID string
	projectID      uuid.UUID
}

func newMoveFixture(t *testing.T) (context.Context, *moveFixture) {
	t.Helper()
	ctx, ti := newTestService(t)
	ti.service.SetCatalogue(moveCatalogue(t))
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	return ctx, &moveFixture{ti: ti, q: repo.New(ti.conn), organizationID: authCtx.ActiveOrganizationID, projectID: *authCtx.ProjectID}
}

func (f *moveFixture) insert(t *testing.T, ctx context.Context, url, version string) uuid.UUID {
	t.Helper()
	return f.insertWith(t, ctx, "streamable-http", url, version)
}

func (f *moveFixture) insertWith(t *testing.T, ctx context.Context, transport, url, version string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	origin := pgtype.Text{String: "", Valid: false}
	recorded := pgtype.Text{String: "", Valid: false}
	if version != "" {
		origin = pgtype.Text{String: moveEntry, Valid: true}
		recorded = pgtype.Text{String: version, Valid: true}
	}
	_, err := f.q.CreateServer(ctx, repo.CreateServerParams{
		ID: id, ProjectID: f.projectID, Name: pgtype.Text{String: "", Valid: false}, Slug: pgtype.Text{String: id.String(), Valid: true},
		TransportType: transport, Url: url, RegistrySpecifier: origin, RegistryVersion: recorded,
	})
	require.NoError(t, err)
	return id
}

func (f *moveFixture) get(t *testing.T, ctx context.Context, id uuid.UUID) repo.RemoteMcpServer {
	t.Helper()
	row, err := f.q.GetServerByID(ctx, repo.GetServerByIDParams{ID: id, ProjectID: f.projectID})
	require.NoError(t, err)
	return row
}

// apply runs a move the way a staff write does: in its own transaction and
// with no customer session on the context.
func (f *moveFixture) apply(t *testing.T, plan remotemcp.VersionMovePlan, organizationID string, ids ...uuid.UUID) (*remotemcp.VersionMove, error) {
	t.Helper()
	ctx := t.Context()
	tx := testenv.BeginTx(t, ctx, f.ti.conn)
	move, err := f.ti.service.ApplyVersionMoveTx(ctx, tx, plan, remotemcp.VersionMoveTarget{
		OrganizationID: organizationID, ProjectID: f.projectID, ServerIDs: ids,
		Actor: urn.NewPrincipal(urn.PrincipalTypeUser, "staff-subject"), ActorDisplayName: nil,
	})
	if err != nil {
		// Release the refused move's locks before the next attempt.
		require.NoError(t, tx.Rollback(ctx))
		return nil, err //nolint:wrapcheck // the test inspects the service error
	}
	require.NoError(t, tx.Commit(ctx))
	return move, nil
}

func TestVersionMoveMovesNamedServers(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	recorded := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")
	unrecorded := f.insert(t, ctx, "https://MCP.example.test/move/v1/", "")
	untouched := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")

	plan, err := f.ti.service.PrepareVersionMove(ctx, moveEntry, "1.0.0", "2.0.0")
	require.NoError(t, err)
	move, err := f.apply(t, plan, f.organizationID, recorded, unrecorded)
	require.NoError(t, err)
	require.Len(t, move.Servers, 2)
	require.Equal(t, remotemcp.MovedServer{
		ServerID: recorded, Moved: true,
		BeforeURL: "https://mcp.example.test/move/v1", AfterURL: "https://mcp.example.test/move/v2",
		BeforeVersion: "1.0.0", AfterVersion: "2.0.0",
	}, move.Servers[0])
	require.Empty(t, move.Servers[1].BeforeVersion, "the unrecorded server matched by URL")

	for _, id := range []uuid.UUID{recorded, unrecorded} {
		row := f.get(t, ctx, id)
		require.Equal(t, "https://mcp.example.test/move/v2", row.Url)
		require.Equal(t, moveEntry, row.RegistrySpecifier.String)
		require.Equal(t, "2.0.0", row.RegistryVersion.String)
	}
	require.Equal(t, "https://mcp.example.test/move/v1", f.get(t, ctx, untouched).Url, "only named servers move")

	again, err := f.apply(t, plan, f.organizationID, recorded, unrecorded)
	require.NoError(t, err, "a repeated move is safe")
	for _, server := range again.Servers {
		require.False(t, server.Moved)
		require.Equal(t, "2.0.0", server.AfterVersion)
	}
}

func TestVersionMoveRefusesServersNotOnTheVersion(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	onVersion := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")
	elsewhere := f.insert(t, ctx, "https://mcp.elsewhere.test/mcp", "")
	changedURL := f.insert(t, ctx, "https://mcp.example.test/custom", "1.0.0")

	plan, err := f.ti.service.PrepareVersionMove(ctx, moveEntry, "1.0.0", "2.0.0")
	require.NoError(t, err)
	for _, other := range []uuid.UUID{elsewhere, changedURL} {
		_, err = f.apply(t, plan, f.organizationID, onVersion, other)
		require.ErrorIs(t, err, remotemcp.ErrNotOnVersion)
	}
	require.Equal(t, "https://mcp.example.test/move/v1", f.get(t, ctx, onVersion).Url, "a refused move changes nothing")

	_, err = f.apply(t, plan, "another-organization", onVersion)
	require.ErrorIs(t, err, remotemcp.ErrProjectNotInOrganization)

	shared := f.insert(t, ctx, sharedURL, "")
	_, err = f.apply(t, plan, f.organizationID, shared)
	require.ErrorIs(t, err, remotemcp.ErrNotOnVersion, "an unrecorded URL another entry lists is not guessed")
	recordedShared := f.insert(t, ctx, sharedURL, "1.0.0")
	_, err = f.apply(t, plan, f.organizationID, recordedShared)
	require.NoError(t, err, "a recorded install on a shared URL moves")
}

func TestVersionMoveChoosesTheEndpoint(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	prepare := func(from, to string) remotemcp.VersionMovePlan {
		t.Helper()
		plan, err := f.ti.service.PrepareVersionMove(ctx, moveEntry, from, to)
		require.NoError(t, err)
		return plan
	}

	kept := f.insert(t, ctx, "https://mcp.example.test/move/v2", "2.0.0")
	_, err := f.apply(t, prepare("2.0.0", "5.0.0"), f.organizationID, kept)
	require.NoError(t, err)
	require.Equal(t, "https://mcp.example.test/move/v2", f.get(t, ctx, kept).Url, "a URL the target still lists is kept")
	require.Equal(t, "5.0.0", f.get(t, ctx, kept).RegistryVersion.String)

	for _, tc := range []struct {
		name, transport, to, want string
	}{
		{"several remotes", "streamable-http", "6.0.0", "several streamable-http remotes"},
		{"header change", "streamable-http", "7.0.0", "headers change"},
		{"transport mismatch", "sse", "2.0.0", "only for another transport"},
	} {
		server := f.insertWith(t, ctx, tc.transport, "https://mcp.example.test/move/v1", "1.0.0")
		_, err := f.apply(t, prepare("1.0.0", tc.to), f.organizationID, server)
		require.ErrorContains(t, err, tc.want, tc.name)
		require.Equal(t, "https://mcp.example.test/move/v1", f.get(t, ctx, server).Url, tc.name)
	}

	// A URL listed twice for the same transport is ambiguous on either side.
	for _, tc := range []struct{ name, from, to string }{
		{"duplicate source", "8.0.0", "2.0.0"},
		{"duplicate target", "9.0.0", "8.0.0"},
	} {
		server := f.insert(t, ctx, "https://mcp.example.test/move/v8", tc.from)
		_, err := f.apply(t, prepare(tc.from, tc.to), f.organizationID, server)
		require.ErrorContains(t, err, "more than once", tc.name)
	}
}

func TestPrepareVersionMoveRefusesUnsafeMoves(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	for _, tc := range []struct{ name, from, to, want string }{
		{"same version", "1.0.0", "1.0.0", "the same"},
		{"unknown version", "1.0.0", "99.0.0", "no example.test/move version 99.0.0"},
		{"sign-in change", "1.0.0", "3.0.0", "supportsDcr"},
		{"templated URL", "1.0.0", "4.0.0", "templated URL"},
	} {
		_, err := f.ti.service.PrepareVersionMove(ctx, moveEntry, tc.from, tc.to)
		require.ErrorContains(t, err, tc.want, tc.name)
	}
}

func TestListVersionInstalls(t *testing.T) {
	t.Parallel()
	ctx, f := newMoveFixture(t)
	recorded := f.insert(t, ctx, "https://mcp.example.test/move/v1", "1.0.0")
	unrecorded := f.insert(t, ctx, "https://mcp.example.test/move/v1", "")
	f.insert(t, ctx, "https://mcp.example.test/custom", "1.0.0")
	f.insert(t, ctx, "https://mcp.example.test/move/v2", "2.0.0")

	f.insert(t, ctx, sharedURL, "")
	headed := f.insertWith(t, ctx, "sse", "https://mcp.example.test/move/v1/", "")

	query := remotemcp.VersionInstallQuery{Entry: moveEntry, Version: "1.0.0", ToVersion: "2.0.0", After: uuid.Nil, Limit: 10}
	installs, more, err := f.ti.service.ListVersionInstalls(ctx, query)
	require.NoError(t, err)
	require.False(t, more)
	byID := map[uuid.UUID]remotemcp.VersionInstall{}
	for _, install := range installs {
		byID[install.ServerID] = install
	}
	require.Len(t, byID, 3, "a recorded server off the version's URLs and a shared unrecorded URL are left out")
	require.True(t, byID[recorded].Recorded)
	require.False(t, byID[unrecorded].Recorded)
	require.Equal(t, f.organizationID, byID[recorded].OrganizationID)
	require.Equal(t, "streamable-http", byID[recorded].RemoteType)
	require.Equal(t, "https://mcp.example.test/move/v1", byID[recorded].URL)
	require.Equal(t, "https://mcp.example.test/move/v2", byID[recorded].TargetURL, "the preview uses the move's rule")
	require.Empty(t, byID[headed].TargetURL)
	require.Contains(t, byID[headed].Refusal, "only for another transport")

	query.ToVersion = "3.0.0"
	_, _, err = f.ti.service.ListVersionInstalls(ctx, query)
	require.ErrorContains(t, err, "supportsDcr")

	query.ToVersion = ""
	query.Limit = 1
	var paged []uuid.UUID
	for {
		page, more, err := f.ti.service.ListVersionInstalls(ctx, query)
		require.NoError(t, err)
		require.Len(t, page, 1)
		paged = append(paged, page[0].ServerID)
		if !more {
			break
		}
		query.After = page[0].ServerID
	}
	require.ElementsMatch(t, []uuid.UUID{recorded, unrecorded, headed}, paged, "paging reaches every match")
}
