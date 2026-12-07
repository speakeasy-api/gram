//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const getMCPConnectionSettingsToolName = "get_mcp_connection_settings"

func registerMCPConnectionSettingsTool(reg *Registrar, service *MCPConnectionSettingsService) {
	addTool(reg, &mcp.Tool{
		Name:        getMCPConnectionSettingsToolName,
		Title:       "Get MCP Connection Settings",
		Description: "Read the connection settings of one exact MCP server or gateway in an explicit project, without changing anything; to change which servers sit behind a gateway, use set_gateway_members. Reports stored network mode, visibility, gateway default discovery mode (progressive, direct, or code_mode for a single Python execute tool) with the effective_discovery_mode that default serves now and code_mode_available (a stored code_mode serves progressive while the code runtime is unavailable, the organization does not have Code Mode, or the gateway does not require sign-in), endpoint IDs/slugs/domains/root markers, configured ingress state, and direct plugin memberships. A gateway connection approved at sign-in keeps the mode it was approved with until it reconnects, so a default change reaches new connections and connections that stored no mode, such as ones approved before modes were recorded. For an MCP server it also reports upstream authentication status, derived from the auth clients it offers: configured (an enabled client is offered, so the upstream needs authentication), setup_incomplete (upstream credentials are configured that no client records yet), or no_auth_required (no enabled client is offered). It lists the auth clients offered, with type, enabled state, whether each is a personal connection, how many other servers share it, and whether a public server offers it (offered_on_public_server). For an MCP server, organization_gateway answers why a server is or is not on the Organization Gateway, which is served on the public network only: whether the organization serves the gateway (gateway_available), whether the gateway's rules make the server eligible (server_eligible, with server_reason when not), listed, and next_action. It ignores who is asking: an eligible server still appears to one person only when their access lets them connect (check with get_member_mcp_access; a hosted server's private backing toolset needs access too), they have not hidden it, and their connection approved it, so a server added after a person approved their connection appears once they reconnect, and with Specific tools only when they select at least one of its tools. When the section cannot be read, organization_gateway_unavailable is true and the other settings are still current. External organization admins can inspect an exact gateway: gateway_member_sign_in reports those setup statuses for non-disabled remote and tunneled members they have mcp:read on, not whether a person can connect or has signed in. To inspect a member, use the same project_slug, target_kind mcp_server, and its mcp_id as target_id. The version changes only with the target's network mode or endpoint ID, slug, and domain, not with ingress observations, root selection, or plugin membership. Ingress DNS/status are observations, not proof of client connectivity; endpoints are not necessarily publisher-selected package URLs. Never returns upstream URLs, credentials, tokens, or other secrets.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: externalOnly, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryMCPRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetMCPConnectionSettingsInput) (*mcp.CallToolResult, MCPConnectionSettings, error) {
		return principalToolCall(ctx, mcpConnectionSettingsToolResult, func(principal Principal) (MCPConnectionSettings, error) {
			return service.read(ctx, principal, input)
		})
	})
}

func registerUnavailableMCPConnectionSettingsTool(reg *Registrar) {
	addTool(reg, &mcp.Tool{
		Name:        getMCPConnectionSettingsToolName,
		Title:       "Get MCP Connection Settings",
		Description: "Read the current connection settings for one exact MCP server or gateway in an explicit project. Connection settings are unavailable on this server.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: externalOnly, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryMCPRead}, func(_ context.Context, _ *mcp.CallToolRequest, _ GetMCPConnectionSettingsInput) (*mcp.CallToolResult, featureUnavailableResult, error) {
		result := featureUnavailableResult{Code: unavailableCode, Feature: "mcp_connection_settings", Message: "MCP connection settings are unavailable on this server."}
		content, err := json.Marshal(result)
		if err != nil {
			return nil, featureUnavailableResult{}, fmt.Errorf("encode unavailable connection settings: %w", err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, result, nil
	})
}

func mcpConnectionSettingsToolResult(err error) (*mcp.CallToolResult, bool) {
	var result featureUnavailableResult
	switch {
	case errors.Is(err, ErrMCPConnectionSettingsInvalid):
		result = featureUnavailableResult{Code: "invalid_request", Feature: "mcp_connection_settings", Message: "Provide a project slug, an exact target ID, and target_kind set to mcp_server or gateway."}
	case errors.Is(err, ErrMCPConnectionSettingsNotFound):
		result = featureUnavailableResult{Code: "not_found", Feature: "mcp_connection_settings", Message: "That target is not available in the selected project."}
	case errors.Is(err, ErrUnavailable):
		result = featureUnavailableResult{Code: unavailableCode, Feature: "mcp_connection_settings", Message: "MCP connection settings are temporarily unavailable."}
	default:
		return nil, false
	}
	content, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return nil, false
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, true
}
