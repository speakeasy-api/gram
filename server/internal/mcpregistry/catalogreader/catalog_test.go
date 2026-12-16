package catalogreader

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader/repo"
)

type routingRepo struct{ rows []repo.GetMCPRegistryByIDRow }

func (r routingRepo) GetMCPRegistryByID(_ context.Context, id uuid.UUID) (repo.GetMCPRegistryByIDRow, error) {
	for _, row := range r.rows {
		if row.ID == id {
			return row, nil
		}
	}
	return repo.GetMCPRegistryByIDRow{}, pgx.ErrNoRows
}

func nativeRow(enabled bool) repo.GetMCPRegistryByIDRow {
	return repo.GetMCPRegistryByIDRow{ID: NativeCatalogRegistryID, Name: "Speakeasy", Url: NativeCatalogRegistryURL, Enabled: pgtype.Bool{Bool: enabled, Valid: true}}
}

func legacyRow() repo.GetMCPRegistryByIDRow {
	return repo.GetMCPRegistryByIDRow{ID: uuid.New(), Name: "Legacy", Url: "https://api.pulsemcp.com", Enabled: pgtype.Bool{Bool: true, Valid: true}}
}

func TestCatalogSelectsOnlyTheNativeSource(t *testing.T) {
	t.Parallel()
	legacy := legacyRow()
	s := New(nil, &NativeReader{})
	s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{legacy, nativeRow(true)}}
	source, err := s.SelectedSource(t.Context(), "org-id", "org-slug")
	require.NoError(t, err)
	require.Equal(t, NativeCatalogRegistryID, source.Registry.ID)
	require.Equal(t, "Speakeasy", source.Name)
	_, err = s.IdentitySource(t.Context(), NativeCatalogRegistryID)
	require.NoError(t, err)
	_, err = s.IdentitySource(t.Context(), legacy.ID)
	require.ErrorIs(t, err, ErrUnsupportedCatalogSource)

	s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{legacy}}
	_, err = s.SelectedSource(t.Context(), "org-id", "org-slug")
	require.ErrorIs(t, err, ErrCatalogSourceNotFound, "legacy rows never stand in for the native catalogue")
}

func TestCatalogDisabledNativeSource(t *testing.T) {
	t.Parallel()
	for _, row := range []repo.GetMCPRegistryByIDRow{nativeRow(false), {ID: NativeCatalogRegistryID, Url: NativeCatalogRegistryURL}} {
		s := New(nil, &NativeReader{})
		s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{row}}
		_, err := s.SelectedSource(t.Context(), "org-id", "org-slug")
		require.ErrorIs(t, err, ErrCatalogSourceNotFound)
		_, err = s.IdentitySource(t.Context(), NativeCatalogRegistryID)
		require.ErrorIs(t, err, ErrCatalogSourceDisabled)
	}
}

func TestCatalogListsEmptyWithoutNativeSource(t *testing.T) {
	t.Parallel()
	s := New(nil, &NativeReader{})
	s.repo = routingRepo{}
	servers, err := s.List(t.Context(), nil, nil)
	require.NoError(t, err)
	require.Empty(t, servers)
	id := NativeCatalogRegistryID
	_, err = s.List(t.Context(), nil, &id)
	require.ErrorIs(t, err, ErrCatalogSourceNotFound)
}

func TestCatalogRequiresAReader(t *testing.T) {
	t.Parallel()
	s := New(nil, nil)
	s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{nativeRow(true)}}
	_, err := s.SelectedSource(t.Context(), "org-id", "org-slug")
	require.ErrorIs(t, err, ErrCatalogSourceNotFound)
	_, err = s.IdentitySource(t.Context(), NativeCatalogRegistryID)
	require.ErrorIs(t, err, ErrCatalogSourceNotFound)
}

func TestCatalogRejectsAnotherRegistryID(t *testing.T) {
	t.Parallel()
	s := New(nil, &NativeReader{})
	s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{nativeRow(true)}}
	_, err := s.Source(t.Context(), uuid.New())
	require.ErrorIs(t, err, ErrCatalogSourceNotFound)
	_, err = s.DashboardDetails(t.Context(), uuid.New(), "io.example/native")
	require.ErrorIs(t, err, ErrCatalogSourceNotFound)
}

func TestDashboardDetailsRetainEveryRemote(t *testing.T) {
	t.Parallel()
	result, err := decodeDashboardDetails([]byte(`{"server":{"name":"example/server","version":"1","description":"full","title":"Full title","icons":[{"src":"https://example.test/icon.png"}],"remotes":[{"type":"sse","url":"https://example.test/sse"},{"type":"streamable-http","url":"https://example.test/mcp","headers":[{"name":"X-Token","description":"token","isRequired":true}]}]},"_meta":{"com.pulsemcp/server-version":{"remotes[1]":{"tools":[{"name":"search","description":"find","inputSchema":{"type":"object"}}]}}}}`))
	require.NoError(t, err)
	require.Len(t, result.Remotes, 2)
	require.Len(t, result.Remotes[1].Headers, 1)
	require.Equal(t, "Full title", *result.Title)
	require.Equal(t, "https://example.test/icon.png", *result.IconURL)
	require.Contains(t, result.Meta, "com.pulsemcp/server-version")
}

func TestCatalogSelectedFailureNeverFallsBack(t *testing.T) {
	t.Parallel()
	source := &nativeTestSource{err: errors.New("selected source failed")}
	s := New(nil, NewNativeReader(source))
	s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{legacyRow(), nativeRow(true)}}
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org-id", OrganizationSlug: "org-slug"})
	_, err := s.List(ctx, nil, nil)
	require.ErrorContains(t, err, "selected source failed")
	require.Len(t, source.options, 1)
	require.Equal(t, []mcpregistry.DiscoveryOptions{{Limit: 100}}, source.options)
}

type failingIdentityRepo struct{ err error }

func (r failingIdentityRepo) GetMCPRegistryByID(context.Context, uuid.UUID) (repo.GetMCPRegistryByIDRow, error) {
	return repo.GetMCPRegistryByIDRow{}, r.err
}

func TestCatalogIdentityLookupErrors(t *testing.T) {
	t.Parallel()
	transient := errors.New("database unavailable")
	for _, tc := range []struct {
		name        string
		cause, want error
	}{
		{"missing", pgx.ErrNoRows, ErrCatalogSourceNotFound},
		{"transient", transient, transient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := New(nil, &NativeReader{})
			s.repo = failingIdentityRepo{err: tc.cause}
			_, err := s.IdentitySource(t.Context(), NativeCatalogRegistryID)
			require.ErrorIs(t, err, tc.want)
			require.NotErrorIs(t, err, ErrUnsupportedCatalogSource)
		})
	}
}

func TestCatalogListSortsByProjectedSpecifier(t *testing.T) {
	t.Parallel()
	page := mcpregistry.DiscoveryPage{Records: []json.RawMessage{
		json.RawMessage(`{"server":{"name":"io.example/z","description":"z","version":"1"}}`),
		json.RawMessage(`{"server":{"name":"io.example/m","description":"m","version":"1"}}`),
	}}
	s := New(nil, NewNativeReader(&nativeTestSource{pages: []mcpregistry.DiscoveryPage{page}}))
	s.repo = routingRepo{rows: []repo.GetMCPRegistryByIDRow{nativeRow(true)}}
	servers, err := s.List(t.Context(), nil, nil)
	require.NoError(t, err)
	require.Len(t, servers, 2)
	require.Equal(t, "io.example/m", servers[0].RegistrySpecifier)
	require.Equal(t, "io.example/z", servers[1].RegistrySpecifier)
}
