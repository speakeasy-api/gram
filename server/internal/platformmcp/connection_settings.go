package platformmcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/speakeasy-api/gram/server/internal/authclients"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcp/metamcp"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
)

type MCPConnectionSettingsTargetKind string

const (
	MCPConnectionSettingsMCPServer MCPConnectionSettingsTargetKind = "mcp_server"
	MCPConnectionSettingsGateway   MCPConnectionSettingsTargetKind = "gateway"
)

type GetMCPConnectionSettingsInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID  string                          `json:"-"`
	TargetKind MCPConnectionSettingsTargetKind `json:"target_kind" jsonschema:"exact target type: mcp_server or gateway"`
	TargetID   string                          `json:"target_id" jsonschema:"ID of the exact MCP server or gateway"`
}

type MCPConnectionEndpoint struct {
	ID             string `json:"id"`
	Slug           string `json:"slug"`
	CustomDomainID string `json:"custom_domain_id,omitempty"`
	Domain         string `json:"domain,omitempty"`
	IsDomainRoot   bool   `json:"is_domain_root"`
}

type MCPConnectionIngress struct {
	Enabled        bool   `json:"enabled"`
	NamespaceKind  string `json:"namespace_kind"`
	Hostname       string `json:"hostname"`
	CustomDomainID string `json:"custom_domain_id,omitempty"`
	Status         string `json:"status"`
	DNSName        string `json:"dns_name,omitempty"`
}

type MCPConnectionPluginMembership struct {
	ID          string `json:"id"`
	PluginID    string `json:"plugin_id"`
	PluginSlug  string `json:"plugin_slug"`
	DisplayName string `json:"display_name"`
	Policy      string `json:"policy"`
	SortOrder   int32  `json:"sort_order"`
}

// MCPUpstreamAuthClient is one way the server authenticates to its upstream.
// Stored values are never returned.
type MCPUpstreamAuthClient struct {
	ID                    string `json:"id"`
	Name                  string `json:"name"`
	ClientType            string `json:"client_type" jsonschema:"remote_session, service_account, static_credential, pass_through or ema"`
	Enabled               bool   `json:"enabled"`
	Personal              bool   `json:"personal" jsonschema:"each caller uses their own connection; a grant never lets anyone use another user's connection"`
	OtherServerCount      int    `json:"other_server_count" jsonschema:"other servers offering the same client; changing or disabling it changes them too"`
	OfferedOnPublicServer bool   `json:"offered_on_public_server"`
}

// MCPUpstreamAuthentication says whether the server's upstream needs
// authentication and which clients it offers.
type MCPUpstreamAuthentication struct {
	Status               string                  `json:"status" jsonschema:"configured (at least one enabled client), setup_incomplete (no client was ever linked, but credentials are configured that no client records yet), or no_auth_required"`
	RequiresUpstreamAuth bool                    `json:"requires_upstream_auth" jsonschema:"true when the server offers at least one enabled client"`
	Clients              []MCPUpstreamAuthClient `json:"clients"`
}

// MCPGatewayMemberSignIn reports the member's own upstream configuration,
// not a sign-in, access grant, or credential on the gateway itself.
type MCPGatewayMemberSignIn struct {
	MCPID  string `json:"mcp_id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type MCPConnectionSettings struct {
	// DiscoveryMode is a gateway's stored default discovery mode. A connection
	// records the default at consent and keeps it until it reconnects.
	DiscoveryMode string `json:"discovery_mode,omitempty"`

	// EffectiveDiscoveryMode is the mode the gateway default serves now: a
	// stored code_mode serves progressive while Code Mode is unavailable to
	// the organization or the gateway does not require sign-in, and a mode
	// this build does not support serves progressive.
	EffectiveDiscoveryMode string `json:"effective_discovery_mode,omitempty"`

	// CodeModeAvailable reports, for a gateway, whether the code runtime is
	// available and the organization has Code Mode.
	CodeModeAvailable *bool `json:"code_mode_available,omitempty"`

	ProjectID         string                          `json:"project_id"`
	TargetKind        MCPConnectionSettingsTargetKind `json:"target_kind"`
	TargetID          string                          `json:"target_id"`
	Name              string                          `json:"name"`
	Visibility        string                          `json:"visibility"`
	NetworkMode       string                          `json:"network_mode"`
	Version           string                          `json:"version"`
	Endpoints         []MCPConnectionEndpoint         `json:"endpoints"`
	Ingress           *MCPConnectionIngress           `json:"ingress,omitempty"`
	PluginMemberships []MCPConnectionPluginMembership `json:"plugin_memberships"`
	// UpstreamAuthentication is set for MCP servers, not gateways.
	UpstreamAuthentication *MCPUpstreamAuthentication `json:"upstream_authentication,omitempty"`
	// GatewayMemberSignIn is present on gateway reads, including an empty list.
	GatewayMemberSignIn *[]MCPGatewayMemberSignIn `json:"gateway_member_sign_in,omitempty"`

	// OrganizationGateway is set on MCP server reads when the deployment can
	// evaluate the organization gateway's serving rules.
	OrganizationGateway *MCPOrganizationGatewayListing `json:"organization_gateway,omitempty"`

	// OrganizationGatewayUnavailable reports that the organization gateway's
	// rules could not be evaluated for this read; the other settings are
	// still current.
	OrganizationGatewayUnavailable bool `json:"organization_gateway_unavailable,omitempty" jsonschema:"true when the organization_gateway section could not be read this time; the other settings are current, and calling get_mcp_connection_settings again may return it"`
}

// CodeModeAvailability reports whether an organization can use Code Mode now:
// the code runtime is available and the organization has the entitlement.
type CodeModeAvailability func(ctx context.Context, organizationID string) bool

type MCPConnectionSettingsService struct {
	db      platformrepo.DBTX
	queries *platformrepo.Queries
	// codeModeAvailable is nil when the deployment has no code runtime,
	// which reads as unavailable.
	codeModeAvailable CodeModeAvailability

	// organizationGatewayListing is nil when the deployment cannot evaluate
	// the organization gateway's rules, which omits that section.
	organizationGatewayListing OrganizationGatewayListingReader

	// logger records listings that could not be evaluated. Nil logs nothing.
	logger *slog.Logger
}

func NewMCPConnectionSettingsService(db platformrepo.DBTX) *MCPConnectionSettingsService {
	if db == nil {
		return nil
	}
	return &MCPConnectionSettingsService{db: db, queries: platformrepo.New(db), codeModeAvailable: nil, organizationGatewayListing: nil, logger: nil}
}

// WithCodeModeAvailability lets gateway settings report the discovery mode
// the gateway actually serves.
func (s *MCPConnectionSettingsService) WithCodeModeAvailability(check CodeModeAvailability) *MCPConnectionSettingsService {
	if s != nil {
		s.codeModeAvailable = check
	}
	return s
}

// WithOrganizationGatewayListing lets MCP server reads report whether the
// organization gateway lists the server, logging reads that fail to logger.
func (s *MCPConnectionSettingsService) WithOrganizationGatewayListing(reader OrganizationGatewayListingReader, logger *slog.Logger) *MCPConnectionSettingsService {
	if s != nil {
		s.organizationGatewayListing = reader
		s.logger = logger
	}
	return s
}

func (s *MCPConnectionSettingsService) Get(ctx context.Context, principal Principal, input GetMCPConnectionSettingsInput) (MCPConnectionSettings, error) {
	if s == nil || s.queries == nil {
		return MCPConnectionSettings{}, ErrUnavailable
	}
	return s.get(ctx, s.db, s.queries, principal, input)
}

// read enriches the read tool with gateway member sign-in and organization
// gateway listing, without changing snapshots used to preview or commit
// address and network mutations.
func (s *MCPConnectionSettingsService) read(ctx context.Context, principal Principal, input GetMCPConnectionSettingsInput) (MCPConnectionSettings, error) {
	settings, err := s.Get(ctx, principal, input)
	if err != nil {
		return settings, err
	}
	if input.TargetKind == MCPConnectionSettingsMCPServer {
		if s.organizationGatewayListing == nil {
			return settings, nil
		}
		return s.withOrganizationGatewayListing(ctx, principal.OrganizationID, settings), nil
	}
	members, err := s.gatewayMemberSignIn(ctx, principal, uuid.MustParse(settings.ProjectID), uuid.MustParse(settings.TargetID))
	if err != nil {
		return MCPConnectionSettings{}, err
	}
	settings.GatewayMemberSignIn = &members
	return settings, nil
}

func (s *MCPConnectionSettingsService) gatewayMemberSignIn(ctx context.Context, principal Principal, projectID, gatewayID uuid.UUID) ([]MCPGatewayMemberSignIn, error) {
	grants, ok := authz.GrantsFromContext(ctx)
	if !ok {
		return nil, ErrUnavailable
	}
	members, err := metamcprepo.New(s.db).ListServableMetaMCPMembers(ctx, metamcprepo.ListServableMetaMCPMembersParams{MetaMcpServerID: gatewayID, ProjectID: projectID})
	if err != nil {
		return nil, fmt.Errorf("list proxied gateway members: %w: %w", ErrUnavailable, err)
	}
	readable := make([]MCPGatewayMemberSignIn, 0, len(members))
	ids := make([]uuid.UUID, 0, len(members))
	for _, member := range members {
		if member.McpServerToolsetID.Valid || member.McpServerUnproxiedMcpServerID.Valid || member.McpServerSlug.String == "" || (!member.McpServerRemoteMcpServerID.Valid && !member.McpServerTunneledMcpServerID.Valid) {
			continue
		}
		allowed, err := authz.GrantsAuthorize(grants, authz.MCPServer(authz.MCPServerIDOf(member.McpServerID), authz.ProjectIDOf(projectID)).Read())
		if err != nil {
			return nil, fmt.Errorf("authorize gateway member sign-in status: %w", err)
		}
		if !allowed {
			continue
		}
		name := member.McpServerName.String
		if name == "" {
			name = member.McpServerSlug.String
		}
		ids = append(ids, member.McpServerID)
		readable = append(readable, MCPGatewayMemberSignIn{MCPID: member.McpServerID.String(), Name: name, Status: ""})
	}
	if len(ids) == 0 {
		return readable, nil
	}
	statuses, err := authclients.ReadServerAuthenticationStatuses(ctx, s.db, principal.OrganizationID, projectID, ids)
	if err != nil {
		return nil, fmt.Errorf("read gateway member sign-in statuses: %w: %w", ErrUnavailable, err)
	}
	result := make([]MCPGatewayMemberSignIn, 0, len(readable))
	for i, member := range readable {
		if status, ok := statuses[ids[i]]; ok {
			member.Status = status
			result = append(result, member)
		}
	}
	return result, nil
}

// GetInTx returns the settings snapshot through the caller transaction. Version
// covers network mode and endpoint IDs, slugs, and domain IDs. It deliberately
// excludes ingress observations, domain names, membership, and root selection.
func (s *MCPConnectionSettingsService) GetInTx(ctx context.Context, tx pgx.Tx, principal Principal, input GetMCPConnectionSettingsInput) (MCPConnectionSettings, error) {
	if s == nil || s.queries == nil || tx == nil {
		return MCPConnectionSettings{}, ErrUnavailable
	}
	return s.get(ctx, tx, s.queries.WithTx(tx), principal, input)
}

func (s *MCPConnectionSettingsService) get(ctx context.Context, db platformrepo.DBTX, queries *platformrepo.Queries, principal Principal, input GetMCPConnectionSettingsInput) (MCPConnectionSettings, error) {
	if principal.OrganizationID == "" {
		return MCPConnectionSettings{}, ErrUnavailable
	}
	projectID, err := uuid.Parse(input.ProjectID)
	if err != nil || projectID == uuid.Nil {
		return MCPConnectionSettings{}, ErrMCPConnectionSettingsInvalid
	}
	targetID, err := uuid.Parse(input.TargetID)
	if err != nil || targetID == uuid.Nil || (input.TargetKind != MCPConnectionSettingsMCPServer && input.TargetKind != MCPConnectionSettingsGateway) {
		return MCPConnectionSettings{}, ErrMCPConnectionSettingsInvalid
	}
	grants, ok := authz.GrantsFromContext(ctx)
	if !ok {
		return MCPConnectionSettings{}, ErrUnavailable
	}
	admin, err := authz.GrantsAuthorize(grants, authz.Org(authz.OrgIDFrom(principal.OrganizationID)).Admin())
	if err != nil {
		return MCPConnectionSettings{}, fmt.Errorf("authorize MCP connection settings admin: %w", err)
	}
	if !admin {
		return MCPConnectionSettings{}, ErrMCPConnectionSettingsNotFound
	}
	if input.TargetKind == MCPConnectionSettingsMCPServer {
		server, err := mcpserversrepo.New(db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: targetID, ProjectID: projectID})
		if errors.Is(err, pgx.ErrNoRows) {
			return MCPConnectionSettings{}, ErrMCPConnectionSettingsNotFound
		}
		if err != nil {
			return MCPConnectionSettings{}, fmt.Errorf("get MCP connection settings target: %w", err)
		}
		allowed, err := authz.GrantsAuthorize(grants, serveraccess.ReadCheck(projectID, server.ID, server.ToolsetID))
		if err != nil {
			return MCPConnectionSettings{}, fmt.Errorf("authorize MCP connection settings target: %w", err)
		}
		if !allowed {
			return MCPConnectionSettings{}, ErrMCPConnectionSettingsNotFound
		}
	}
	row, err := queries.GetPlatformMCPConnectionSettings(ctx, platformrepo.GetPlatformMCPConnectionSettingsParams{
		OrganizationID: principal.OrganizationID, ProjectID: projectID, TargetKind: string(input.TargetKind), TargetID: targetID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return MCPConnectionSettings{}, ErrMCPConnectionSettingsNotFound
	}
	if err != nil {
		return MCPConnectionSettings{}, fmt.Errorf("get exact MCP connection settings: %w", err)
	}
	var endpoints []MCPConnectionEndpoint
	if err := json.Unmarshal(row.Endpoints, &endpoints); err != nil {
		return MCPConnectionSettings{}, fmt.Errorf("decode MCP connection endpoints: %w", err)
	}
	var memberships []MCPConnectionPluginMembership
	if err := json.Unmarshal(row.PluginMemberships, &memberships); err != nil {
		return MCPConnectionSettings{}, fmt.Errorf("decode MCP connection plugin memberships: %w", err)
	}
	var ingress *MCPConnectionIngress
	if len(row.Ingress) > 0 && string(row.Ingress) != "null" {
		var value MCPConnectionIngress
		if err := json.Unmarshal(row.Ingress, &value); err != nil {
			return MCPConnectionSettings{}, fmt.Errorf("decode MCP connection ingress: %w", err)
		}
		ingress = &value
	}
	settings := MCPConnectionSettings{
		ProjectID: projectID.String(), TargetKind: input.TargetKind, TargetID: targetID.String(),
		Name: row.Name, Visibility: row.Visibility, NetworkMode: row.NetworkMode, DiscoveryMode: row.DiscoveryMode,
		EffectiveDiscoveryMode: "", CodeModeAvailable: nil,
		Version: "", Endpoints: endpoints, Ingress: ingress, PluginMemberships: memberships, UpstreamAuthentication: nil, GatewayMemberSignIn: nil, OrganizationGateway: nil, OrganizationGatewayUnavailable: false,
	}
	if input.TargetKind == MCPConnectionSettingsMCPServer {
		upstream, err := upstreamAuthentication(ctx, db, principal.OrganizationID, targetID)
		if err != nil {
			return MCPConnectionSettings{}, err
		}
		settings.UpstreamAuthentication = upstream
	}
	if input.TargetKind == MCPConnectionSettingsGateway {
		available := s.codeModeAvailable != nil && s.codeModeAvailable(ctx, principal.OrganizationID)
		settings.CodeModeAvailable = &available
		effective := metamcp.ResolveDiscoveryMode(row.DiscoveryMode)
		if effective == metamcp.DiscoveryModeCode && (!available || !row.GatewayRequiresSignIn) {
			effective = metamcp.DiscoveryModeProgressive
		}
		settings.EffectiveDiscoveryMode = string(effective)
	}
	version := connectionAddressVersion{ProjectID: settings.ProjectID, TargetKind: settings.TargetKind, TargetID: settings.TargetID, NetworkMode: settings.NetworkMode, Endpoints: nil}
	for _, endpoint := range endpoints {
		version.Endpoints = append(version.Endpoints, connectionVersionEndpoint{ID: endpoint.ID, Slug: endpoint.Slug, CustomDomainID: endpoint.CustomDomainID})
	}
	payload, err := json.Marshal(version)
	if err != nil {
		return MCPConnectionSettings{}, fmt.Errorf("version MCP connection settings: %w", err)
	}
	digest := sha256.Sum256(payload)
	settings.Version = hex.EncodeToString(digest[:])
	return settings, nil
}

type connectionAddressVersion struct {
	ProjectID   string                          `json:"project_id"`
	TargetKind  MCPConnectionSettingsTargetKind `json:"target_kind"`
	TargetID    string                          `json:"target_id"`
	NetworkMode string                          `json:"network_mode"`
	Endpoints   []connectionVersionEndpoint     `json:"endpoints"`
}

type connectionVersionEndpoint struct {
	ID             string `json:"id"`
	Slug           string `json:"slug"`
	CustomDomainID string `json:"custom_domain_id"`
}

var (
	ErrMCPConnectionSettingsInvalid  = errors.New("invalid MCP connection settings target")
	ErrMCPConnectionSettingsNotFound = errors.New("MCP connection settings target not found")
)

func upstreamAuthentication(ctx context.Context, db platformrepo.DBTX, organizationID string, serverID uuid.UUID) (*MCPUpstreamAuthentication, error) {
	view, err := authclients.ReadServerAuthentication(ctx, db, organizationID, serverID)
	if err != nil {
		return nil, fmt.Errorf("read MCP outbound authentication: %w", err)
	}
	clients := make([]MCPUpstreamAuthClient, 0, len(view.Clients))
	for _, client := range view.Clients {
		public := false
		for _, srv := range client.Servers {
			public = public || srv.Public
		}
		clients = append(clients, MCPUpstreamAuthClient{
			ID:                    client.ID,
			Name:                  client.Name,
			ClientType:            client.ClientType,
			Enabled:               client.Enabled,
			Personal:              client.Personal,
			OtherServerCount:      max(len(client.Servers)-1, 0),
			OfferedOnPublicServer: public,
		})
	}
	return &MCPUpstreamAuthentication{Status: view.Status, RequiresUpstreamAuth: view.RequiresUpstreamAuth, Clients: clients}, nil
}
