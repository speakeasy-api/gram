// Package catalogreader serves the native Speakeasy MCP catalogue to the
// dashboard, the Platform MCP and approval reviews. It reads the in-process
// registry through NativeReader and admits the catalogue through its
// mcp_registries row, which an operator can disable.
package catalogreader

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader/repo"
)

var (
	errCatalogEmpty             = errors.New("catalog has no configured sources")
	ErrCatalogSourceNotFound    = errors.New("catalog source not found")
	ErrUnsupportedCatalogSource = errors.New("unsupported catalog source")
	ErrCatalogSourceDisabled    = errors.New("catalog source is not enabled")
)

// NativeCatalogRegistryID is a catalog namespace, never an individual entry UUID.
// Stored work and external_mcp_attachments reference it.
var NativeCatalogRegistryID = uuid.MustParse("7de663c2-4975-4a3d-a7d4-707866aaf1be")

const NativeCatalogRegistryURL = "https://registry.speakeasy.com"

// CatalogSource is the native catalogue's mcp_registries row. Request callers
// never provide a source URL.
type CatalogSource struct {
	Name     string
	Registry Registry
}

// Service is the single source boundary for dashboard, Platform MCP and
// approval catalogue reads. It admits only the native catalogue, and only while
// its row is enabled.
type Service struct {
	repo   catalogRepository
	native *NativeReader
}

type catalogRepository interface {
	GetMCPRegistryByID(context.Context, uuid.UUID) (repo.GetMCPRegistryByIDRow, error)
}

func New(db *pgxpool.Pool, native *NativeReader) *Service {
	return &Service{repo: repo.New(db), native: native}
}

// Native returns the reader that serves the native catalogue.
func (s *Service) Native() *NativeReader {
	return s.native
}

func zeroCatalogSource() CatalogSource {
	return CatalogSource{Name: "", Registry: Registry{ID: uuid.Nil, URL: ""}}
}

// List returns the native catalogue's published servers.
func (s *Service) List(ctx context.Context, search *string, registryID *uuid.UUID) ([]*types.ExternalMCPServerEntry, error) {
	source, err := s.authSource(ctx, registryID)
	if registryID == nil && errors.Is(err, errCatalogEmpty) {
		return []*types.ExternalMCPServerEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	result, err := s.native.ListServers(ctx, source.Registry, ListServersParams{Search: search})
	if err != nil {
		return nil, fmt.Errorf("list native catalog: %w", err)
	}
	// Discovery orders by the stored name; the dashboard and its result cap
	// follow the projected specifier.
	sort.SliceStable(result.Servers, func(i, j int) bool {
		return result.Servers[i].RegistrySpecifier < result.Servers[j].RegistrySpecifier
	})
	return result.Servers, nil
}

// Source resolves the native catalogue by its database ID for the
// authenticated organization.
func (s *Service) Source(ctx context.Context, registryID uuid.UUID) (CatalogSource, error) {
	return s.authSource(ctx, &registryID)
}

// Selected resolves the native catalogue for the authenticated organization.
func (s *Service) Selected(ctx context.Context) (CatalogSource, error) {
	return s.authSource(ctx, nil)
}

// DashboardDetails re-reads one published server for the dashboard. Catalogue
// discovery is not readiness evidence and cached list data is never used to
// materialize a registration.
func (s *Service) DashboardDetails(ctx context.Context, registryID uuid.UUID, serverName string) (*DashboardServerDetails, error) {
	if _, err := s.Source(ctx, registryID); err != nil {
		return nil, err
	}
	details, err := s.native.DashboardDetails(ctx, serverName)
	if err != nil {
		return nil, err
	}
	return details, nil
}

// EvidenceServers lists the retained records an approval review may match
// against, never public discovery.
func (s *Service) EvidenceServers(ctx context.Context, source CatalogSource) (ListServersResult, error) {
	return s.native.ListEvidenceServers(ctx, source.Registry)
}

// authSource reads the organization from the auth context. Background and agent
// callers pass it explicitly to SelectedSource instead.
func (s *Service) authSource(ctx context.Context, registryID *uuid.UUID) (CatalogSource, error) {
	var orgID, slug string
	if auth, ok := contextvalues.GetAuthContext(ctx); ok && auth != nil {
		orgID, slug = auth.ActiveOrganizationID, auth.OrganizationSlug
	}
	source, err := s.SelectedSource(ctx, orgID, slug)
	if err != nil {
		return zeroCatalogSource(), err
	}
	if registryID != nil && source.Registry.ID != *registryID {
		return zeroCatalogSource(), ErrCatalogSourceNotFound
	}
	return source, nil
}

// SelectedSource selects the native catalogue. Rows other than the native
// catalogue's are never read. A missing or disabled native catalogue never
// falls back to another source.
func (s *Service) SelectedSource(ctx context.Context, organizationID, organizationSlug string) (CatalogSource, error) {
	if s == nil || s.repo == nil || s.native == nil {
		return zeroCatalogSource(), ErrCatalogSourceNotFound
	}
	row, err := s.repo.GetMCPRegistryByID(ctx, NativeCatalogRegistryID)
	if errors.Is(err, pgx.ErrNoRows) {
		return zeroCatalogSource(), fmt.Errorf("%w: %w", ErrCatalogSourceNotFound, errCatalogEmpty)
	}
	if err != nil {
		return zeroCatalogSource(), fmt.Errorf("get native catalog source: %w", err)
	}
	if !enabled(row) {
		return zeroCatalogSource(), ErrCatalogSourceNotFound
	}
	return catalogSourceFromRow(row), nil
}

// IdentitySource resolves persisted or accepted work. Any identity other than
// the native catalogue is unsupported, whatever state its row is in.
func (s *Service) IdentitySource(ctx context.Context, id uuid.UUID) (CatalogSource, error) {
	if s == nil || s.repo == nil || s.native == nil {
		return zeroCatalogSource(), ErrCatalogSourceNotFound
	}
	row, err := s.repo.GetMCPRegistryByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return zeroCatalogSource(), ErrCatalogSourceNotFound
	}
	if err != nil {
		return zeroCatalogSource(), fmt.Errorf("get catalog identity: %w", err)
	}
	if row.ID != NativeCatalogRegistryID {
		return zeroCatalogSource(), ErrUnsupportedCatalogSource
	}
	if !enabled(row) {
		return zeroCatalogSource(), ErrCatalogSourceDisabled
	}
	return catalogSourceFromRow(row), nil
}

// enabled is the operator's switch for turning the native catalogue off.
func enabled(row repo.GetMCPRegistryByIDRow) bool {
	return row.Enabled.Valid && row.Enabled.Bool
}

func catalogSourceFromRow(row repo.GetMCPRegistryByIDRow) CatalogSource {
	return CatalogSource{Name: row.Name, Registry: Registry{ID: row.ID, URL: row.Url}}
}

// EnsureNativeCatalogSource retains a stable namespace using existing metadata.
// It never changes legacy catalog rows or overwrites an operator-disabled native source.
func EnsureNativeCatalogSource(ctx context.Context, db *pgxpool.Pool) error {
	queries := repo.New(db)
	err := queries.EnsureNativeCatalogRegistry(ctx, repo.EnsureNativeCatalogRegistryParams{ID: NativeCatalogRegistryID, Url: NativeCatalogRegistryURL})
	if err != nil {
		return fmt.Errorf("ensure native catalog namespace: %w", err)
	}
	valid, err := queries.NativeCatalogRegistryMatches(ctx, repo.NativeCatalogRegistryMatchesParams{ID: NativeCatalogRegistryID, Url: NativeCatalogRegistryURL})
	if err != nil {
		return fmt.Errorf("verify native catalog namespace: %w", err)
	}
	if !valid {
		return fmt.Errorf("native catalog namespace conflicts with existing source")
	}
	return nil
}
