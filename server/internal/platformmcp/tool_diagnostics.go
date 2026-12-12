//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func registerDiagnosticsTools(reg *Registrar, diagnostics *DiagnosticsService) {
	addTool(reg, &mcp.Tool{
		Name:        "get_project_overview",
		Title:       "Project Health Overview",
		Description: "Summarize how one project's MCP servers have been behaving over a recent window, as counts: it lists no calls, so to see or list failed calls use search_tool_calls with an outcome filter instead. Start here for how a project or its MCP servers are doing overall; only look further once this names a specific server or failure to investigate. Top servers are attributed to the configured MCP server whenever the name the calling app used can be resolved to one, and then carry its mcp_id for use with get_mcp and the diagnostics tools; a name that cannot be resolved is reported as the app used it, with no mcp_id. Constraints: results are aggregated server-side and carry the window they cover, how fresh the underlying observations are, and whether there were any observations at all.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryProjectRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetProjectOverviewInput) (*mcp.CallToolResult, GetProjectOverviewOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, GetProjectOverviewOutput{}, err
		}
		output, err := diagnostics.GetProjectOverview(ctx, principal, input)
		if err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, GetProjectOverviewOutput{}, nil
			}
			return nil, GetProjectOverviewOutput{}, err
		}
		return nil, output, nil
	})

	addTool(reg, &mcp.Tool{
		Name:        "get_mcp_diagnostics",
		Title:       "Diagnose an MCP Server",
		Description: "Work out why one MCP server is not working, using the mcp_id find_mcp or get_mcp returned. Returns the latest server-side check, this server's tool-call outcomes alongside the organization's for comparison, which apps reported failures, who cannot connect to the server now (attribution.connections, read from the suspected connection problems), and where the fault most likely lies: this platform's configuration, the provider, the app making the calls, or indeterminate. Indeterminate means the evidence does not separate them, and is preferred over a guess. Read attribution.connections.status before the verdict. Most connection failures happen before any tool call, so the tool-call outcomes do not count them; a failed tool call can also be recorded as a connection failure, so the two can overlap. When people have unresolved connection failures and no tool call failed, the reason is people_failing_to_connect; when tool calls also fail, the reason names the call pattern and attribution.connections still reports the people. Either way, follow up with list_connection_problems with this mcp_id and explain_connection_problem. The reason no_failures means only that no tool call failed: when attribution.connections.status is not_checked, its counts were not measured and say nothing about connections, and no_connection_problem_listed does not cover one person's recent failures, which explain_mcp_connection reads. To list a project's failed calls rather than diagnose one server, use search_tool_calls. A gateway ID is not an mcp_id. Constraints: no observations is never evidence that the MCP server is healthy.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryProjectRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetMCPDiagnosticsInput) (*mcp.CallToolResult, GetMCPDiagnosticsOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, GetMCPDiagnosticsOutput{}, err
		}
		output, err := diagnostics.GetMCPDiagnostics(ctx, principal, input)
		if err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, GetMCPDiagnosticsOutput{}, nil
			}
			return nil, GetMCPDiagnosticsOutput{}, err
		}
		return nil, output, nil
	})
}

func registerUnavailableDiagnosticsTools(reg *Registrar) {
	for _, tool := range []struct {
		name        string
		title       string
		description string
	}{
		{"get_project_overview", "Project Health Overview", "Summarize one project's MCP activity and failures. This is not switched on for your organization yet."},
		{"get_mcp_diagnostics", "Diagnose an MCP Server", "Diagnose one MCP server that is not working. This is not switched on for your organization yet."},
	} {
		addTool(reg, &mcp.Tool{
			Name:        tool.name,
			Title:       tool.title,
			Description: tool.description,
			Annotations: readOnlyAnnotations(),
		}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryProjectRead}, unavailableTool("diagnostics"))
	}
}
