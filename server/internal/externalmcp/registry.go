package externalmcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	externalmcptypes "github.com/speakeasy-api/gram/server/internal/externalmcp/repo/types"
)

// RegistryReader is the narrow, normalized registry contract consumed by both
// dashboard and Platform MCP catalogue projections.
type RegistryReader interface {
	ListServers(ctx context.Context, registry Registry, params ListServersParams) (ListServersResult, error)
	GetServerDetails(ctx context.Context, registry Registry, serverName string, allowedRemoteURLs []string) (*ServerDetails, error)
}

// Registry represents an MCP registry endpoint.
type Registry struct {
	ID  uuid.UUID
	URL string
}

// ListServersParams contains optional parameters for listing servers.
type ListServersParams struct {
	Search *string
}

// readBoundedBodyWithLimit reads a response body up to limit bytes, reporting
// an oversized body as a size error rather than a decode failure on truncated
// JSON.
func readBoundedBodyWithLimit(body io.Reader, limit int64) ([]byte, error) {
	// Read one byte past the cap so an oversized body is detected as such.
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response body exceeded the %d-byte limit", limit)
	}
	return data, nil
}

// ListServersResult is the result of a ListServers call.
type ListServersResult struct {
	Servers []*types.ExternalMCPServerEntry
}

type serverEntry struct {
	Server serverJSON        `json:"server"`
	Meta   catalogServerMeta `json:"_meta"`
}

type catalogServerMeta struct {
	// Raw preserves opaque metadata; only the typed fields inform capabilities.
	Raw map[string]any `json:"-"`
	// Catalog contains only staff-curated public capabilities.
	Catalog *catalogCapabilities `json:"com.speakeasy.ai/catalog,omitempty"`

	Version serverMetaVersion `json:"io.modelcontextprotocol.registry/official"`
}

func (m *catalogServerMeta) UnmarshalJSON(data []byte) error {
	type typedMeta catalogServerMeta
	var decoded typedMeta
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("decode catalog metadata: %w", err)
	}
	if err := json.Unmarshal(data, &decoded.Raw); err != nil {
		return fmt.Errorf("decode raw catalog metadata: %w", err)
	}
	*m = catalogServerMeta(decoded)
	return nil
}

type serverMetaVersion struct {
	Status string `json:"status,omitempty"`
}

type serverJSON struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Version     string  `json:"version"`
	Title       *string `json:"title"`
	WebsiteURL  *string `json:"websiteUrl"`
	Icons       []struct {
		Src string `json:"src"`
	} `json:"icons"`
	Remotes    []serverRemoteJSON    `json:"remotes"`
	Repository *serverRepositoryJSON `json:"repository"`
	Packages   []serverPackageJSON   `json:"packages"`
}

type serverRepositoryJSON struct {
	URL       string `json:"url"`
	Source    string `json:"source"`
	Subfolder string `json:"subfolder"`
}

type serverPackageJSON struct {
	RegistryType    string `json:"registryType"`
	RegistryBaseURL string `json:"registryBaseUrl"`
	Identifier      string `json:"identifier"`
	Version         string `json:"version"`
	RuntimeHint     string `json:"runtimeHint"`
	FileSHA256      string `json:"fileSha256"`
	Transport       struct {
		Type string `json:"type"`
	} `json:"transport"`
	EnvironmentVariables []serverPackageEnvironmentVariableJSON `json:"environmentVariables"`
}

type serverPackageEnvironmentVariableJSON struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	IsSecret    bool   `json:"isSecret"`
	IsRequired  bool   `json:"isRequired"`
}

type serverRemoteJSON struct {
	URL       string                    `json:"url"`
	Type      string                    `json:"type"`
	Headers   []RemoteHeader            `json:"headers"`
	Variables map[string]RemoteVariable `json:"variables"`
}

// toExternalMCPRepository maps the registry's repository declaration, nil in
// and nil out: a registry that links no repository is the common case, and it
// must surface as absent rather than as an empty link.
func toExternalMCPRepository(repository *serverRepositoryJSON) *types.ExternalMCPRepository {
	if repository == nil || repository.URL == "" {
		return nil
	}

	return &types.ExternalMCPRepository{
		URL:       repository.URL,
		Source:    conv.PtrEmpty(repository.Source),
		Subfolder: conv.PtrEmpty(repository.Subfolder),
	}
}

// toExternalMCPPackages maps the registry's published packages, dropping
// entries too incomplete to identify an artifact.
func toExternalMCPPackages(packages []serverPackageJSON) []*types.ExternalMCPPackage {
	var out []*types.ExternalMCPPackage
	for _, entry := range packages {
		if entry.RegistryType == "" || entry.Identifier == "" || entry.Version == "" {
			continue
		}
		var variables []*types.ExternalMCPPackageEnvironmentVariable
		for _, variable := range entry.EnvironmentVariables {
			if variable.Name == "" {
				continue
			}
			variables = append(variables, &types.ExternalMCPPackageEnvironmentVariable{
				Name:        variable.Name,
				Description: conv.PtrEmpty(variable.Description),
				IsSecret:    variable.IsSecret,
				IsRequired:  variable.IsRequired,
			})
		}
		out = append(out, &types.ExternalMCPPackage{
			RegistryType:         entry.RegistryType,
			RegistryBaseURL:      conv.PtrEmpty(entry.RegistryBaseURL),
			Identifier:           entry.Identifier,
			Version:              entry.Version,
			RuntimeHint:          conv.PtrEmpty(entry.RuntimeHint),
			TransportType:        conv.PtrEmpty(entry.Transport.Type),
			EnvironmentVariables: variables,
			FileSha256:           conv.PtrEmpty(entry.FileSHA256),
		})
	}

	return out
}

// RemoteHeader represents a header requirement from the registry.
type RemoteHeader struct {
	Name        string  `json:"name"`
	IsSecret    bool    `json:"isSecret"`
	IsRequired  bool    `json:"isRequired"`
	Description *string `json:"description,omitempty"`
	Placeholder *string `json:"placeholder,omitempty"`
}

// RemoteVariable represents a URL template variable from the registry.
type RemoteVariable struct {
	Description *string  `json:"description,omitempty"`
	IsSecret    bool     `json:"isSecret"`
	IsRequired  bool     `json:"isRequired"`
	Default     *string  `json:"default,omitempty"`
	Choices     []string `json:"choices,omitempty"`
}

type catalogCapabilities struct {
	// SupportsDCR records a positive automatic OAuth capability hint.
	SupportsDCR *bool `json:"supportsDcr,omitempty"`
	// SupportsCIMD records compatible public-client metadata support.
	SupportsCIMD bool `json:"supportsCimd,omitempty"`
	// AuthSetup records complete evidence for manual setup or explicit no-auth selection.
	AuthSetup string `json:"authSetup,omitempty"`
}

func projectCatalogAuth(catalog *catalogCapabilities) (bool, bool, string) {
	dcr, cimd := false, false
	setup := "unknown"
	if catalog != nil {
		if catalog.SupportsDCR != nil {
			dcr = *catalog.SupportsDCR
		}
		cimd = catalog.SupportsCIMD
		// dcr and cimd come only from their support flags below, so the setup
		// classification never contradicts the advertised capabilities.
		if catalog.AuthSetup == "none" || catalog.AuthSetup == "manual" {
			setup = catalog.AuthSetup
		}
	}
	if dcr {
		setup = "dcr"
	} else if cimd {
		setup = "cimd"
	}
	return dcr, cimd, setup
}

// serverDetailsEntry represents the response from the server details endpoint
type serverDetailsEntry struct {
	Server serverDetailsJSON `json:"server"`
	Meta   catalogServerMeta `json:"_meta"`
}

type serverDetailsJSON struct {
	Name        string             `json:"name"`
	Title       *string            `json:"title"`
	Description string             `json:"description"`
	Version     string             `json:"version"`
	Remotes     []serverRemoteJSON `json:"remotes"`
}

// toCacheSafeAny round-trips v through JSON so the resulting value is built
// from plain Go types (map[string]any, []any, primitives). This is required
// because the cache serializes with msgpack: concrete struct types stored in
// an `any` field lose their type on decode, and raw []byte-like values
// (json.RawMessage) come back as []byte which JSON-encodes as base64. Plain
// maps/slices round-trip through msgpack cleanly and re-marshal to identical
// JSON on both cache-miss and cache-hit paths.
func toCacheSafeAny(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal: %w", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("unmarshal: %w", err)
	}
	return out, nil
}

// filterServers applies a case-insensitive substring match over the server
// specifier, title, and description. Search runs in memory because the catalog
// is small enough to hold in full.
func filterServers(servers []*types.ExternalMCPServerEntry, search string) []*types.ExternalMCPServerEntry {
	if search == "" {
		return servers
	}

	needle := strings.ToLower(search)
	filtered := make([]*types.ExternalMCPServerEntry, 0, len(servers))
	for _, server := range servers {
		title := ""
		if server.Title != nil {
			title = *server.Title
		}
		if strings.Contains(strings.ToLower(server.RegistrySpecifier), needle) ||
			strings.Contains(strings.ToLower(title), needle) ||
			strings.Contains(strings.ToLower(server.Description), needle) {
			filtered = append(filtered, server)
		}
	}
	return filtered
}

func projectListServer(registryUUID uuid.UUID, s serverEntry) (*types.ExternalMCPServerEntry, error) {
	registryID := registryUUID.String()
	var iconURL *string
	if len(s.Server.Icons) > 0 {
		iconURL = &s.Server.Icons[0].Src
	}

	var remotes []*types.ExternalMCPRemote
	for _, r := range s.Server.Remotes {
		remotes = append(remotes, &types.ExternalMCPRemote{
			URL:           r.URL,
			TransportType: r.Type,
			Headers:       toExternalMCPRemoteHeaders(r.Headers),
			Variables:     toExternalMCPRemoteVariables(r.Variables),
		})
	}

	var metadata any = &s.Meta
	if s.Meta.Raw != nil {
		metadata = s.Meta.Raw
	}
	meta, err := toCacheSafeAny(metadata)
	if err != nil {
		return nil, fmt.Errorf("convert meta: %w", err)
	}

	supportsDCR, supportsCIMD, authSetup := projectCatalogAuth(s.Meta.Catalog)
	return &types.ExternalMCPServerEntry{
		Repository:        toExternalMCPRepository(s.Server.Repository),
		Packages:          toExternalMCPPackages(s.Server.Packages),
		RegistrySpecifier: s.Server.Name,
		Version:           s.Server.Version,
		Description:       s.Server.Description,
		ToolsetID:         nil,
		McpServerID:       nil,
		RegistryID:        &registryID,
		Title:             s.Server.Title,
		IconURL:           iconURL,
		Meta:              meta,
		ToolCount:         nil,
		IsReadOnly:        nil,
		SupportsDcr:       supportsDCR,
		SupportsCimd:      new(supportsCIMD), AuthSetup: new(authSetup),
		Remotes: remotes,
	}, nil
}

func toExternalMCPRemoteHeaders(headers []RemoteHeader) []*types.ExternalMCPRemoteHeader {
	if len(headers) == 0 {
		return nil
	}

	result := make([]*types.ExternalMCPRemoteHeader, 0, len(headers))
	for _, header := range headers {
		result = append(result, &types.ExternalMCPRemoteHeader{
			Name:        header.Name,
			Description: header.Description,
			IsSecret:    new(header.IsSecret),
			IsRequired:  new(header.IsRequired),
			Placeholder: header.Placeholder,
		})
	}
	return result
}

func toExternalMCPRemoteVariables(variables map[string]RemoteVariable) map[string]*types.ExternalMCPRemoteVariable {
	if len(variables) == 0 {
		return nil
	}

	result := make(map[string]*types.ExternalMCPRemoteVariable, len(variables))
	for name, variable := range variables {
		result[name] = &types.ExternalMCPRemoteVariable{
			Description: variable.Description,
			IsSecret:    new(variable.IsSecret),
			IsRequired:  new(variable.IsRequired),
			Default:     variable.Default,
			Choices:     variable.Choices,
		}
	}
	return result
}

// ServerDetails contains detailed information about an MCP server including connection info.
// Headers and variables are copied from the selected server-owned remote. Callers
// must still validate configuration values against these declarations; they must
// never treat the registry response as permission to accept arbitrary endpoints.
type ServerDetails struct {
	// SupportsDCR records advertised dynamic registration support.
	SupportsDCR bool
	// SupportsCIMD records compatible metadata document support.
	SupportsCIMD bool
	// AuthSetup distinguishes unknown evidence from manual setup.
	AuthSetup string

	Name string
	// Title is the registry's human-readable name, such as "Linear" for
	// app.linear/mcp; empty when the registry gives none.
	Title         string
	Description   string
	Version       string
	RemoteURL     string
	TransportType externalmcptypes.TransportType
	Headers       []RemoteHeader
	Variables     map[string]RemoteVariable
}

// projectServerDetails selects the first allowed HTTP remote, or the last allowed SSE remote.
func projectServerDetails(record serverDetailsEntry, allowedRemoteURLs []string) *ServerDetails {
	details := &ServerDetails{SupportsDCR: false, SupportsCIMD: false, AuthSetup: "unknown",
		Name:          record.Server.Name,
		Title:         conv.PtrValOr(record.Server.Title, ""),
		Description:   record.Server.Description,
		Version:       record.Server.Version,
		RemoteURL:     "",
		TransportType: "",
		Headers:       nil,
		Variables:     nil,
	}
	selected := -1
	for i, remote := range record.Server.Remotes {
		allowed := len(allowedRemoteURLs) == 0
		if slices.Contains(allowedRemoteURLs, remote.URL) {
			allowed = true
		}
		if !allowed {
			continue
		}
		if remote.Type == "streamable-http" {
			selected = i
			break
		}
		if remote.Type == "sse" {
			selected = i
		}
	}
	if selected < 0 {
		details.SupportsDCR, details.SupportsCIMD, details.AuthSetup = projectCatalogAuth(record.Meta.Catalog)
		return details
	}
	remote := record.Server.Remotes[selected]
	details.RemoteURL = remote.URL
	details.TransportType = externalmcptypes.TransportType(remote.Type)
	details.Headers = remote.Headers
	details.Variables = remote.Variables
	details.SupportsDCR, details.SupportsCIMD, details.AuthSetup = projectCatalogAuth(record.Meta.Catalog)
	return details
}
