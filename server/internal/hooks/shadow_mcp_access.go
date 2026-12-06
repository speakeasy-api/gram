package hooks

import (
	"context"
	"fmt"
	"strings"

	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp"
	"github.com/speakeasy-api/gram/server/internal/toolref"
)

func (s *Service) enforceShadowMCPToolAccess(
	ctx context.Context,
	organizationID string,
	projectID string,
	userID string,
	policy *risk.ShadowMCPPolicy,
	toolName string,
	evidence shadowmcp.AccessEvidence,
) (string, bool) {
	var detail string
	switch {
	case evidence.FullURL != "":
		if s.shadowMCPClient.IsGramHostedMCPURLForOrg(ctx, evidence.FullURL, organizationID) {
			return "", false
		}
		detail = fmt.Sprintf("MCP server is not Speakeasy-hosted (URL: %s)", evidence.FullURL)
	default:
		detail = "MCP server is not Speakeasy-hosted"
	}

	// Onboarding takes effect at once: when the project serves an official
	// version of this server, the direct connection is blocked whatever the
	// policy's default and whatever access was granted to the direct URL
	// before. The block message sends the agent to the official version.
	if official, ok := s.shadowMCPOfficialServer(ctx, organizationID, projectID, evidence.FullURL); ok {
		s.logger.InfoContext(ctx, "shadow-mcp call blocked: an official version of the server exists",
			attr.SlogEvent("shadow_mcp_official_server_redirect"),
			attr.SlogOrganizationID(organizationID),
			attr.SlogProjectID(projectID),
			attr.SlogRiskPolicyID(policy.ID),
			attr.SlogValueAny(map[string]any{
				"official_mcp_server_id":  official.MCPServerID.String(),
				"official_link_automatic": official.Automatic,
				"tool_name":               toolName,
			}),
		)
		return shadowMCPOfficialServerDetail(official, evidence.FullURL), true
	}

	// Allow-all policies invert the default: every non-Speakeasy-hosted server is
	// permitted unless its URL is on the policy's blocked list. Bypass grants
	// are a block_all concept and are never consulted here — the blocked-list
	// membership is the whole check. Evidence without a resolvable URL (e.g. a
	// local stdio server) cannot match a URL blocklist and falls through to an
	// allow.
	if policy.IsAllowAll() {
		blockedURL, blocked := shadowmcp.BlockedURLMatch(policy.BlockedURLs, evidence.FullURL)
		if !blocked {
			return "", false
		}
		s.logger.InfoContext(ctx, "shadow-mcp call blocked by allow-all policy blocked list",
			attr.SlogEvent("shadow_mcp_policy_blocklist_deny"),
			attr.SlogOrganizationID(organizationID),
			attr.SlogProjectID(projectID),
			attr.SlogRiskPolicyID(policy.ID),
			attr.SlogValueAny(map[string]any{
				"blocked_url": blockedURL,
				"tool_name":   toolName,
			}),
		)
		return fmt.Sprintf("MCP server is blocked by policy (URL: %s)", blockedURL), true
	}

	if target, allowed := s.canBypassPolicy(ctx, organizationID, userID, policy.ID, evidence, toolName); allowed {
		s.logger.InfoContext(ctx, "shadow-mcp call allowed via risk policy bypass grant",
			attr.SlogEvent("shadow_mcp_policy_bypass_allow"),
			attr.SlogOrganizationID(organizationID),
			attr.SlogProjectID(projectID),
			attr.SlogRiskPolicyID(policy.ID),
			attr.SlogValueAny(map[string]any{
				"target_kind": target.Kind,
				"target_key":  target.Key,
				"tool_name":   toolName,
			}),
		)
		return "", false
	}
	return detail, true
}

// shadowMCPOfficialServerDetail is the audit reason for a direct call blocked
// because the project serves an official version of the server. It says
// whether the link was automatic or an administrator's choice, so the audit
// trail shows why the call was redirected.
func shadowMCPOfficialServerDetail(official shadowmcp.OfficialServer, fullURL string) string {
	how := "chosen by an administrator"
	if official.Automatic {
		how = "chosen automatically because it proxies to this URL"
	}
	return fmt.Sprintf("MCP server has an official version %q, %s; direct use is blocked (URL: %s)", official.Name, how, fullURL)
}

func (s *Service) canBypassPolicy(
	ctx context.Context,
	organizationID string,
	userID string,
	policyID string,
	evidence shadowmcp.AccessEvidence,
	toolName string,
) (*risk.PolicyBypassTarget, bool) {
	target := risk.ShadowMCPPolicyBypassTarget(evidence, toolName)
	if target == nil {
		return nil, false
	}
	allowed := s.policyBypass.CanBypass(ctx, risk.PolicyBypassEvaluation{
		OrganizationID: organizationID,
		UserID:         userID,
		PolicyID:       policyID,
		Target:         target,
	})
	if !allowed {
		return nil, false
	}
	return target, true
}

// applyMCPEntryToEvidence upgrades evidence to the target a matched inventory
// entry actually routes to. The canonical ingest guard's allow/deny turns on
// exactly this mapping.
func applyMCPEntryToEvidence(evidence *shadowmcp.AccessEvidence, matched *MCPServerEntry) {
	if matched == nil {
		return
	}
	if matched.URL != "" {
		evidence.FullURL = matched.URL
	}
	if matched.Command != "" {
		// Pin stdio identity to the launch command, mirroring the Claude
		// guard — a bypass grant must not follow a renamed config alias.
		evidence.ServerIdentity = matched.Command
	}
}

// codexMetaToolServer reports whether a tool call is one of Codex's built-in
// MCP resource tools and, if so, the server it targets. These are the only MCP
// calls Codex makes that carry no mcp__ prefix — the target lives in
// tool_input.server instead — so every gate that decides "is this an MCP call"
// has to ask here as well as checking the tool name. An unreadable input still
// reports true with an empty server: it is an MCP call whose target could not
// be established, which callers must treat as unproven rather than absent.
func codexMetaToolServer(toolName string, toolInput any) (string, bool) {
	switch toolName {
	case "list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource":
	default:
		return "", false
	}
	input, ok := toolInput.(map[string]any)
	if !ok {
		return "", true
	}
	server, _ := input["server"].(string)
	return strings.TrimSpace(server), true
}

func cursorShadowMCPEvidence(payload *gen.CursorPayload) shadowmcp.AccessEvidence {
	return shadowmcp.AccessEvidence{
		FullURL:        conv.PtrValOr(payload.URL, ""),
		URLHost:        "",
		ServerIdentity: cursorMCPToolSource(payload),
	}
}

func claudeShadowMCPEvidence(rawToolName string) shadowmcp.AccessEvidence {
	return shadowmcp.AccessEvidence{
		FullURL:        "",
		URLHost:        "",
		ServerIdentity: mcpServerIdentityFromToolName(rawToolName),
	}
}

// mcpServerIdentityFromToolName extracts the MCP server identity from a
// Claude-style mcp__ tool name. Some Codex MCP calls arrive as built-in
// meta-tools with the server name in tool_input.server; those are handled by
// codexMetaToolServer.
func mcpServerIdentityFromToolName(rawName string) string {
	return toolref.MCPServerOf(rawName)
}
