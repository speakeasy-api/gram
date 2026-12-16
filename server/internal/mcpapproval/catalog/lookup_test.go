package catalog

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

type lookupProjects struct {
	id  uuid.UUID
	err error
}

func (p *lookupProjects) GetProjectByID(_ context.Context, id uuid.UUID) (projectrepo.Project, error) {
	p.id = id
	return projectrepo.Project{OrganizationID: "trusted-org"}, p.err
}

type lookupOrganizations struct{ id string }

func (o *lookupOrganizations) GetOrganizationMetadata(_ context.Context, id string) (orgrepo.OrganizationMetadatum, error) {
	o.id = id
	return orgrepo.OrganizationMetadatum{Slug: "trusted-slug"}, nil
}

type lookupCatalog struct {
	org, slug string
	selected  catalogreader.CatalogSource
	reader    *lookupReader
	err       error
}

func (c *lookupCatalog) SelectedSource(_ context.Context, org, slug string) (catalogreader.CatalogSource, error) {
	c.org = org
	c.slug = slug
	return c.selected, c.err
}
func (c *lookupCatalog) EvidenceServers(_ context.Context, s catalogreader.CatalogSource) (catalogreader.ListServersResult, error) {
	if s.Registry.ID != c.selected.Registry.ID {
		panic("unselected source")
	}
	c.reader.calls = append(c.reader.calls, s.Registry.ID)
	return c.reader.result, c.reader.err
}

type lookupReader struct {
	calls  []uuid.UUID
	err    error
	result catalogreader.ListServersResult
}

func TestLookupSelectedSourceAndTrustedOrganization(t *testing.T) {
	t.Parallel()
	selected := catalogreader.NativeCatalogRegistryID
	reader := &lookupReader{}
	catalogs := &lookupCatalog{selected: catalogreader.CatalogSource{Registry: catalogreader.Registry{ID: selected}}, reader: reader}
	projects := &lookupProjects{}
	orgs := &lookupOrganizations{}
	source := &Source{logger: testenv.NewLogger(t), projects: projects, organizations: orgs, catalog: catalogs}
	projectID := uuid.New()
	match, err := source.Lookup(t.Context(), projectID, "https://example.com/mcp")
	require.NoError(t, err)
	require.Nil(t, match)
	require.Equal(t, projectID, projects.id)
	require.Equal(t, "trusted-org", orgs.id)
	require.Equal(t, "trusted-org", catalogs.org)
	require.Equal(t, "trusted-slug", catalogs.slug)
	require.Equal(t, []uuid.UUID{selected}, reader.calls)
	reader.err = errors.New("selected read failed")
	_, err = source.Lookup(t.Context(), projectID, "https://example.com/mcp")
	require.ErrorContains(t, err, "selected read failed")
	require.Len(t, reader.calls, 2)
	projects.err = errors.New("project unavailable")
	_, err = source.Lookup(t.Context(), projectID, "https://example.com/mcp")
	require.ErrorContains(t, err, "project unavailable")
	require.Len(t, reader.calls, 2)
}

func TestLookupMatchKeepsProvenance(t *testing.T) {
	t.Parallel()
	reader := &lookupReader{result: catalogreader.ListServersResult{Servers: []*types.ExternalMCPServerEntry{
		{RegistrySpecifier: "wrong", Remotes: []*types.ExternalMCPRemote{{URL: "https://example.com/other"}}},
		{RegistrySpecifier: "matched", Meta: nil, Remotes: []*types.ExternalMCPRemote{{URL: "https://example.com/mcp"}}},
	}}}
	catalogs := &lookupCatalog{selected: catalogreader.CatalogSource{Registry: catalogreader.Registry{ID: uuid.New()}, Name: "Selected display"}, reader: reader}
	source := &Source{logger: testenv.NewLogger(t), projects: &lookupProjects{}, organizations: &lookupOrganizations{}, catalog: catalogs}
	match, err := source.Lookup(t.Context(), uuid.New(), "https://example.com/mcp")
	require.NoError(t, err)
	require.NotNil(t, match)
	require.Equal(t, "matched", match.Specifier)
	require.Equal(t, "Selected display", match.Registry)
	require.Empty(t, match.Provenance.Status)
	catalogs.err = errors.New("selection unavailable")
	_, err = source.Lookup(t.Context(), uuid.New(), "https://example.com/mcp")
	require.ErrorContains(t, err, "selection unavailable")
	require.Len(t, reader.calls, 1)
	_, err = source.Lookup(t.Context(), uuid.Nil, "https://example.com/mcp")
	require.ErrorContains(t, err, "requires a research project")
	require.Len(t, reader.calls, 1)
}

func TestLookupPreservesNativeLifecycleIgnoringLatest(t *testing.T) {
	t.Parallel()
	for _, latest := range []bool{false, true} {
		t.Run(map[bool]string{false: "not latest", true: "latest"}[latest], func(t *testing.T) {
			t.Parallel()
			reader := &lookupReader{result: catalogreader.ListServersResult{Servers: []*types.ExternalMCPServerEntry{{
				RegistrySpecifier: "matched", Remotes: []*types.ExternalMCPRemote{{URL: "https://example.com/mcp"}},
				Meta: map[string]any{"io.modelcontextprotocol.registry/official": map[string]any{"status": "deprecated", "isLatest": latest}},
			}}}}
			catalogs := &lookupCatalog{selected: catalogreader.CatalogSource{Registry: catalogreader.Registry{ID: catalogreader.NativeCatalogRegistryID}, Name: "Speakeasy"}, reader: reader}
			source := &Source{logger: testenv.NewLogger(t), projects: &lookupProjects{}, organizations: &lookupOrganizations{}, catalog: catalogs}
			match, err := source.Lookup(t.Context(), uuid.New(), "https://example.com/mcp")
			require.NoError(t, err)
			require.NotNil(t, match)
			require.Equal(t, "matched", match.Specifier)
			require.Equal(t, "deprecated", match.Provenance.Status)
		})
	}
}
