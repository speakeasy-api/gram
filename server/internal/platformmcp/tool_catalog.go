//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type SearchCatalogInput struct {
	Query       string `json:"query,omitempty" jsonschema:"optional search text; only reviewed catalog candidates are returned"`
	ProviderKey string `json:"provider_key,omitempty" jsonschema:"optional reviewed provider key to filter"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"opaque continuation cursor returned by search_mcp_catalog"`
	ProjectSlug string `json:"project_slug,omitempty" jsonschema:"optional project slug; result cards mark the servers this project already has. Defaults to the organization's Default project, the same project register_catalog_mcp adds to. Does not change which servers are returned"`
}

type SearchCatalogOutput struct {
	Candidates []CatalogCandidate `json:"candidates"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

type InspectCatalogCandidateInput struct {
	ProviderKey string `json:"provider_key,omitempty" jsonschema:"reviewed provider key returned by search_mcp_catalog; provide with catalog_ref, or provide remote_url instead"`
	CatalogRef  string `json:"catalog_ref,omitempty" jsonschema:"canonical catalog reference returned by search_mcp_catalog; provide with provider_key, or provide remote_url instead"`
	RemoteURL   string `json:"remote_url,omitempty" jsonschema:"user-supplied HTTPS Streamable HTTP MCP URL; mutually exclusive with provider_key and catalog_ref; safe endpoint query parameters are supported, but credentials, credential-like query parameters, and fragments are not"`
}

// CandidateInspection is the safe common projection for reviewed and direct
// candidate paths. Direct remote URLs are always marked unreviewed and never
// enter the reviewed catalogue. ToolNames and ToolCount are present, even when
// empty, exactly when a direct remote URL's tools were listed; reviewed
// catalogue entries do not publish tool declarations, so both are absent there.
type CandidateInspection struct {
	// SupportsDCR is advertised dynamic registration support for a reviewed catalogue entry.
	SupportsDCR *bool `json:"supports_dcr,omitempty" jsonschema:"reviewed catalog only: advertised dynamic client registration support, not a verified OAuth connection; false alone does not establish manual setup"`
	// SupportsCIMD is advertised compatible metadata-document support for a reviewed catalogue entry.
	SupportsCIMD *bool `json:"supports_cimd,omitempty" jsonschema:"reviewed catalog only: advertised client ID metadata document support compatible with public clients, not a verified OAuth connection"`
	// AuthSetup is the reviewed catalogue setup classification; unknown is not manual setup.
	AuthSetup string `json:"auth_setup,omitempty" jsonschema:"reviewed catalog only: none, dcr, cimd, manual, or unknown; unknown means insufficient evidence, not manual setup"`

	ProviderKey            string                      `json:"provider_key,omitempty"`
	CatalogRef             string                      `json:"catalog_ref,omitempty"`
	CanonicalURL           string                      `json:"canonical_url,omitempty"`
	Name                   string                      `json:"name,omitempty"`
	Description            string                      `json:"description,omitempty"`
	Version                string                      `json:"version,omitempty"`
	Transport              string                      `json:"transport"`
	ToolNames              []string                    `json:"tool_names,omitzero" jsonschema:"names of the tools the remote URL listed; absent when not known, such as for a reviewed catalog entry or a URL that requires sign-in"`
	ToolCount              *int                        `json:"tool_count,omitempty" jsonschema:"number of tools the server offers; absent when not known"`
	Configuration          []CatalogConfigurationField `json:"configuration,omitempty"`
	RequiresDashboardSetup bool                        `json:"requires_dashboard_setup"`
	Trust                  string                      `json:"trust"`
	Authentication         string                      `json:"authentication,omitempty"`
	OAuthDiscovery         string                      `json:"oauth_discovery,omitempty"`
	// AutomaticClientRegistration is set only for a direct remote URL that
	// requires sign-in.
	AutomaticClientRegistration string         `json:"automatic_client_registration,omitempty" jsonschema:"for a remote URL that requires sign-in: how an OAuth client is obtained from its provider without manual setup. dynamic_client_registration or client_id_metadata_document means connecting the provider is automatic and only the user's sign-in remains; none means a client must be configured by hand in the dashboard"`
	SetupIntent                 string         `json:"setup_intent,omitempty"`
	SetupCategory               SetupCategory  `json:"setup_category,omitempty"`
	ConnectivityWarning         string         `json:"connectivity_warning,omitempty" jsonschema:"remote URL only: present when the URL is acceptable but the server could not be reached or did not answer as an MCP server; it can still be added, and its tools are unknown"`
	Actions                     []RepairAction `json:"actions,omitempty"`
}

func registerCatalogTools(reg *Registrar, catalog Catalog, budget OperationBudget, cursorCodec *catalogCursorCodec, registrations *RegistrationService) {
	addTool(reg, &mcp.Tool{
		Name:        "search_mcp_catalog",
		Title:       "Search the MCP Catalog",
		Description: "Search the reviewed catalogue of MCP servers Speakeasy has vetted for adding. This only lists options: nothing is added to a project and nobody receives anything. Present each result's auth_setup (how the server signs users in); when it is unknown, check the setup guide with search_speakeasy_docs before saying how it signs in.",
		Annotations: readOnlyOpenWorldAnnotations(),
		Meta:        cardToolMeta(),
	}, ToolMeta{
		Authorization: ExternalAuthorizationOrgAdmin,
		// The project only marks which results are already added. Declaring
		// it defaultable lets the managed assistant inject its own project
		// and hide the selector, so it cannot read another project's state.
		Audiences: bothAudiences, ProjectScope: ProjectScopeDefaultable}, func(ctx context.Context, _ *mcp.CallToolRequest, input SearchCatalogInput) (*mcp.CallToolResult, SearchCatalogOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, SearchCatalogOutput{}, err
		}
		if err := budget.Allow(ctx, principal); err != nil {
			if result, ok := operationBudgetToolResult(err); ok {
				return result, SearchCatalogOutput{}, nil
			}
			return nil, SearchCatalogOutput{}, err
		}
		if catalog == nil || cursorCodec == nil {
			return nil, SearchCatalogOutput{}, ErrCatalogUnavailable
		}
		position := 0
		if input.Cursor != "" {
			position, err = cursorCodec.Decode(input.Cursor, principal, input.Query, input.ProviderKey)
			if err != nil {
				return nil, SearchCatalogOutput{}, ErrCatalogCursorInvalid
			}
		}
		candidates, err := catalog.Search(ctx, normalizeCatalogQuery(input.Query))
		if err != nil {
			if result, ok := operationBudgetToolResult(ErrCatalogUnavailable); ok {
				return result, SearchCatalogOutput{}, nil
			}
			return nil, SearchCatalogOutput{}, ErrCatalogUnavailable
		}
		providerKey := normalizeCatalogProviderKey(input.ProviderKey)
		filtered := make([]CatalogCandidate, 0, len(candidates))
		for _, candidate := range candidates {
			if providerKey == "" || normalizeCatalogProviderKey(candidate.ProviderKey) == providerKey {
				filtered = append(filtered, candidate)
			}
		}
		page, nextPosition, err := catalogSearchPage(filtered, position)
		if err != nil {
			return nil, SearchCatalogOutput{}, err
		}
		output := SearchCatalogOutput{Candidates: page}
		if nextPosition > 0 {
			output.NextCursor, err = cursorCodec.Encode(catalogCursor{OrganizationID: principal.OrganizationID, Generation: principalCursorBinding(principal), Query: normalizeCatalogQuery(input.Query), ProviderKey: providerKey, Position: nextPosition})
			if err != nil {
				return nil, SearchCatalogOutput{}, fmt.Errorf("encode platform mcp catalog cursor: %w", err)
			}
		}
		project := registrations.catalogCardProject(ctx, principal, input.ProjectSlug, page)
		carousel := buildCatalogCarousel(page, project, output.NextCursor != "")
		carousel.fillLogos(registrations.catalogLogoURIs(ctx, page, carousel.storedLogos()))
		return catalogCarouselResult(carousel), output, nil
	})
}

func registerCandidateInspectionTool(reg *Registrar, catalog Catalog, directRemote DirectRemoteInspector, gate CatalogRegistrationGateChecker, budget OperationBudget) {
	addTool(reg, &mcp.Tool{
		Name:        "inspect_mcp_candidate",
		Title:       "Preview an MCP Server Before Adding It",
		Description: "Look at one MCP server before adding it: a reviewed catalogue entry or an HTTPS Streamable HTTP URL the user supplied. This changes nothing: the server is not added to a project and nobody receives it. For a catalogue entry, supports_dcr, supports_cimd and auth_setup report advertised capabilities, not a verified connection; unknown setup is not manual setup. For a URL that requires sign-in, automatic_client_registration says whether its Authorization Server connects automatically (dynamic client registration or a client ID metadata document) or needs a Client set up by hand.",
		Annotations: readOnlyOpenWorldAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeNone}, func(ctx context.Context, _ *mcp.CallToolRequest, input InspectCatalogCandidateInput) (*mcp.CallToolResult, CandidateInspection, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, CandidateInspection{}, err
		}
		if err := budget.Allow(ctx, principal); err != nil {
			if result, ok := operationBudgetToolResult(err); ok {
				return result, CandidateInspection{}, nil
			}
			return nil, CandidateInspection{}, err
		}
		remoteURL := strings.TrimSpace(input.RemoteURL)
		catalogSelection := input.ProviderKey != "" || input.CatalogRef != ""
		if (remoteURL == "" && (!catalogSelection || input.ProviderKey == "" || input.CatalogRef == "")) || (remoteURL != "" && catalogSelection) {
			return nil, CandidateInspection{}, ErrCatalogRejected
		}
		if remoteURL != "" {
			if directRemote == nil || gate == nil {
				return directRemoteInspectionUnavailableToolResult(setupFailure(SetupCategoryTemporarilyUnavailable, ErrDirectRemoteUnavailable))
			}
			enabled, err := gate.EnabledOrganization(ctx, principal.OrganizationID)
			if err != nil || !enabled {
				return directRemoteInspectionUnavailableToolResult(setupFailure(SetupCategoryTemporarilyUnavailable, ErrDirectRemoteUnavailable))
			}
			inspection, err := directRemote.Inspect(ctx, remoteURL)
			if connectivity, ok := errors.AsType[*DirectRemoteConnectivityError](err); ok {
				category := setupCategoryFromError(err)
				unverified := connectivity.unverifiedInspection()
				return nil, CandidateInspection{CanonicalURL: unverified.CanonicalURL, Transport: unverified.Transport, Trust: unverified.Trust, Authentication: unverified.Authentication, RequiresDashboardSetup: unverified.RequiresDashboardSetup, SetupCategory: category, ConnectivityWarning: connectivity.warning(), Actions: connectivityWarningActions(category)}, nil
			}
			if err != nil {
				if result, ok := operationBudgetToolResult(err); ok {
					return result, CandidateInspection{}, nil
				}
				return directRemoteInspectionUnavailableToolResult(setupFailure(SetupCategoryTemporarilyUnavailable, ErrDirectRemoteUnavailable))
			}
			category := setupCategoryFromInspection(inspection)
			var toolCount *int
			if inspection.ToolNames != nil {
				toolCount = new(inspection.ToolCount)
			}
			return nil, CandidateInspection{CanonicalURL: inspection.CanonicalURL, Transport: inspection.Transport, ToolNames: inspection.ToolNames, ToolCount: toolCount, RequiresDashboardSetup: inspection.RequiresDashboardSetup, Trust: inspection.Trust, Authentication: inspection.Authentication, OAuthDiscovery: inspection.OAuthDiscovery, AutomaticClientRegistration: automaticClientRegistrationFromInspection(inspection), SetupCategory: category, Actions: inspectionResultActions(category)}, nil
		}
		if catalog == nil {
			return nil, CandidateInspection{}, ErrCatalogUnavailable
		}
		details, err := catalog.Inspect(ctx, input.ProviderKey, input.CatalogRef)
		if errors.Is(err, ErrCatalogRejected) {
			return nil, CandidateInspection{}, ErrCatalogRejected
		}
		if err != nil {
			if result, ok := operationBudgetToolResult(ErrCatalogUnavailable); ok {
				return result, CandidateInspection{}, nil
			}
			return nil, CandidateInspection{}, ErrCatalogUnavailable
		}
		return nil, CandidateInspection{ProviderKey: details.ProviderKey, CatalogRef: details.CatalogRef, Name: details.Name, Description: details.Description, Version: details.Version, Transport: details.Transport, Configuration: details.Configuration, RequiresDashboardSetup: details.RequiresDashboardSetup, Trust: "reviewed_catalog", SupportsDCR: new(details.SupportsDCR), SupportsCIMD: new(details.SupportsCIMD), AuthSetup: details.AuthSetup, SetupIntent: details.SetupIntent}, nil
	})
}

func directRemoteInspectionUnavailableToolResult(err error) (*mcp.CallToolResult, CandidateInspection, error) {
	if result, ok := operationBudgetToolResult(err); ok {
		return result, CandidateInspection{}, nil
	}
	return nil, CandidateInspection{}, ErrDirectRemoteUnavailable
}

func catalogSearchPage(candidates []CatalogCandidate, position int) ([]CatalogCandidate, int, error) {
	if position < 0 || position > len(candidates) {
		return nil, 0, ErrCatalogCursorInvalid
	}
	end := min(position+catalogPageSize, len(candidates))
	if end == len(candidates) {
		return candidates[position:end], 0, nil
	}
	return candidates[position:end], end, nil
}
