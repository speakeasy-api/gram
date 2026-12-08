//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
)

type GetMCPClientAdmissionToolInput struct {
	ProjectSlug           string   `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID                 string   `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	ProposedRedirectHosts []string `json:"proposed_redirect_hosts,omitempty" jsonschema:"preview the impact of this exact replacement OAuth callback host list on the issuer this MCP signs in through; [] previews removing the host restriction; omit to read current settings and registered hosts only"`
}

type SetMCPClientAdmissionToolInput struct {
	ProjectSlug                   string   `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID                         string   `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	Mode                          string   `json:"mode,omitempty" jsonschema:"which MCP clients that identify themselves with a client ID metadata document may sign in; one of presets, open, or disabled; omit to leave unchanged"`
	DynamicClientRegistrationMode string   `json:"dynamic_client_registration_mode,omitempty" jsonschema:"whether apps that publish no client ID metadata document may register themselves; enabled or disabled. disabled stops new registrations, and apps that already registered keep working; omit to leave unchanged"`
	AllowedRedirectHosts          []string `json:"allowed_redirect_hosts,omitempty" jsonschema:"replace the OAuth callback host allowlist with these exact hostnames or IP addresses, no scheme, port, path, or wildcard; [] removes the restriction; omit to leave unchanged"`
	RedirectHostReviewToken       string   `json:"redirect_host_review_token,omitempty" jsonschema:"required with allowed_redirect_hosts including []; use the review_token from get_mcp_client_admission preview for this exact MCP and proposed host list"`
	Confirmed                     bool     `json:"confirmed" jsonschema:"set true only after the user explicitly confirms these exact settings for this exact MCP server; it takes effect for every app that connects to it"`
}

type MCPClientAdmissionToolOutput struct {
	ProjectSlug                           string                      `json:"project_slug"`
	MCPID                                 string                      `json:"mcp_id"`
	Mode                                  string                      `json:"mode"`
	AllowedModes                          []string                    `json:"allowed_modes"`
	CustomClientURLs                      *[]string                   `json:"custom_client_urls,omitempty" jsonschema:"custom client ID metadata URLs the issuer admits; omitted when the caller cannot read the issuer (project read for a project issuer, organization read for an organization-managed one)"`
	DynamicClientRegistrationMode         string                      `json:"dynamic_client_registration_mode"`
	DynamicClientRegistrationAllowedModes []string                    `json:"dynamic_client_registration_allowed_modes"`
	AllowedRedirectHosts                  *[]string                   `json:"allowed_redirect_hosts,omitempty" jsonschema:"the issuer’s allowed OAuth callback hosts; an empty list means no extra host restriction; omitted when the caller cannot read the issuer (project read for a project issuer, organization read for an organization-managed one)"`
	RegisteredRedirectClients             *[]RegisteredRedirectClient `json:"registered_redirect_clients,omitempty" jsonschema:"credential-free registered callback hosts by client, across every server that signs in through the issuer; omitted when the caller cannot read the issuer or registered_redirect_clients_omitted says why"`
	RegisteredRedirectClientsOmitted      string                      `json:"registered_redirect_clients_omitted,omitempty" jsonschema:"why registered_redirect_clients is left out; when set, host changes cannot be previewed or applied here"`
	RedirectHostPreview                   *RedirectHostPreview        `json:"redirect_host_preview,omitempty" jsonschema:"normalized proposed hosts, affected registrations and a review token for the confirmed write"`
	IssuerSharing                         *IssuerSharing              `json:"issuer_sharing,omitempty" jsonschema:"what else signs in through the same issuer: other_mcp_servers counts other MCP servers and gateways, organization_gateway is true when the organization gateway and its project routes use it; every change here applies to them too, so tell the user before they confirm; omitted when the caller cannot read the issuer"`
	LockoutWarning                        string                      `json:"lockout_warning,omitempty"`
	Message                               string                      `json:"message"`
}

// clientLockoutWarning is relayed when an issuer accepts neither client ID
// metadata documents nor dynamic registration. It names this combination
// only, and says so, because known apps only can also turn apps away.
const clientLockoutWarning = "Client ID metadata documents and dynamic client registration are both off, so no new app can sign in to this MCP server by itself, Speakeasy's assistants included. Apps that already registered keep working. An administrator can still register an app that keeps a client secret from the Connections tab of its MCP Sign-in page in the AICP dashboard. Other settings, such as known apps only, can turn apps away too."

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

// registerClientAdmissionTools serves client admission on MCP Server -> Settings
// -> Authentication: CIMD admission, dynamic client registration and OAuth
// callback hosts. Both tools are connection-less: the registration is
// resolved by user and project, so the managed project assistant reaches the
// same state an external client does.
func registerClientAdmissionTools(reg *Registrar, registrations *RegistrationService, checkProject clientAdmissionProjectCheck) {
	addTool(reg, &mcp.Tool{
		Name:        "get_mcp_client_admission",
		Title:       "See Which Apps Can Sign In",
		Description: "Show which MCP clients are allowed to sign in to one MCP server: the client ID metadata document setting in force now and the settings you can choose, any custom client ID metadata URLs, whether apps without such a document may register themselves (dynamic client registration), and any issuer-level OAuth callback host restriction. Show registered callback hosts by client, and what else signs in through the same issuer and so shares these settings: other MCP servers and the organization gateway. Pass proposed_redirect_hosts to preview which stored callbacks a proposed replacement would block and obtain the review token required to apply it; the preview's note says what it does not check. This tool does not change settings.",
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
		return nil, clientAdmissionToolOutput(input.ProjectSlug, input.MCPID, result, clientAdmissionGuidance(result)), nil
	})

	addTool(reg, &mcp.Tool{
		Name:        "set_mcp_client_admission",
		Title:       "Choose Which Apps Can Sign In",
		Description: "Change which MCP clients may sign in to one MCP server: set mode (client ID metadata documents), dynamic_client_registration_mode (whether apps may register themselves), the hosts that can receive OAuth callbacks, or any combination. These settings belong to the issuer the server signs in through: when get_mcp_client_admission reports issuer_sharing with other servers or the organization gateway, tell the user the change also applies to them, for a change of modes as well as hosts. For a host change, first call get_mcp_client_admission with the proposed hosts, show the user the current settings, exact changes, affected callbacks and the preview's note, then obtain explicit confirmation. Apply the same hosts with the returned redirect_host_preview.review_token as redirect_host_review_token and confirmed: true. For a change of modes only, read the current settings and ask for explicit confirmation; no review token is required. A nonempty host list blocks OAuth callbacks to all other hosts and callbacks without a web hostname, including native app schemes. An empty list removes this extra host restriction, while normal OAuth redirect URI rules still apply. Constraints: \"known apps only\" turns away every app that is not on the list, with no way through — make sure the user accepts that. Turning self-registration off stops new apps from registering; apps that already registered keep working. This tool never accepts or returns credentials, OAuth codes, tokens, or client secrets.",
		Annotations: setMCPClientAdmissionAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input SetMCPClientAdmissionToolInput) (*mcp.CallToolResult, MCPClientAdmissionToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		change := ClientAdmissionChange{
			Mode:                          input.Mode,
			DynamicClientRegistrationMode: input.DynamicClientRegistrationMode,
			AllowedRedirectHosts:          input.AllowedRedirectHosts,
			RedirectHostReviewToken:       input.RedirectHostReviewToken,
		}
		if !change.valid() {
			return clientAdmissionErrorTool("invalid_request", "Provide mode (presets, open, or disabled), dynamic_client_registration_mode (enabled or disabled), allowed_redirect_hosts, or a combination. Read get_mcp_client_admission for the current settings and do not retry unchanged input."), MCPClientAdmissionToolOutput{}, nil
		}
		if _, err := oauthwire.NormalizeRedirectHosts(input.AllowedRedirectHosts); err != nil {
			return clientAdmissionErrorTool("invalid_request", err.Error()), MCPClientAdmissionToolOutput{}, nil
		}
		if !input.Confirmed {
			return clientAdmissionErrorTool("confirmation_required", unconfirmedClientAdmissionGuidance(change)), MCPClientAdmissionToolOutput{}, nil
		}
		if change.AllowedRedirectHosts != nil && change.RedirectHostReviewToken == "" {
			return clientAdmissionErrorTool("redirect_host_review_required", hostChangeReviewGuidance(change)), MCPClientAdmissionToolOutput{}, nil
		}
		registrationID, err := registrations.registrationIDForMCP(ctx, principal, input.ProjectSlug, input.MCPID, "set_mcp_client_admission")
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		result, err := registrations.SetClientAdmission(ctx, principal, input.ProjectSlug, registrationID, change, checkProject)
		if errors.Is(err, ErrClientAdmissionStaleReview) {
			return clientAdmissionErrorTool("redirect_host_review_required", hostChangeReviewGuidance(change)), MCPClientAdmissionToolOutput{}, nil
		}
		if err != nil {
			if toolResult, ok := clientAdmissionToolError(err); ok {
				return toolResult, MCPClientAdmissionToolOutput{}, nil
			}
			return nil, MCPClientAdmissionToolOutput{}, err
		}
		return nil, clientAdmissionToolOutput(input.ProjectSlug, input.MCPID, result, "Client admission settings updated. "+clientAdmissionGuidance(result)), nil
	})
}

// unconfirmedClientAdmissionGuidance says how to reach an approved write. A
// host change, alone or with a mode, is approved from its preview, so the
// caller is sent there first; a change of modes only needs no preview.
func unconfirmedClientAdmissionGuidance(change ClientAdmissionChange) string {
	if change.AllowedRedirectHosts == nil {
		return "Nothing was changed. Tell the user " + modeChangeReview(change) + ", and what else signs in through this MCP's issuer (issuer_sharing in its current settings), since the change applies to all of it. Ask them to explicitly confirm those settings, then call this tool again with confirmed: true."
	}
	return hostChangeReviewGuidance(change)
}

// hostChangeReviewGuidance sends a host change, and any mode change made with
// it, back through a fresh review of the whole write. It serves a missing,
// stale or unconfirmed review alike.
func hostChangeReviewGuidance(change ClientAdmissionChange) string {
	modeReview, modeRetry := "", ""
	if review := modeChangeReview(change); review != "" {
		modeReview = ", " + review
		switch {
		case change.Mode != "" && change.DynamicClientRegistrationMode != "":
			modeRetry = ", including mode and dynamic_client_registration_mode only if the user confirmed them"
		case change.Mode != "":
			modeRetry = ", including mode only if the user confirmed it"
		default:
			modeRetry = ", including dynamic_client_registration_mode only if the user confirmed it"
		}
	}
	return "Nothing was changed. Call get_mcp_client_admission with proposed_redirect_hosts set to exactly these hosts. Show the user the current settings, the exact changes, the affected callbacks, the preview's note and what else shares the issuer (issuer_sharing)" + modeReview + ", and get explicit confirmation of the whole change. Then call this tool again with confirmed: true, the preview's proposed_hosts as allowed_redirect_hosts (an explicit [] removes the restriction), and its review_token as redirect_host_review_token" + modeRetry + "."
}

// modeChangeReview names what the user must hear about each mode the change
// sets, or "" when it sets none.
func modeChangeReview(change ClientAdmissionChange) string {
	var parts []string
	if change.Mode != "" {
		parts = append(parts, "which clients "+change.Mode+" admits and which it refuses")
	}
	if change.DynamicClientRegistrationMode != "" {
		parts = append(parts, "what setting dynamic client registration to "+change.DynamicClientRegistrationMode+" means for apps that register themselves, and that apps already registered keep working")
	}
	return strings.Join(parts, ", and ")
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
		CustomClientURLs:                      customClientURLsOutput(result.CustomClientURLs),
		DynamicClientRegistrationMode:         result.DynamicClientRegistrationMode,
		DynamicClientRegistrationAllowedModes: result.DynamicClientRegistrationAllowedModes,
		AllowedRedirectHosts:                  result.AllowedRedirectHosts,
		RegisteredRedirectClients:             result.RegisteredRedirectClients,
		RegisteredRedirectClientsOmitted:      result.RegisteredRedirectClientsOmitted,
		RedirectHostPreview:                   result.RedirectHostPreview,
		IssuerSharing:                         result.Sharing,
		LockoutWarning:                        lockoutWarning,
		Message:                               message,
	}
}

// customClientURLsOutput omits the URLs a caller may not read, which the
// service reports as nil, rather than showing an empty list.
func customClientURLsOutput(urls []string) *[]string {
	if urls == nil {
		return nil
	}
	return &urls
}

func clientAdmissionToolError(err error) (*mcp.CallToolResult, bool) {
	switch {
	case errors.Is(err, ErrClientAdmissionInvalid):
		return clientAdmissionErrorTool("invalid_request", "This MCP server is not fully set up with its own sign-in settings, or something about it changed since you last looked. Read it again with find_mcp or get_mcp; do not retry the same input."), true
	case errors.Is(err, ErrForbidden):
		return clientAdmissionErrorTool("forbidden", "You do not have the required access to this MCP server's sign-in issuer. A project issuer needs project access; an organization-managed issuer needs organization read to view and organization administration to change. Nothing was changed."), true
	case errors.Is(err, ErrClientAdmissionStaleReview):
		return clientAdmissionErrorTool("redirect_host_review_required", hostChangeReviewGuidance(ClientAdmissionChange{})), true
	case errors.Is(err, ErrClientAdmissionInventoryTooLarge):
		return clientAdmissionErrorTool("redirect_host_inventory_too_large", "Nothing was changed. "+redirectInventoryOmittedTooLarge), true
	case errors.Is(err, ErrClientAdmissionNoIssuer):
		return clientAdmissionErrorTool("invalid_request", "This MCP server does not sign in through an MCP Sign-In issuer, so it has no client admission settings. Nothing was changed."), true
	case errors.Is(err, ErrClientAdmissionInventoryIncomplete):
		return clientAdmissionErrorTool("redirect_host_inventory_incomplete", "Nothing was changed. "+redirectInventoryOmittedIncomplete), true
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
