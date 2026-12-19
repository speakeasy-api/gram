//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type DistributeMCPToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	MCPID       string `json:"mcp_id" jsonschema:"exact MCP server ID in that project, as returned by find_mcp or get_mcp; there is no implicit default"`
	Plugin      string `json:"plugin" jsonschema:"exact existing plugin in the project, by ID, slug, or name, as returned by list_plugins; there is no implicit default"`
}

type DistributeMCPToolOutput struct {
	ProjectSlug      string `json:"project_slug"`
	MCPID            string `json:"mcp_id"`
	MCPServer        string `json:"mcp_server"`
	Plugin           string `json:"plugin"`
	Attached         bool   `json:"attached"`
	PublicationState string `json:"publication_state"`
	// AwaitingManualSync is true when authoritative evidence shows pending
	// changes in a plugin whose auto sync is off. Unknown evidence never confirms delivery.
	AwaitingManualSync bool               `json:"awaiting_manual_sync"`
	ShadowMCP          *ShadowMCPStanding `json:"shadow_mcp,omitempty"`
	Message            string             `json:"message"`
}

type distributionErrorResult struct {
	Code      string `json:"code"`
	MCPServer string `json:"mcp_server,omitempty"`
	Message   string `json:"message"`
}

func registerDistributionTools(reg *Registrar, distributions *DistributionService) {
	addTool(reg, &mcp.Tool{
		Name:        "distribute_mcp_to_plugin",
		Title:       "Add an MCP Server to a Plugin",
		Description: "Give an MCP server to one plugin — the bundle of MCP servers and skills you share with people — so everyone it is shared with gets it. Constraints: the server must be in the project, as find_mcp lists it. Name the server exactly by its ID from find_mcp or get_mcp; an ID matching no such server in the project is refused as mcp_not_found. No readiness check is needed. A disabled server is refused as mcp_disabled, because nobody the plugin reaches would get it; the result names the server either way. Name the plugin exactly by ID, slug, or name: a name matching nothing is refused as not_found and a name matching more than one plugin as ambiguous_target, and neither falls back to the default plugin. This never creates a plugin. A server already in the plugin is reported as attached and left as it is. For a server that proxies a remote MCP URL, however it was added, the administrator's own distribution counts as the Shadow MCP review when the project has a policy that blocks unreviewed servers: the server is recorded in Shadow MCP as approved for this plugin's audience, and shadow_mcp in the result says so with the page where that standing is seen and changed. When the plugin's auto sync is off and publication evidence confirms changes are waiting, awaiting_manual_sync is true: people get those changes only after the project is synced by hand, and message says how. A current paused package returns false. If evidence is unavailable for a paused plugin, an otherwise current publication_state becomes pending; a failed publish is repair_required, and calling this again retries it. Neither confirms delivery; re-read get_plugin publication_evidence. To take the server back out, read the plugin with get_plugin and remove that membership with remove_plugin_server.",
		Annotations: distributeMCPToPluginAnnotations(),
	}, ToolMeta{
		Authorization: ExternalAuthorizationOrgAdmin,
		// External-only: distribution acts through the caller's own
		// connection, which a connection-less surface does not have.
		Audiences: externalOnly, ProjectScope: ProjectScopeExplicit,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input DistributeMCPToolInput) (*mcp.CallToolResult, DistributeMCPToolOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, DistributeMCPToolOutput{}, err
		}
		if input.ProjectSlug == "" {
			result, _ := distributionToolError(ErrDistributionInvalid, "")
			return result, DistributeMCPToolOutput{}, nil
		}
		// A blank plugin is refused rather than resolved: on this surface the
		// caller is an agent acting on a name a person gave it, and silently
		// sending an MCP to the default plugin is the failure this tool exists
		// to prevent.
		if strings.TrimSpace(input.Plugin) == "" {
			result, _ := distributionToolError(ErrPluginNotFound, "")
			return result, DistributeMCPToolOutput{}, nil
		}
		// A blank or malformed server is refused for the same reason: the
		// server the session last selected need not be the one the person named.
		mcpServerID, err := uuid.Parse(strings.TrimSpace(input.MCPID))
		if err != nil || mcpServerID == uuid.Nil {
			result, _ := distributionToolError(ErrDistributionMCPNotFound, "")
			return result, DistributeMCPToolOutput{}, nil
		}
		target, err := distributions.Target(ctx, principal, input.ProjectSlug, mcpServerID)
		if err != nil {
			if result, ok := distributionToolError(err, ""); ok {
				return result, DistributeMCPToolOutput{}, nil
			}
			return nil, DistributeMCPToolOutput{}, err
		}
		distributionInput := DistributionInput{ProjectSlug: input.ProjectSlug, MCPServerID: mcpServerID, Plugin: input.Plugin}
		distribution, err := distributions.Distribute(ctx, principal, distributionInput)
		if err != nil {
			if result, ok := distributionToolError(err, target.MCPServerName); ok {
				return result, DistributeMCPToolOutput{}, nil
			}
			return nil, DistributeMCPToolOutput{}, err
		}
		return nil, DistributeMCPToolOutput{
			ProjectSlug:        input.ProjectSlug,
			MCPID:              mcpServerID.String(),
			MCPServer:          distribution.MCPServer,
			Plugin:             distribution.Plugin,
			Attached:           distribution.AttachmentLive,
			PublicationState:   distribution.PublicationState,
			AwaitingManualSync: distribution.AwaitingManualSync,
			ShadowMCP:          distribution.ShadowMCP,
			Message:            distributionOutcomeMessage(distribution) + shadowMCPStandingMessage(distribution.ShadowMCP),
		}, nil
	})

}

// distributionToolError maps a distribution refusal to its tool result. server
// is the name of the MCP server the call acted on, when known, so a refusal
// says which server it is about.
func distributionToolError(err error, server string) (*mcp.CallToolResult, bool) {
	var result distributionErrorResult
	switch {
	case errors.Is(err, ErrDistributionMCPNotFound):
		result = distributionErrorResult{Code: "mcp_not_found", Message: "No MCP server in that project has that ID. Find the server with find_mcp in that project and name it by its ID; nothing is picked by default."}
	case errors.Is(err, ErrDistributionMCPDisabled):
		result = distributionErrorResult{Code: "mcp_disabled", Message: mcpServerSubject(server) + " is disabled, so nobody the plugin reaches would get it. Enable it in the dashboard first, then share it."}
	case errors.Is(err, ErrDistributionMCPUnnamed):
		result = distributionErrorResult{Code: "mcp_unnamed", Message: "This MCP server has no name or slug, so there is nothing to call it in the plugin. Give it a name in the dashboard first, then share it."}
	case errors.Is(err, ErrPluginNotFound):
		result = distributionErrorResult{Code: "not_found", Message: "No plugin in this project has that exact name. List the project's plugins with list_plugins and name one of them; nothing is picked by default."}
	case errors.Is(err, ErrPluginAmbiguous):
		result = distributionErrorResult{Code: "ambiguous_target", Message: "More than one plugin in this project has that name. Name it by its ID instead."}
	case errors.Is(err, ErrDistributionInvalid):
		result = distributionErrorResult{Code: "no_distribution_target", Message: "There is no MCP server in that project to act on. Give the exact slug of the project the server was added to and the server's ID from find_mcp in that project; do not add the server again."}
	case errors.Is(err, ErrDistributionTargetUnavailable):
		result = distributionErrorResult{Code: "distribution_target_unavailable", Message: "That project, or this MCP server's setup in it, is no longer available. Find the server again with find_mcp in that project."}
	case errors.Is(err, ErrDistributionConflict):
		result = distributionErrorResult{Code: "conflict", Message: "This plugin changed while the server was being added. Read it again with get_plugin and try once more."}
	case errors.Is(err, ErrDistributionBlockedPendingApproval):
		result = distributionErrorResult{Code: "approval_required", Message: "This organisation's Shadow MCP policy blocks this server for the people it would reach, and this call could not be recorded as its approval. Review the server in the dashboard, then try again."}
	case errors.Is(err, ErrDistributionAdmissionUnavailable):
		result = distributionErrorResult{Code: "distribution_unavailable", Message: "Distribution approval could not be verified safely. No sharing change was made."}
	default:
		return nil, false
	}
	result.MCPServer = server
	content, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return nil, false
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}, true
}

// distributionOutcomeMessage says what actually reached people, not merely
// what was recorded: publishing the package can fail independently, leaving the
// change real in the project and absent from every installed client. The server
// instructions tell the model not to narrate publication_state on its own, so
// this message is the only account the administrator hears. A plugin whose auto
// sync is off keeps what it was last published with, so its change waits for a
// manual sync whatever this publish's outcome.
func distributionOutcomeMessage(distribution Distribution) string {
	subject, plugin := mcpServerSubject(distribution.MCPServer), distribution.Plugin
	if distribution.AwaitingManualSync {
		return subject + " is now part of the " + plugin + " plugin, but that plugin's auto sync is off, so the people it is shared with get it only after its project is synced by hand. " + manualSyncRemedy
	}
	switch distribution.PublicationState {
	case publicationStateCurrent:
		return subject + " is now part of the " + plugin + " plugin, and the people it is shared with will get it. Install or refresh that project's package, then try one of its tools to confirm it works."
	case publicationStatePending:
		return subject + " is now part of the " + plugin + " plugin. The package that carries it to people has not finished updating yet, so check again shortly."
	default:
		return subject + " is now part of the " + plugin + " plugin, but the package that carries it to people could not be updated, so the change may not have reached them yet. Call this again to retry the publish, or publish it from the dashboard."
	}
}

// manualSyncRemedy is how a change held by a plugin whose auto sync is off
// gets out, on the surfaces that can do it.
const manualSyncRemedy = "Sync it with republish_plugin, which republishes every plugin in the project once the user confirms, or with Sync changes in the dashboard; turning the plugin's auto sync back on with set_plugin_auto_sync publishes it too."

// shadowMCPStandingMessage tells the administrator what their distribution
// meant for the project's Shadow MCP policy, in the words the policy page uses.
func shadowMCPStandingMessage(standing *ShadowMCPStanding) string {
	if standing == nil {
		return ""
	}
	switch standing.State {
	case shadowMCPStandingApproved:
		// Not attributed to this write: an earlier decision may already have
		// covered the audience, in which case nothing new was recorded.
		return " This project has a Shadow MCP policy, and the server is approved under it for the people this plugin reaches; an administrator's distribution is what records that approval when none covers them yet. Narrow or revoke it by deciding the server's Shadow MCP access, or from its Shadow MCP page."
	case DistributionAdmissionNotApplicable, "not_required":
		return ""
	case DistributionAdmissionEmptyAudience:
		return " No one is assigned to this plugin yet, so the project's Shadow MCP policy has nothing to approve until people are."
	default:
		return " Its standing with the project's Shadow MCP policy could not be confirmed; check its Shadow MCP page."
	}
}

// mcpServerSubject names the MCP server a message is about, falling back to a
// generic subject for a server with no recorded name.
func mcpServerSubject(server string) string {
	if server == "" {
		return "This MCP server"
	}
	return "The MCP server \"" + server + "\""
}
