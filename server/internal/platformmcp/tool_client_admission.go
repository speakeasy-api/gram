//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
)

type GetMCPClientAdmissionToolInput struct {
	ProjectSlug           string   `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID                 string   `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	ProposedRedirectHosts []string `json:"proposed_redirect_hosts,omitempty" jsonschema:"preview the impact of this exact replacement OAuth callback host list on a dedicated project issuer; [] previews removing the host restriction; omit to read current settings and registered hosts only"`
}

type SetMCPClientAdmissionToolInput struct {
	ProjectSlug             string   `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID                   string   `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	Mode                    string   `json:"mode,omitempty" jsonschema:"which MCP clients that identify themselves with a client ID metadata document may sign in; one of presets, open, or disabled; omit to leave unchanged"`
	AllowedRedirectHosts    []string `json:"allowed_redirect_hosts,omitempty" jsonschema:"replace the OAuth callback host allowlist with these exact hostnames or IP addresses, no scheme, port, path, or wildcard; [] removes the restriction; omit to leave unchanged"`
	RedirectHostReviewToken string   `json:"redirect_host_review_token,omitempty" jsonschema:"required with allowed_redirect_hosts including []; use the review_token from get_mcp_client_admission preview for this exact MCP and proposed host list"`
	Confirmed               bool     `json:"confirmed" jsonschema:"set true only after the user explicitly confirms these exact settings for this exact MCP server; it takes effect for every app that connects to it"`
}

type MCPClientAdmissionToolOutput struct {
	ProjectSlug                      string                      `json:"project_slug"`
	MCPID                            string                      `json:"mcp_id"`
	Mode                             string                      `json:"mode"`
	AllowedModes                     []string                    `json:"allowed_modes"`
	CustomClientURLs                 []string                    `json:"custom_client_urls"`
	AllowedRedirectHosts             *[]string                   `json:"allowed_redirect_hosts,omitempty" jsonschema:"the issuer’s allowed OAuth callback hosts; an empty list means no extra host restriction; omitted when the caller cannot read the project"`
	RegisteredRedirectClients        *[]RegisteredRedirectClient `json:"registered_redirect_clients,omitempty" jsonschema:"credential-free registered callback hosts by client; omitted unless this MCP has a dedicated project issuer"`
	RegisteredRedirectClientsOmitted string                      `json:"registered_redirect_clients_omitted,omitempty" jsonschema:"why registered_redirect_clients is left out; when set, host changes cannot be previewed or applied here"`
	RedirectHostPreview              *RedirectHostPreview        `json:"redirect_host_preview,omitempty" jsonschema:"normalized proposed hosts, affected registrations and a review token for the confirmed write"`
	Message                          string                      `json:"message"`
}

type clientAdmissionErrorResult struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// modeGuidance explains the consequence of each mode in the tool result itself,
// so an agent presenting a choice does not have to guess what it is proposing.
func modeGuidance(mode string) string {
	switch admission.Mode(mode) {
	case admission.ModePresets:
		return "Known apps only: the reviewed list of apps, plus any custom client ID metadata URLs you add for this MCP server. Every other app is turned away when it tries to sign in, with no way through."
	case admission.ModeOpen:
		return "Open: any app with a valid client ID metadata document can sign in. The document is still checked."
	case admission.ModeDisabled:
		return "Off: client ID metadata documents are not accepted at all, and the server stops advertising them, so apps use dynamic client registration instead."
	case admission.ModeReporting:
		// Not writable, and no default resolves to it any more. Nothing in
		// the application ever stored it either, so only a row carrying the
		// legacy value from a direct database write still reads back as it.
		return "Watching only: every app can sign in, while we record which ones \"known apps only\" would have turned away."
	default:
		return ""
	}
}

func registerUnavailableClientAdmissionTools(reg *Registrar) {
	addTool(reg, &mcp.Tool{
		Name:        "get_mcp_client_admission",
		Title:       "See Which Apps Can Sign In",
		Description: "Show which apps can sign in to an MCP server. This is not switched on for your organization yet.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, unavailableTool("client_admission"))
	addTool(reg, &mcp.Tool{
		Name:        "set_mcp_client_admission",
		Title:       "Choose Which Apps Can Sign In",
		Description: "Choose which apps can sign in to an MCP server. This is not switched on for your organization yet.",
		Annotations: setMCPClientAdmissionAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, unavailableTool("client_admission"))
}

// Choosing a narrower setting stops apps that could sign in before.
func setMCPClientAdmissionAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(true, true, false)
}

// registerClientAdmissionTools serves client admission on MCP Server -> Settings
// -> Authentication. Both tools are connection-less: the registration is
// resolved by user and project, so the managed project assistant reaches the
// same state an external client does.
func registerClientAdmissionTools(reg *Registrar, registrations *RegistrationService, checkProject clientAdmissionProjectCheck) {
	addTool(reg, &mcp.Tool{
		Name:        "get_mcp_client_admission",
		Title:       "See Which Apps Can Sign In",
		Description: "Show which MCP clients are allowed to sign in to one MCP server: the setting in force now, the settings you can choose, any custom client ID metadata URLs, and any issuer-level OAuth callback host restriction. For a dedicated project issuer, show registered callback hosts by client. Pass proposed_redirect_hosts to preview which stored callbacks a proposed replacement would block and obtain the review token required to apply it; the preview's note says what it does not check. This tool does not change settings.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetMCPClientAdmissionToolInput) (*mcp.CallToolResult, MCPClientAdmissionToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		registrationID, err := registrations.registrationIDForMCP(ctx, principal, input.ProjectSlug, input.MCPID, "get_mcp_client_admission")
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		if _, err := oauthwire.NormalizeRedirectHosts(input.ProposedRedirectHosts); err != nil {
			return clientAdmissionErrorTool("invalid_request", err.Error()), MCPClientAdmissionToolOutput{}, nil
		}
		result, err := registrations.GetClientAdmission(ctx, principal, input.ProjectSlug, registrationID, input.ProposedRedirectHosts, checkProject)
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		return nil, clientAdmissionToolOutput(input.ProjectSlug, input.MCPID, result, modeGuidance(result.Mode)), nil
	})

	addTool(reg, &mcp.Tool{
		Name:        "set_mcp_client_admission",
		Title:       "Choose Which Apps Can Sign In",
		Description: "Change which MCP clients may sign in to one MCP server, restrict which hosts can receive OAuth callbacks, or both. OAuth callback hosts can only be changed here for a dedicated project issuer. For a host change, first call get_mcp_client_admission with the proposed hosts, show the user the current settings, exact changes, affected callbacks and the preview's note, then obtain explicit confirmation. Apply the same hosts with the returned redirect_host_preview.review_token as redirect_host_review_token and confirmed: true. For a mode-only change, read the current mode and ask for explicit confirmation; no review token is required. A nonempty host list blocks OAuth callbacks to all other hosts and callbacks without a web hostname, including native app schemes. An empty list removes this extra host restriction, while normal OAuth redirect URI rules still apply. Constraints: \"known apps only\" turns away every app that is not on the list, with no way through — make sure the user accepts that. This tool never accepts or returns credentials, OAuth codes, tokens, or client secrets.",
		Annotations: setMCPClientAdmissionAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input SetMCPClientAdmissionToolInput) (*mcp.CallToolResult, MCPClientAdmissionToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		if input.Mode == "" && input.AllowedRedirectHosts == nil {
			return clientAdmissionErrorTool("invalid_request", "Provide mode, allowed_redirect_hosts, or both. Read get_mcp_client_admission for the current settings."), MCPClientAdmissionToolOutput{}, nil
		}
		if input.Mode != "" && !admission.IsValidMode(input.Mode) {
			return clientAdmissionErrorTool("invalid_request", "mode must be one of presets, open, or disabled. Read get_mcp_client_admission for the current mode and do not retry unchanged input."), MCPClientAdmissionToolOutput{}, nil
		}
		if _, err := oauthwire.NormalizeRedirectHosts(input.AllowedRedirectHosts); err != nil {
			return clientAdmissionErrorTool("invalid_request", err.Error()), MCPClientAdmissionToolOutput{}, nil
		}
		if !input.Confirmed {
			return clientAdmissionErrorTool("confirmation_required", unconfirmedClientAdmissionGuidance(input.Mode, input.AllowedRedirectHosts != nil)), MCPClientAdmissionToolOutput{}, nil
		}
		if input.AllowedRedirectHosts != nil && input.RedirectHostReviewToken == "" {
			return clientAdmissionErrorTool("redirect_host_review_required", hostChangeReviewGuidance(input.Mode)), MCPClientAdmissionToolOutput{}, nil
		}
		registrationID, err := registrations.registrationIDForMCP(ctx, principal, input.ProjectSlug, input.MCPID, "set_mcp_client_admission")
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		result, err := registrations.SetClientAdmission(ctx, principal, input.ProjectSlug, registrationID, input.Mode, input.AllowedRedirectHosts, input.RedirectHostReviewToken, checkProject)
		if errors.Is(err, ErrClientAdmissionStaleReview) {
			return clientAdmissionErrorTool("redirect_host_review_required", hostChangeReviewGuidance(input.Mode)), MCPClientAdmissionToolOutput{}, nil
		}
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		return nil, clientAdmissionToolOutput(input.ProjectSlug, input.MCPID, result, "Client admission settings updated. "+modeGuidance(result.Mode)), nil
	})
}

// unconfirmedClientAdmissionGuidance says how to reach an approved write. A
// host change, alone or with a mode, is approved from its preview, so the
// caller is sent there first; a mode-only change needs no preview.
func unconfirmedClientAdmissionGuidance(mode string, hosts bool) string {
	if !hosts {
		return "Nothing was changed. Tell the user which clients " + mode + " admits and which it refuses, ask them to explicitly confirm that mode for this MCP, then call this tool again with confirmed: true."
	}
	return hostChangeReviewGuidance(mode)
}

// hostChangeReviewGuidance sends a host change, and any mode change made with
// it, back through a fresh review of the whole write. It serves a missing,
// stale or unconfirmed review alike.
func hostChangeReviewGuidance(mode string) string {
	modeReview, modeRetry := "", ""
	if mode != "" {
		modeReview = ", which clients " + mode + " admits and which it refuses"
		modeRetry = ", including mode only if the user confirmed it"
	}
	return "Nothing was changed. Call get_mcp_client_admission with proposed_redirect_hosts set to exactly these hosts. Show the user the current settings, the exact changes, the affected callbacks and the preview's note" + modeReview + ", and get explicit confirmation of the whole change. Then call this tool again with confirmed: true, the preview's proposed_hosts as allowed_redirect_hosts (an explicit [] removes the restriction), and its review_token as redirect_host_review_token" + modeRetry + "."
}

func clientAdmissionToolOutput(projectSlug, mcpID string, result ClientAdmission, message string) MCPClientAdmissionToolOutput {
	return MCPClientAdmissionToolOutput{
		ProjectSlug:                      projectSlug,
		MCPID:                            mcpID,
		Mode:                             result.Mode,
		AllowedModes:                     result.AllowedModes,
		CustomClientURLs:                 result.CustomClientURLs,
		AllowedRedirectHosts:             result.AllowedRedirectHosts,
		RegisteredRedirectClients:        result.RegisteredRedirectClients,
		RegisteredRedirectClientsOmitted: result.RegisteredRedirectClientsOmitted,
		RedirectHostPreview:              result.RedirectHostPreview,
		Message:                          message,
	}
}

func clientAdmissionToolError(err error) (*mcp.CallToolResult, bool) {
	switch {
	case errors.Is(err, ErrClientAdmissionInvalid):
		return clientAdmissionErrorTool("invalid_request", "This MCP server is not fully set up with its own sign-in settings, or something about it changed since you last looked. Read it again with find_mcp or get_mcp; do not retry the same input."), true
	case errors.Is(err, ErrForbidden):
		return clientAdmissionErrorTool("forbidden", "You do not have the required access to OAuth callback settings in this project."), true
	case errors.Is(err, ErrClientAdmissionStaleReview):
		return clientAdmissionErrorTool("redirect_host_review_required", hostChangeReviewGuidance("")), true
	case errors.Is(err, ErrClientAdmissionInventoryTooLarge):
		return clientAdmissionErrorTool("redirect_host_inventory_too_large", "Nothing was changed. "+redirectInventoryOmittedTooLarge), true
	case errors.Is(err, ErrClientAdmissionSharedIssuer):
		return clientAdmissionErrorTool("invalid_request", "This MCP server does not have a dedicated project issuer. Manage its OAuth callback hosts in the issuer settings instead; nothing was changed."), true
	case errors.Is(err, ErrClientAdmissionUnavailable):
		return clientAdmissionErrorTool(unavailableCode, "This setting is temporarily unavailable, and nothing was changed. Try again later, or use the MCP server's Authentication settings page."), true
	default:
		return operationBudgetToolResult(err)
	}
}

func clientAdmissionErrorTool(code, message string) *mcp.CallToolResult {
	content, err := json.Marshal(clientAdmissionErrorResult{Code: code, Message: message})
	if err != nil {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: message}}, IsError: true}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}
}
