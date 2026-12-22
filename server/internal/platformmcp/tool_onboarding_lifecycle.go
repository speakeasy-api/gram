//nolint:exhaustruct_v5,wrapcheck // MCP SDK manifests use optional zero values and preserve bounded typed errors.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type AttachPlatformMCPIdentityProviderToolInput struct {
	ProjectSlug string `json:"project_slug,omitempty" jsonschema:"the project's slug, as list_projects returns it; omit it to use the organization's Default project"`
	MCPID       string `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	Confirmed   bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms connecting this MCP server to its advertised Authorization Server; never include credentials, client secrets, OAuth codes, or tokens"`
}

type AttachPlatformMCPIdentityProviderToolOutput struct {
	ProjectSlug      string `json:"project_slug"`
	MCPID            string `json:"mcp_id"`
	Attached         bool   `json:"attached"`
	ProviderURL      string `json:"provider_url,omitempty"`
	NextAction       string `json:"next_action"`
	Message          string `json:"message"`
	AuthorizationURL string `json:"authorization_url,omitempty"`
}

type identityProviderAttachmentErrorResult struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Attaching an authorization server discovers its metadata and
// registers a client with it, so it reaches hosts outside Speakeasy.
func identityProviderAttachmentAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(false, false, true)
}

func registerUnavailableIdentityProviderTool(reg *Registrar) {
	addTool(reg, &mcp.Tool{
		Name:        "attach_platform_mcp_identity_provider",
		Title:       "Connect Sign-In for an MCP Server",
		Description: "Connect one MCP server to the Authorization Server it advertises. This is not switched on for your organization yet.",
		Annotations: identityProviderAttachmentAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeDefaultable}, unavailableTool("identity_provider_attachment"))
}

func registerIdentityProviderTool(reg *Registrar, registrations *RegistrationService) {
	addTool(reg, &mcp.Tool{
		Name:        "attach_platform_mcp_identity_provider",
		Title:       "Connect Sign-In for an MCP Server",
		Description: "Connect one MCP server to the Authorization Server it advertises, so people can sign in to it. Without a project named it acts on the organization's default project; project_slug in the result names it. Get explicit user confirmation before calling. It reads the Authorization Server metadata from the stored MCP source. It recognizes a User Identity client already offered on this server or tries to register a new one. If automatic setup reports a conflict, configure the User Identity offer explicitly and retry. It may return non-secret Authorization Server URLs but never accepts or returns credentials, OAuth codes, tokens, client secrets, passwords, or API keys. On success, present authorization_url as a clickable link at once and tell the user to open it and use Connect or Authorize.",
		Annotations: identityProviderAttachmentAnnotations(),
		Meta:        cardToolMeta(),
	}, ToolMeta{
		Authorization: ExternalAuthorizationOrgAdmin,
		// Connection-less: the registration is resolved by user and project,
		// the operation is serialised per user, and the authorization step the
		// result hands back is a dashboard URL the user opens under their own
		// session. Nothing here needs the caller's OAuth connection.
		Audiences: bothAudiences, ProjectScope: ProjectScopeDefaultable,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input AttachPlatformMCPIdentityProviderToolInput) (*mcp.CallToolResult, AttachPlatformMCPIdentityProviderToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, AttachPlatformMCPIdentityProviderToolOutput{}, err
		}
		if input.MCPID == "" {
			return nil, AttachPlatformMCPIdentityProviderToolOutput{}, errIdentityProviderAttachmentMissingMCP
		}
		if !input.Confirmed {
			content, marshalErr := json.Marshal(identityProviderAttachmentErrorResult{Code: "confirmation_required", Message: "Ask the user to confirm out loud that this MCP server may be connected to the Authorization Server it advertises, then call this tool again with confirmed: true."})
			if marshalErr != nil {
				return nil, AttachPlatformMCPIdentityProviderToolOutput{}, marshalErr
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, AttachPlatformMCPIdentityProviderToolOutput{}, nil
		}
		input.ProjectSlug, err = projectSlugOrDefault(ctx, registrations.store, principal.OrganizationID, input.ProjectSlug)
		if err != nil {
			if errors.Is(err, ErrDefaultProjectNotFound) {
				result, _ := operationBudgetToolResult(err)
				return result, AttachPlatformMCPIdentityProviderToolOutput{}, nil
			}
			return identityProviderAttachmentUnavailableResult()
		}

		mcpID, err := registrations.mcpServerIDForTool(ctx, principal, input.ProjectSlug, input.MCPID, "attach_platform_mcp_identity_provider", true)
		if err != nil {
			if result, ok := operationBudgetToolResult(err); ok {
				return result, AttachPlatformMCPIdentityProviderToolOutput{}, nil
			}
			return identityProviderAttachmentUnavailableResult()
		}
		attachment, err := registrations.AttachDefaultIdentityProvider(ctx, principal, input.ProjectSlug, mcpID)
		if err != nil {
			if result, ok := identityProviderAttachmentError(err); ok {
				return result, AttachPlatformMCPIdentityProviderToolOutput{}, nil
			}
			return identityProviderAttachmentUnavailableResult()
		}
		authorization, err := registrations.DashboardAuthorization(ctx, principal, input.ProjectSlug, mcpID)
		if err != nil {
			return identityProviderAttachmentAuthorizationUnavailableResult()
		}
		return cardResult(signInCard(authorization.ServerName, authorization.Logo, authorization.URL)), identityProviderAttachmentOutput(input.ProjectSlug, input.MCPID, attachment, authorization.URL), nil
	})
}

func identityProviderAttachmentOutput(projectSlug, mcpID string, attachment CatalogIdentityProviderAttachmentResult, authorizationURL string) AttachPlatformMCPIdentityProviderToolOutput {
	return AttachPlatformMCPIdentityProviderToolOutput{ProjectSlug: projectSlug, MCPID: mcpID, Attached: attachment.Attached, ProviderURL: attachment.ProviderURL, NextAction: "open_authorization_url", Message: "This MCP server is now connected to its Authorization Server. Open this link to authorize it: " + authorizationURL + ". Use Connect or Authorize there, then check the MCP server again.", AuthorizationURL: authorizationURL}
}

func identityProviderAttachmentUnavailableResult() (*mcp.CallToolResult, AttachPlatformMCPIdentityProviderToolOutput, error) {
	content, err := json.Marshal(identityProviderAttachmentErrorResult{Code: unavailableCode, Message: "Connecting the Authorization Server automatically is temporarily unavailable, and nothing was changed. Try again later, or set it up on the Authentication settings page."})
	if err != nil {
		return nil, AttachPlatformMCPIdentityProviderToolOutput{}, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, AttachPlatformMCPIdentityProviderToolOutput{}, nil
}

func identityProviderAttachmentAuthorizationUnavailableResult() (*mcp.CallToolResult, AttachPlatformMCPIdentityProviderToolOutput, error) {
	content, err := json.Marshal(identityProviderAttachmentErrorResult{Code: "identity_provider_attached_authorization_url_unavailable", Message: "This MCP server is connected to its Authorization Server, but the authorization link could not be created. Open the MCP server's page in the dashboard, use Connect or Authorize, then check it again."})
	if err != nil {
		return nil, AttachPlatformMCPIdentityProviderToolOutput{}, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, AttachPlatformMCPIdentityProviderToolOutput{}, nil
}

func identityProviderAttachmentError(err error) (*mcp.CallToolResult, bool) {
	var result identityProviderAttachmentErrorResult
	switch {
	case errors.Is(err, ErrIdentityProviderAttachmentUnsupported):
		result = identityProviderAttachmentErrorResult{Code: "automatic_identity_provider_attachment_unsupported", Message: "This MCP server's Authorization Server could not be set up automatically, so nothing was changed: either the server does not advertise exactly one Authorization Server with the OAuth metadata and automatic client registration (dynamic client registration or a client ID metadata document) this needs, or that Authorization Server refused the registration. Explain that to the user and ask how they want to proceed."}
	case errors.Is(err, ErrIdentityProviderAttachmentConflict):
		result = identityProviderAttachmentErrorResult{Code: "identity_provider_attachment_conflict", Message: "The server or its Authorization Server configuration changed, or the existing OAuth client is not offered on this server. No attachment was made. Check this exact server and configure its User Identity offer before retrying."}
	case errors.Is(err, ErrIdentityProviderAttachmentUnavailable), errors.Is(err, ErrRegistrationUnavailable), errors.Is(err, ErrOperationRateLimited), errors.Is(err, ErrOperationBudgetUnavailable):
		return nil, false
	default:
		return nil, false
	}
	content, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return nil, false
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, true
}

var errIdentityProviderAttachmentMissingMCP = errors.New("attach identity provider: mcp_id is required")
