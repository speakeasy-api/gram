//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

type GetMCPClientAdmissionToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID       string `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
}

type SetMCPClientAdmissionToolInput struct {
	ProjectSlug                   string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID                         string `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	Mode                          string `json:"mode,omitempty" jsonschema:"which MCP clients that identify themselves with a client ID metadata document may sign in; one of presets, open, or disabled. Omit to leave it unchanged"`
	DynamicClientRegistrationMode string `json:"dynamic_client_registration_mode,omitempty" jsonschema:"whether apps that publish no client ID metadata document may register themselves; enabled or disabled. disabled stops new registrations, and apps that already registered keep working. Omit to leave it unchanged"`
	Confirmed                     bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms this exact setting for this exact MCP server; it takes effect for every app that connects to it"`
}

type MCPClientAdmissionToolOutput struct {
	ProjectSlug                           string   `json:"project_slug"`
	MCPID                                 string   `json:"mcp_id"`
	Mode                                  string   `json:"mode"`
	AllowedModes                          []string `json:"allowed_modes"`
	CustomClientURLs                      []string `json:"custom_client_urls"`
	DynamicClientRegistrationMode         string   `json:"dynamic_client_registration_mode"`
	DynamicClientRegistrationAllowedModes []string `json:"dynamic_client_registration_allowed_modes"`
	LockoutWarning                        string   `json:"lockout_warning,omitempty"`
	Message                               string   `json:"message"`
}

// clientLockoutWarning is relayed when an issuer accepts neither client ID
// metadata documents nor dynamic registration. It names this combination
// only, and says so, because known apps only can also turn apps away.
const clientLockoutWarning = "Client ID metadata documents and dynamic client registration are both off, so no new app can sign in to this MCP server by itself, Speakeasy's assistants included. Apps that already registered keep working. An administrator can still register an app that keeps a client secret from the Connections tab of this MCP server's MCP sign-in page in the AICP dashboard. Other settings, such as known apps only, can turn apps away too."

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
		return "Off: client ID metadata documents are not accepted at all, and the server stops advertising them, so apps register themselves instead when dynamic client registration is enabled."
	case admission.ModeReporting:
		// Not writable, and no default resolves to it any more. Nothing in
		// the application ever stored it either, so only a row carrying the
		// legacy value from a direct database write still reads back as it.
		return "Watching only: every app can sign in, while we record which ones \"known apps only\" would have turned away."
	default:
		return ""
	}
}

// registrationGuidance explains the consequence of each dynamic client
// registration mode in the tool result itself.
func registrationGuidance(mode string) string {
	switch dcr.Mode(mode) {
	case dcr.ModeEnabled:
		return "Self-registration on: an app that publishes no client ID metadata document can register itself with dynamic client registration."
	case dcr.ModeDisabled:
		return "Self-registration off: new apps cannot register themselves. Apps that already registered keep working, and an administrator can revoke any of them."
	default:
		return ""
	}
}

// clientAdmissionGuidance is the result message for an admission state.
func clientAdmissionGuidance(result ClientAdmission) string {
	return modeGuidance(result.Mode) + " " + registrationGuidance(result.DynamicClientRegistrationMode)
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

// registerClientAdmissionTools serves the client access settings of MCP Server
// -> Settings -> Authentication: CIMD admission and dynamic client
// registration. Both tools are connection-less: the registration is
// resolved by user and project, so the managed project assistant reaches the
// same state an external client does.
func registerClientAdmissionTools(reg *Registrar, registrations *RegistrationService) {
	addTool(reg, &mcp.Tool{
		Name:        "get_mcp_client_admission",
		Title:       "See Which Apps Can Sign In",
		Description: "Show which MCP clients are allowed to sign in to one MCP server: the client ID metadata document setting in force now and the settings you can choose, any custom client ID metadata URLs this MCP server allows on top, and whether apps without such a document may register themselves (dynamic client registration). Read this before proposing a change.",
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
		result, err := registrations.GetClientAdmission(ctx, principal, input.ProjectSlug, registrationID)
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		return nil, clientAdmissionToolOutput(input.ProjectSlug, input.MCPID, result, clientAdmissionGuidance(result)), nil
	})

	addTool(reg, &mcp.Tool{
		Name:        "set_mcp_client_admission",
		Title:       "Choose Which Apps Can Sign In",
		Description: "Choose which MCP clients may sign in to one MCP server: set mode (client ID metadata documents), dynamic_client_registration_mode (whether apps may register themselves), or both. Show the user the settings in force now, from get_mcp_client_admission, and what the new ones would mean, ask them to confirm out loud, then call this with confirmed: true. Constraints: \"known apps only\" turns away every app that is not on the list, with no way through — make sure the user accepts that. Turning self-registration off stops new apps from registering; apps that already registered keep working. This tool never accepts or returns credentials, OAuth codes, tokens, or client secrets.",
		Annotations: setMCPClientAdmissionAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input SetMCPClientAdmissionToolInput) (*mcp.CallToolResult, MCPClientAdmissionToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		change := ClientAdmissionChange{Mode: input.Mode, DynamicClientRegistrationMode: input.DynamicClientRegistrationMode}
		if !change.valid() {
			return clientAdmissionErrorTool("invalid_request", "Set mode to one of presets, open, or disabled, dynamic_client_registration_mode to enabled or disabled, or both. Read get_mcp_client_admission for the current settings and do not retry unchanged input."), MCPClientAdmissionToolOutput{}, nil
		}
		if !input.Confirmed {
			return clientAdmissionErrorTool("confirmation_required", "Tell the user which clients the requested settings admit and which they refuse, ask them to explicitly confirm those settings for this MCP, then call this tool again with confirmed: true."), MCPClientAdmissionToolOutput{}, nil
		}
		registrationID, err := registrations.registrationIDForMCP(ctx, principal, input.ProjectSlug, input.MCPID, "set_mcp_client_admission")
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		result, err := registrations.SetClientAdmission(ctx, principal, input.ProjectSlug, registrationID, change)
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		return nil, clientAdmissionToolOutput(input.ProjectSlug, input.MCPID, result, "Client admission is now "+result.Mode+" and dynamic client registration is "+result.DynamicClientRegistrationMode+". "+clientAdmissionGuidance(result)), nil
	})
}

func clientAdmissionToolOutput(projectSlug, mcpID string, result ClientAdmission, message string) MCPClientAdmissionToolOutput {
	lockoutWarning := ""
	if result.LocksOutNewClients() {
		lockoutWarning = clientLockoutWarning
	}
	return MCPClientAdmissionToolOutput{
		ProjectSlug:                           projectSlug,
		MCPID:                                 mcpID,
		Mode:                                  result.Mode,
		AllowedModes:                          result.AllowedModes,
		CustomClientURLs:                      result.CustomClientURLs,
		DynamicClientRegistrationMode:         result.DynamicClientRegistrationMode,
		DynamicClientRegistrationAllowedModes: result.DynamicClientRegistrationAllowedModes,
		LockoutWarning:                        lockoutWarning,
		Message:                               message,
	}
}

func clientAdmissionToolError(err error) (*mcp.CallToolResult, bool) {
	switch {
	case errors.Is(err, ErrClientAdmissionInvalid):
		return clientAdmissionErrorTool("invalid_request", "This MCP server is not fully set up with its own sign-in settings, or something about it changed since you last looked. Read it again with find_mcp or get_mcp; do not retry the same input."), true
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
