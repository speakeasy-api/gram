package platformmcp

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
)

// OrganizationGatewayListingReader applies the organization gateway's serving
// rules to one server in a project, ignoring who is asking. It returns an
// empty reason when the rules list the server, and otherwise the first rule
// that leaves it off.
type OrganizationGatewayListingReader func(ctx context.Context, organizationID string, projectID, serverID uuid.UUID) (reason string, err error)

// MCPOrganizationGatewayListing tells an administrator whether the
// organization gateway lists an MCP server and, when it does not, why.
type MCPOrganizationGatewayListing struct {
	// GatewayAvailable reports whether the organization serves a gateway.
	GatewayAvailable bool `json:"gateway_available"`

	// GatewayUnavailableReason is set when GatewayAvailable is false.
	GatewayUnavailableReason string `json:"gateway_unavailable_reason,omitempty" jsonschema:"no_organization_issuer, multiple_organization_issuers, custom_domain_only, turned_off, or organization_disabled; set only when gateway_available is false"`

	// ServerEligible reports whether the gateway's serving rules list the
	// server, whether or not the organization serves a gateway.
	ServerEligible bool `json:"server_eligible"`

	// ServerReason is the first serving rule that leaves the server off.
	ServerReason string `json:"server_reason,omitempty" jsonschema:"set only when server_eligible is false: not_servable (disabled, deleted, or without a server slug), private_network_only (the gateway is served on the public network only), invalid_network_mode (the stored network mode is not recognized, so no network serves it), platform_tools (its toolset has Platform tools, never listed), unsupported_backend, unrecognized_visibility, upstream_setup_incomplete (credentials no auth client records yet), unsupported_auth_clients (no offered auth client works through the gateway), caller_headers_required (no auth client and a required header only a caller could send), hosted_setup_incomplete, hosted_unavailable (backing toolset gone or its hosting off), or hosted_auth_unsatisfied (backing toolset security cannot be met for a signed-in person)"`

	// Listed is true only when the organization serves a gateway and its
	// rules list the server.
	Listed bool `json:"listed" jsonschema:"true when the gateway is available and its rules make the server eligible for people allowed to connect to it; personal access and each connection's approved servers are checked after this, so it does not say that any one person sees the server"`

	// NextAction is the next safe step for the administrator.
	NextAction string `json:"next_action"`
}

// organizationGatewayPerPersonNote tells the agent what decides whether one
// person sees an eligible server, since this listing ignores who is asking.
const organizationGatewayPerPersonNote = "Whether one person sees it still depends on them: their access must let them connect (check with get_member_mcp_access, where can_connect must be true), and for a hosted server they also need access to its backing toolset when that toolset is private. They must not have hidden it, and a connection approved through the Tool access picker keeps only the servers it approved, so a server added later appears after that person reconnects and approves it. When they reconnect with Specific tools, they must select at least one of the server's tools, because a server with no selected tools is left out."

// serverListingNextAction gives each serving rule its next safe step. A
// not_servable server is either disabled or missing its server slug, which
// visibility tells apart.
func serverListingNextAction(reason string, visibility string) string {
	switch reason {
	case "not_servable":
		if visibility == mcpservers.VisibilityDisabled {
			return "The server is turned off. Turn it on from the server's settings in the dashboard; enable_mcp can also do it for a server added through your own setup."
		}
		return "The server has no server slug, which older servers can lack. Rename the server to a different name on the server's settings in the dashboard, which sets the server slug from the new name; changing its address with set_mcp_address does not set it."
	case "private_network_only":
		return "The Organization Gateway is served on the public network only, and the server's network access does not allow the public network. Allow it with set_mcp_network_access, or connect people to the server's own private address instead."
	case "invalid_network_mode":
		return "The server's stored network access mode is not recognized, so neither network serves it. Set a supported mode with set_mcp_network_access; public_only or dual clears this network requirement. Then read the settings again for any other rule that leaves the server off."
	case "platform_tools":
		return "The Organization Gateway never lists a server whose toolset has Platform tools. Put the other tools on a separate MCP server to offer them on the gateway."
	case "unsupported_backend":
		return "The Organization Gateway cannot serve this kind of MCP server."
	case "unrecognized_visibility":
		return "The server's stored visibility is neither public nor private, so nobody can reach it. The dashboard cannot change a visibility it does not recognize, so contact Speakeasy support to repair it."
	case "upstream_setup_incomplete":
		return "The server needs credentials that no auth client records yet. Offer a credential: offer_mcp_upstream_credential reuses one that another server offers, and a new one is created in the dashboard on the server's authentication settings."
	case "unsupported_auth_clients":
		return "None of the auth clients the server offers works through the gateway, for example because it needs a header only a caller could send. Review its auth clients in the dashboard on the server's authentication settings."
	case "caller_headers_required":
		return "The server offers no auth client and requires a header that only a caller could send. Store a value for the header, or offer an auth client, in the dashboard on the server's authentication settings."
	case "hosted_setup_incomplete":
		return "The hosted server has no single Authorization Server configured for sign-in. Finish its sign-in setup in the dashboard on the server's authentication settings."
	case "hosted_unavailable":
		return "The hosted server's backing toolset is gone or its hosting is off. Turn hosting on in the backing toolset's settings in the dashboard, or restore or replace the toolset if it was deleted."
	case "hosted_auth_unsatisfied":
		return "The hosted server's backing toolset needs credentials that a signed-in person's request does not satisfy. Supply them in the environment the server uses, which is its own environment when one is set and still exists, and otherwise the backing toolset's default environment (set one if the toolset has no default), or, when the toolset requires external OAuth, finish the server's Authorization Server sign-in setup in the dashboard."
	default:
		return "The Organization Gateway does not list this server."
	}
}

// gatewayUnavailableNextAction gives each reason the organization serves no
// gateway its next safe step for an administrator.
func gatewayUnavailableNextAction(unavailable orggateway.Unavailability) string {
	switch unavailable {
	case orggateway.UnavailabilityNoOrganizationIssuer:
		return "The organization has no organization-wide authorization server. Set one up in the dashboard."
	case orggateway.UnavailabilityMultipleOrganizationIssuers:
		return "The organization has more than one organization-wide authorization server. Consolidate them into one in the dashboard."
	case orggateway.UnavailabilityTurnedOff:
		return "The Organization Gateway is off. An organization administrator turns it on from the Organization Gateway card on the MCP Servers page, after reviewing MCP Assignments."
	case orggateway.UnavailabilityCustomDomainOnly:
		return "The organization only allows its MCP servers on its own custom domain, where the Organization Gateway is not offered."
	case orggateway.UnavailabilityOrganizationDisabled:
		return "The organization is disabled, so it serves no MCP servers."
	case orggateway.UnavailabilityNone:
		return ""
	default:
		return "The organization does not serve an Organization Gateway."
	}
}

// readOrganizationGatewayListing reads the gateway's availability and the
// server's listing. The service must have a listing reader.
func (s *MCPConnectionSettingsService) readOrganizationGatewayListing(ctx context.Context, organizationID string, projectID, serverID uuid.UUID, visibility string) (MCPOrganizationGatewayListing, error) {
	organization, err := orgrepo.New(s.db).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		return MCPOrganizationGatewayListing{}, fmt.Errorf("load organization for gateway listing: %w", err)
	}
	_, unavailable, err := orggateway.Availability(ctx, s.db, organization)
	if err != nil {
		return MCPOrganizationGatewayListing{}, fmt.Errorf("resolve organization gateway for listing: %w", err)
	}

	reason, err := s.organizationGatewayListing(ctx, organizationID, projectID, serverID)
	if err != nil {
		return MCPOrganizationGatewayListing{}, fmt.Errorf("read organization gateway listing: %w", err)
	}
	return organizationGatewayListingOutput(unavailable, reason, visibility), nil
}

// withOrganizationGatewayListing adds the listing to an MCP server read. A
// listing that cannot be evaluated is logged and marked unavailable, so the
// rest of the settings are still returned.
func (s *MCPConnectionSettingsService) withOrganizationGatewayListing(ctx context.Context, organizationID string, settings MCPConnectionSettings) MCPConnectionSettings {
	listing, err := s.readOrganizationGatewayListing(ctx, organizationID, uuid.MustParse(settings.ProjectID), uuid.MustParse(settings.TargetID), settings.Visibility)
	if err != nil {
		if s.logger != nil {
			s.logger.ErrorContext(ctx, "read organization gateway listing", attr.SlogError(err), attr.SlogOrganizationID(organizationID), attr.SlogMcpServerID(settings.TargetID))
		}
		settings.OrganizationGatewayUnavailable = true
		return settings
	}
	settings.OrganizationGateway = &listing
	return settings
}

func organizationGatewayListingOutput(unavailable orggateway.Unavailability, reason string, visibility string) MCPOrganizationGatewayListing {
	gatewayAvailable := unavailable == orggateway.UnavailabilityNone
	eligible := reason == ""
	listing := MCPOrganizationGatewayListing{
		GatewayAvailable:         gatewayAvailable,
		GatewayUnavailableReason: "",
		ServerEligible:           eligible,
		ServerReason:             reason,
		Listed:                   gatewayAvailable && eligible,
		NextAction:               "",
	}
	if !gatewayAvailable {
		listing.GatewayUnavailableReason = string(unavailable)
	}

	switch {
	case !eligible:
		listing.NextAction = serverListingNextAction(reason, visibility)
		if !gatewayAvailable {
			listing.NextAction += " The gateway itself is also unavailable: " + gatewayUnavailableNextAction(unavailable)
		}
	case !gatewayAvailable:
		listing.NextAction = gatewayUnavailableNextAction(unavailable) + " The server itself meets the gateway's rules."
	default:
		listing.NextAction = "The gateway's rules make the server eligible. " + organizationGatewayPerPersonNote
	}
	return listing
}
