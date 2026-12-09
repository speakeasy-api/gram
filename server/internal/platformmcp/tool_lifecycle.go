//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GetSetupHandoffToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID       string `json:"mcp_id" jsonschema:"MCP server ID from find_mcp or get_mcp, or the mcp_id setup returned"`
	// Accepted so skills installed before these inputs were retired keep
	// working; the saved setup decides the target.
	ProviderKey string `json:"provider_key,omitempty" jsonschema:"deprecated and ignored; omit"`
	CatalogRef  string `json:"catalog_ref,omitempty" jsonschema:"deprecated and ignored; omit"`
}

type GetSetupHandoffToolOutput struct {
	MCPID    string `json:"mcp_id"`
	SetupURL string `json:"setup_url"`
	Intent   string `json:"intent"`
}

func registerSetupHandoffTool(reg *Registrar, registrations *RegistrationService) {
	addTool(reg, &mcp.Tool{
		Name:        "get_setup_handoff",
		Title:       "Open Setup in the Dashboard",
		Description: "Get the dashboard settings URL where the rest of an MCP server's setup is finished — its source and its authentication. Works for catalogue entries and user-supplied remote MCP servers.",
		Annotations: setupHandoffAnnotations(),
	}, ToolMeta{
		Authorization: ExternalAuthorizationOrgAdmin,
		// The dashboard completes setup under its own session, so a
		// connection-less caller gets the same link as a connected one.
		Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetSetupHandoffToolInput) (*mcp.CallToolResult, GetSetupHandoffToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, GetSetupHandoffToolOutput{}, err
		}
		registrationID, err := registrations.registrationIDForMCP(ctx, principal, input.ProjectSlug, input.MCPID, "get_setup_handoff")
		if err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, GetSetupHandoffToolOutput{}, nil
			}
			return nil, GetSetupHandoffToolOutput{}, err
		}
		if err := registrations.budgets.Handoff.Allow(ctx, principal); err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, GetSetupHandoffToolOutput{}, nil
			}
			return nil, GetSetupHandoffToolOutput{}, err
		}
		setupURL, err := registrations.DashboardSetupURL(ctx, principal, DashboardSetupURLInput{ProjectSlug: input.ProjectSlug, RegistrationID: registrationID, NextAction: ""})
		if err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, GetSetupHandoffToolOutput{}, nil
			}
			return nil, GetSetupHandoffToolOutput{}, err
		}
		return nil, GetSetupHandoffToolOutput{
			MCPID:    input.MCPID,
			SetupURL: setupURL,
			Intent:   "dashboard_source_settings",
		}, nil
	})
}
