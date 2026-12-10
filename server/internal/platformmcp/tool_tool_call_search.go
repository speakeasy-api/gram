//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// searchToolCallsMeta is shared by the live tool and its stub. Every member is
// admitted because each one has their own calls to search; log:read decides at
// call time whether the search covers the whole project.
var searchToolCallsMeta = ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: nil}

func registerToolCallSearchTools(reg *Registrar, diagnostics *DiagnosticsService) {
	addTool(reg, &mcp.Tool{
		Name:        "search_tool_calls",
		Title:       "Search Tool Calls",
		Description: "Search one project's tool calls across every MCP server over up to 30 days, newest first, by outcome (for example only failed calls), tool name text, error text or attributes. For references to one named server's recent calls to send its vendor, use query_mcp_traces, which needs log:read on the project. Every member searches the calls of their own sessions and of the agents they currently own; log:read on the project widens this to every call in the project, and no filter widens it. Narrow by tool name text, error text, outcome, one configured MCP server, a person reference, an exact agent_id (its gateway, workload and hook calls; a workload's calls are recorded as the agent it is assigned to), and attribute filters discovered with list_attribute_keys. Each call is reduced to when it happened, the tool and configured server, how it ended, the calling app, whether an agent or a person made it, and then either, for a person, a masked identity and a short-lived person reference that narrows a follow-up search, or, for an agent, its agent_id and, when the caller owns the agent and it is not awaiting owner reassignment or the caller holds agent:read on it, its name; a deleted or unreadable agent keeps its agent_id without a name, as Tool Logs shows it as agent:<agent_id>. Paging with the returned cursor keeps the same observation window the first page read, so a relative window does not drift as time passes. Constraints: this is not a log reader; no arguments, results, bodies, headers, URLs, trace IDs, or raw person identities are returned, attribute filters over a system key that carries tool content, an HTTP header, or a person's identity are refused while an @-prefixed custom key allows every operator, one search walks at most 500 calls in total and then stops returning a cursor, so an exhausted walk is not evidence that nothing else matches, and cursors and references expire and are bound to this session.",
		Annotations: readOnlyAnnotations(),
	}, searchToolCallsMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input SearchToolCallsInput) (*mcp.CallToolResult, SearchToolCallsOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, SearchToolCallsOutput{}, err
		}
		output, err := diagnostics.SearchToolCalls(ctx, principal, input)
		if err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, SearchToolCallsOutput{}, nil
			}
			return nil, SearchToolCallsOutput{}, err
		}
		return nil, output, nil
	})

	addTool(reg, &mcp.Tool{
		Name:        "list_attribute_keys",
		Title:       "List Searchable Tool Call Fields",
		Description: "List the attribute keys present on one project's telemetry over a window, split into the custom @-prefixed keys its integrations attached and the system keys the platform recorded. Call this before search_tool_calls to learn which attribute filters exist. Constraints: keys only, never values; system keys that carry tool content, an HTTP header, or a person's identity are withheld because a search refuses them, while an @-prefixed custom key is listed whatever it is named and allows every operator; each kind is capped at 200 keys, and when truncated is true the inventory is partial, so a key's absence does not mean the project never recorded it.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryProjectRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListAttributeKeysInput) (*mcp.CallToolResult, ListAttributeKeysOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, ListAttributeKeysOutput{}, err
		}
		output, err := diagnostics.ListAttributeKeys(ctx, principal, input)
		if err != nil {
			if budgetResult, ok := operationBudgetToolResult(err); ok {
				return budgetResult, ListAttributeKeysOutput{}, nil
			}
			return nil, ListAttributeKeysOutput{}, err
		}
		return nil, output, nil
	})
}

func registerUnavailableToolCallSearchTools(reg *Registrar) {
	addTool(reg, &mcp.Tool{
		Name:        "search_tool_calls",
		Title:       "Search Tool Calls",
		Description: "Search one project's tool calls across every MCP server. This is not switched on for your organization yet.",
		Annotations: readOnlyAnnotations(),
	}, searchToolCallsMeta, unavailableTool("tool_call_search"))
	addTool(reg, &mcp.Tool{
		Name:        "list_attribute_keys",
		Title:       "List Searchable Tool Call Fields",
		Description: "List the attribute keys present on one project's telemetry. This is not switched on for your organization yet.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryProjectRead}, unavailableTool("tool_call_search"))
}
