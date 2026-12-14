package risk

import (
	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	. "goa.design/goa/v3/dsl"
)

var _ = Service("risk", func() {
	Description("Manage risk analysis policies and view scan results.")
	Meta("openapi:extension:x-speakeasy-group", "risk")

	Security(security.ByKey, security.ProjectSlug, func() { Scope("producer") })
	Security(security.Session, security.ProjectSlug)
	shared.DeclareErrorResponses()

	Method("createRiskPolicy", func() {
		Description("Create a new risk analysis policy for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("name", String, "The policy name. If omitted, a name will be auto-generated.")
			Attribute("policy_type", String, "Policy type: standard (regex/presidio/custom detection) or prompt_based (LLM-judge). Defaults to standard.", func() {
				shared.RiskPolicyTypeEnum()
				Default("standard")
			})
			Attribute("sources", ArrayOf(String), "Detection sources to enable.")
			Attribute("presidio_entities", ArrayOf(String), "Presidio entity types to detect.")
			Attribute("presidio_score_threshold", Float64, "Minimum Presidio confidence (0.0-1.0) a PII match must clear to surface. Omit/null applies the default (0.5).", func() {
				Minimum(0)
				Maximum(1)
				Example(0.75)
			})
			Attribute("prompt_injection_rules", ArrayOf(String), "Prompt-injection detection rule ids to enable in addition to the heuristic baseline.")
			Attribute("approved_email_domains", ArrayOf(String), "For the account_identity source: corporate email domains considered approved. Sessions whose AI-account email domain is not listed are flagged. Empty/omitted leaves the domain rule inert.")
			Attribute("detection_scopes", ArrayOf(shared.RiskDetectionScope), "Per-category detection scopes. Each specified category replaces its centrally recommended scope; a scope with both predicates empty scans every message surface. Empty/omitted = all recommendations apply unchanged.")
			Attribute("disabled_rules", ArrayOf(String), "Canonical rule_ids the user has unchecked within otherwise-enabled categories. Matching findings are dropped at scan time.")
			Attribute("custom_rule_ids", ArrayOf(String), "Custom detection rule ids to attach as detectors: a match produces a finding.")
			Attribute("enabled", Boolean, "Whether the policy is active.")
			Attribute("action", String, "Policy action: flag, warn (challenge), block, quarantine (deny and freeze the hook session), or require_approval (hold the call until a listed approver approves it). MCP-scoped policies support flag, block and require_approval.", func() {
				shared.RiskPolicyActionEnum()
				Default("flag")
			})
			Attribute("audience_type", String, "Policy audience type: everyone or targeted.", func() {
				shared.RiskPolicyAudienceTypeEnum()
				Default("everyone")
			})
			Attribute("audience_principal_urns", ArrayOf(String), "Principal URNs this policy applies to. For audience_type=everyone, the server stores user:all.")
			Attribute("mcp_scope", shared.RiskMCPScope, "Optional MCP server and tool restriction. Omit or send an empty server list to apply the policy to every MCP server. When a non-empty scope is set, the action must be flag, block or require_approval; require_approval needs one.")
			Attribute("shadow_mcp_allowed_urls", ArrayOf(String), "Complete desired canonical URL allow set for this policy. Omit or send empty to create no URL-specific allow decisions.", func() {
				Meta("struct:tag:json", "shadow_mcp_allowed_urls")
			})
			Attribute("shadow_mcp_disposition", String, "Default disposition for shadow MCP blocking policies: block_all (default) blocks every non-Speakeasy-hosted server unless allowed, allow_all permits every server unless blocked. Only valid with the shadow_mcp source and block action. Immutable after create — switching requires delete + recreate.", func() {
				shared.RiskPolicyShadowMCPDispositionEnum()
			})
			Attribute("shadow_mcp_blocked_urls", ArrayOf(String), "For allow_all policies: complete desired canonical URL block set. Omit or send empty to block nothing. Only valid when shadow_mcp_disposition is allow_all.", func() {
				Meta("struct:tag:json", "shadow_mcp_blocked_urls")
			})
			Attribute("auto_name", Boolean, "Whether the policy name should be auto-generated.")
			Attribute("user_message", String, "Optional message shown to end users when this policy blocks an action or surfaces a flagged finding.")
			Attribute("prompt", String, "For prompt_based policies: the guardrail prompt the LLM judge evaluates each in-scope message against. Required when policy_type is prompt_based.")
			Attribute("model_config", shared.RiskPolicyModelConfig, "For prompt_based policies: per-policy LLM-judge model configuration.")
			Attribute("approval_config", shared.RiskPolicyApprovalConfig, "For require_approval policies: who may approve held calls. Required when action is require_approval, rejected otherwise.")
			Attribute("score", Float64, "CVSS-style severity (0.1-10) assigned to findings this policy produces. Omit to apply the default (5).", func() {
				Minimum(0.1)
				Maximum(10)
				Default(5)
				Example(5)
			})
		})

		Result(shared.RiskPolicy)

		HTTP(func() {
			POST("/rpc/risk.createPolicy")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createRiskPolicy")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskCreatePolicy", "type": "mutation"}`)
	})

	Method("listRiskPolicies", func() {
		Description("List all risk analysis policies for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListRiskPoliciesResult)

		HTTP(func() {
			GET("/rpc/risk.listPolicies")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskPolicies")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListPolicies"}`)
	})

	Method("listMCPPlatformToolsets", func() {
		Description("List code-owned Platform MCP toolsets available as risk policy scope targets.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListMCPPlatformToolsetsResult)

		HTTP(func() {
			GET("/rpc/risk.listMCPPlatformToolsets")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMCPPlatformToolsets")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "listMcpPlatformToolsets")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListMcpPlatformToolsets"}`)
	})

	Method("listRiskPoliciesForMcpServer", func() {
		Description("List enabled MCP-scoped risk policies that apply to an MCP server and optional tool. Policies without an MCP scope are excluded.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("mcp_server_id", String, "The MCP server ID.", func() {
				Format(FormatUUID)
			})
			Attribute("tool_name", String, "Optional tool name used to apply per-server tool selections.")
			Required("mcp_server_id")
		})

		Result(ListRiskPoliciesResult)

		HTTP(func() {
			GET("/rpc/risk.listRiskPoliciesForMcpServer")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("mcp_server_id")
			Param("tool_name")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskPoliciesForMcpServer")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "listForMcpServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListPoliciesForMcpServer"}`)
	})

	Method("listBuiltinExclusions", func() {
		Description("List the built-in exclusion library (known-safe values suppressed before they reach exclusions), grouped by category.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListBuiltinExclusionsResult)

		HTTP(func() {
			GET("/rpc/risk.listBuiltinExclusions")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listBuiltinExclusions")
		Meta("openapi:extension:x-speakeasy-group", "risk.exclusions")
		Meta("openapi:extension:x-speakeasy-name-override", "listBuiltinExclusions")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "BuiltinExclusions"}`)
	})

	Method("getRiskPolicy", func() {
		Description("Get a risk analysis policy by ID.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The policy ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(shared.RiskPolicy)

		HTTP(func() {
			GET("/rpc/risk.getPolicy")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskPolicy")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
	})

	Method("updateRiskPolicy", func() {
		Description("Update a risk analysis policy.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The policy ID.", func() {
				Format(FormatUUID)
			})
			Attribute("name", String, "The policy name.")
			Attribute("sources", ArrayOf(String), "Detection sources to enable.")
			Attribute("presidio_entities", ArrayOf(String), "Presidio entity types to detect.")
			Attribute("presidio_score_threshold", Float64, "Minimum Presidio confidence (0.0-1.0) a PII match must clear to surface. Omit/null applies the default (0.5).", func() {
				Minimum(0)
				Maximum(1)
				Example(0.75)
			})
			Attribute("prompt_injection_rules", ArrayOf(String), "Prompt-injection detection rule ids to enable in addition to the heuristic baseline.")
			Attribute("approved_email_domains", ArrayOf(String), "For the account_identity source: corporate email domains considered approved. Omit to preserve the current list; send an empty array to clear it.")
			Attribute("detection_scopes", ArrayOf(shared.RiskDetectionScope), "Per-category detection scopes. Each specified category replaces its centrally recommended scope; a scope with both predicates empty scans every message surface. Omit to preserve the current value; send empty to clear.")
			Attribute("disabled_rules", ArrayOf(String), "Canonical rule_ids the user has unchecked within otherwise-enabled categories. Matching findings are dropped at scan time.")
			Attribute("custom_rule_ids", ArrayOf(String), "Custom detection rule ids to attach as detectors: a match produces a finding. Omit to preserve the current selection.")
			Attribute("enabled", Boolean, "Whether the policy is active.")
			Attribute("action", String, "Policy action: flag, warn (challenge), block, quarantine (deny and freeze the hook session), or require_approval (hold the call until a listed approver approves it). MCP-scoped policies support flag, block and require_approval.", func() {
				shared.RiskPolicyActionEnum()
			})
			Attribute("audience_type", String, "Policy audience type: everyone or targeted. Omit to preserve the current audience type.", func() {
				shared.RiskPolicyAudienceTypeEnum()
			})
			Attribute("audience_principal_urns", ArrayOf(String), "Principal URNs this policy applies to. Omit to preserve the current target principals.")
			Attribute("mcp_scope", shared.RiskMCPScope, "Optional MCP server and tool restriction. Omit to preserve; send an empty server list to clear and apply the policy to every MCP server. When the resulting policy keeps an MCP scope, the action must be flag, block or require_approval; require_approval needs one.")
			Attribute("shadow_mcp_allowed_urls", ArrayOf(String), "Complete desired canonical URL allow set for this policy. Omit to preserve; send empty to clear.", func() {
				Meta("struct:tag:json", "shadow_mcp_allowed_urls")
			})
			Attribute("shadow_mcp_disposition", String, "The policy's shadow MCP disposition. Immutable: omit, or send the current value unchanged; any other value is rejected. Switching posture requires delete + recreate.", func() {
				shared.RiskPolicyShadowMCPDispositionEnum()
			})
			Attribute("shadow_mcp_blocked_urls", ArrayOf(String), "For allow_all policies: complete desired canonical URL block set. Omit to preserve; send empty to clear.", func() {
				Meta("struct:tag:json", "shadow_mcp_blocked_urls")
			})
			Attribute("supersede_decisions", Boolean, "Confirms that this edit may displace standing MCP approval decisions its URL lists contradict, transitioning them to superseded (audit-logged, decision history preserved). Without it, a contradicting edit is rejected with a conflict naming the affected servers.", func() {
				Meta("struct:tag:json", "supersede_decisions")
			})
			Attribute("auto_name", Boolean, "Whether the policy name should be auto-generated.")
			Attribute("user_message", String, "Optional message shown to end users when this policy blocks an action or surfaces a flagged finding. Send an empty string to clear.")
			Attribute("prompt", String, "For prompt_based policies: the guardrail prompt the LLM judge evaluates each in-scope message against. Omit to preserve the current value.")
			Attribute("model_config", shared.RiskPolicyModelConfig, "For prompt_based policies: per-policy LLM-judge model configuration. Omit to preserve the current value.")
			Attribute("approval_config", shared.RiskPolicyApprovalConfig, "For require_approval policies: who may approve held calls. Omit to preserve the current value.")
			Attribute("score", Float64, "CVSS-style severity (0.1-10) assigned to findings this policy produces. Omit to preserve the current value.", func() {
				Minimum(0.1)
				Maximum(10)
				Example(5)
			})
			Required("id", "name")
		})

		Result(shared.RiskPolicy)

		HTTP(func() {
			PUT("/rpc/risk.updatePolicy")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateRiskPolicy")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
	})

	Method("deleteRiskPolicy", func() {
		Description("Delete a risk analysis policy.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The policy ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		HTTP(func() {
			DELETE("/rpc/risk.deletePolicy")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteRiskPolicy")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
	})

	Method("listSessionQuarantines", func() {
		Description("List active session quarantines for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListSessionQuarantinesResult)

		HTTP(func() {
			GET("/rpc/risk.listSessionQuarantines")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listSessionQuarantines")
		Meta("openapi:extension:x-speakeasy-group", "risk.sessionQuarantines")
		Meta("openapi:extension:x-speakeasy-name-override", "listSessionQuarantines")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListSessionQuarantines"}`)
	})

	Method("releaseSessionQuarantine", func() {
		Description("Release an active session quarantine.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The session quarantine ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(SessionQuarantine)

		HTTP(func() {
			POST("/rpc/risk.releaseSessionQuarantine")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(SessionQuarantineReleaseRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "releaseSessionQuarantine")
		Meta("openapi:extension:x-speakeasy-group", "risk.sessionQuarantines")
		Meta("openapi:extension:x-speakeasy-name-override", "releaseSessionQuarantine")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskReleaseSessionQuarantine", "type": "mutation"}`)
	})

	Method("listRiskResults", func() {
		Description("List risk analysis results for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("policy_id", String, "Optional policy ID to filter by.", func() {
				Format(FormatUUID)
			})
			Attribute("chat_id", String, "Optional chat ID to filter by.", func() {
				Format(FormatUUID)
			})
			Attribute("mcp_server_id", String, "Optional concrete MCP server ID to match exactly.", func() {
				Format(FormatUUID)
			})
			Attribute("result_id", String, "Optional risk result ID; returns that one finding even when it is not on a loaded page, such as from a shared link. A dismissed finding, such as a false positive, is not returned.", func() {
				Format(FormatUUID)
			})
			Attribute("execution_id", String, "Optional ID of one mediated MCP execution (tool call, resource read or prompt get), the execution_id a result carries; returns the live findings on that execution across its request and response phases. Findings that were dismissed, auto-excluded by exclusion rules, or raised under deleted policies are omitted.")
			Attribute("category", String, "Optional rule category key to filter by (e.g. secrets, pii, financial).")
			Attribute("rule_id", String, "Optional rule identifier substring to filter by (case-insensitive, e.g. 'secret' matches all 'secret.*' rules).")
			Attribute("user_id", String, "Optional user identifier substring to filter by (case-insensitive, matched against the chat's external user id).")
			Attribute("external_user_ids", ArrayOf(String), "Optional external user identifiers to filter by, matched whole rather than as a substring. Pass every identifier a subject is known by; unlike user_id this cannot pull in another person whose identifier merely contains theirs.")
			Attribute("unique_match", Boolean, "If true, collapse results to one row per (policy_id, rule_id, match), keeping the most recent occurrence. Useful when the same secret is detected many times within a single message body.")
			Attribute("non_assistant", Boolean, "If true, only return findings from chats that are not linked to an assistant. Useful for surfacing events that are missing user attribution.")
			Attribute("assistant_id", String, "Optional assistant ID; only return findings from chats linked to this assistant.", func() {
				Format(FormatUUID)
			})
			Attribute("from", String, "Filter results to messages created at or after this timestamp (ISO 8601).", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Filter results to messages created strictly before this timestamp (ISO 8601).", func() {
				Format(FormatDateTime)
			})
			Attribute("cursor", String, "Cursor to fetch the next page of results.")
			Attribute("limit", Int, "Maximum number of results to return per page.", func() {
				Minimum(1)
				Maximum(200)
			})
		})

		Result(ListRiskResultsResult)

		HTTP(func() {
			GET("/rpc/risk.listResults")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("policy_id")
			Param("chat_id")
			Param("mcp_server_id")
			Param("result_id")
			Param("execution_id")
			Param("category")
			Param("rule_id")
			Param("user_id")
			Param("external_user_ids")
			Param("unique_match")
			Param("non_assistant")
			Param("assistant_id")
			Param("from")
			Param("to")
			Param("cursor")
			Param("limit")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskResults")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListResults"}`)
	})

	Method("listRiskResultsForAgent", func() {
		Description("List risk analysis results with the `match` field redacted to an opaque length+sha256-prefix fingerprint. Matches the payload and pagination semantics of listRiskResults. Designed for AI assistant / MCP consumption so secret content (gitleaks captures, presidio entities, prompt-injection payloads) never reaches the model context. For shadow_mcp findings the `match` value — a non-sensitive server URL or command identifier — is passed through verbatim.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("policy_id", String, "Optional policy ID to filter by.", func() {
				Format(FormatUUID)
			})
			Attribute("chat_id", String, "Optional chat ID to filter by.", func() {
				Format(FormatUUID)
			})
			Attribute("mcp_server_id", String, "Optional concrete MCP server ID to match exactly.", func() {
				Format(FormatUUID)
			})
			Attribute("category", String, "Optional rule category key to filter by (e.g. secrets, pii, financial).")
			Attribute("rule_id", String, "Optional rule identifier substring to filter by (case-insensitive, e.g. 'secret' matches all 'secret.*' rules).")
			Attribute("user_id", String, "Optional user identifier substring to filter by (case-insensitive, matched against the chat's external user id).")
			Attribute("unique_match", Boolean, "If true, collapse results to one row per (policy_id, rule_id, match), keeping the most recent occurrence. Useful when the same secret is detected many times within a single message body.")
			Attribute("non_assistant", Boolean, "If true, only return findings from chats that are not linked to an assistant. Useful for surfacing events that are missing user attribution.")
			Attribute("assistant_id", String, "Optional assistant ID; only return findings from chats linked to this assistant.", func() {
				Format(FormatUUID)
			})
			Attribute("from", String, "Filter results to messages created at or after this timestamp (ISO 8601).", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Filter results to messages created strictly before this timestamp (ISO 8601).", func() {
				Format(FormatDateTime)
			})
			Attribute("cursor", String, "Cursor to fetch the next page of results.")
			Attribute("limit", Int, "Maximum number of results to return per page.", func() {
				Minimum(1)
				Maximum(200)
			})
		})

		Result(ListRiskResultsForAgentResult)

		HTTP(func() {
			GET("/rpc/risk.listResultsForAgent")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("policy_id")
			Param("chat_id")
			Param("mcp_server_id")
			Param("category")
			Param("rule_id")
			Param("user_id")
			Param("unique_match")
			Param("non_assistant")
			Param("assistant_id")
			Param("from")
			Param("to")
			Param("cursor")
			Param("limit")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskResultsForAgent")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "listForAgent")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListResultsForAgent"}`)
	})

	Method("unmaskRiskResult", func() {
		Description("Return the plaintext match for a single risk result on demand. Every finding requires chat:read for its attributed chat. MCP findings with an empty or invalid chat ID require an unrestricted chat:read grant and use encrypted stored evidence. Every successful reveal is audited.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The risk result ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(RiskUnmaskResultResult)

		HTTP(func() {
			// POST, not GET: unmasking has a side effect (an audit log write
			// per reveal), so it isn't a safe/idempotent request — a GET here
			// would be cacheable/prefetchable by browsers and proxies.
			POST("/rpc/risk.unmaskResult")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskIDRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "unmaskRiskResult")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "unmask")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskUnmaskResult", "type": "mutation"}`)
	})

	Method("revealRiskResultPayload", func() {
		Description("Return the full scanned payload of the MCP tool call phase a risk result was raised on, so its findings can be shown in context. Positions of every finding with the same execution_id and phase index into the returned payload. Requires an unrestricted chat:read grant. Every successful reveal is audited.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The risk result ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(RiskRevealPayloadResult)

		HTTP(func() {
			// POST for the same reason as unmaskResult: every reveal writes an audit entry.
			POST("/rpc/risk.revealResultPayload")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskIDRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "revealRiskResultPayload")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "revealPayload")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskRevealResultPayload", "type": "mutation"}`)
	})

	Method("listRiskResultsByChat", func() {
		Description("List risk results grouped by chat session for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("cursor", String, "Cursor to fetch the next page of results.")
			Attribute("limit", Int, "Maximum number of results to return per page.", func() {
				Minimum(1)
				Maximum(200)
			})
		})

		Result(ListRiskResultsByChatResult)

		HTTP(func() {
			GET("/rpc/risk.listResultsByChat")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("cursor")
			Param("limit")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskResultsByChat")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "byChat")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListResultsByChat"}`)
	})

	Method("markRiskResultsFalsePositive", func() {
		Description("Mark one or more risk results as manually-reviewed false positives. Distinct from exclusions: this suppresses the specific results picked, not future findings matching a rule.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("result_ids", ArrayOf(String), "IDs of the risk results to mark as false positive.", func() {
				MinLength(1)
				MaxLength(500)
			})
			Attribute("reason", String, "Optional free-text reason for the dismissal.")
			Required("result_ids")
		})

		HTTP(func() {
			POST("/rpc/risk.markResultsFalsePositive")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "markRiskResultsFalsePositive")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "markFalsePositive")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskMarkResultsFalsePositive", "type": "mutation"}`)
	})

	Method("unmarkRiskResultsFalsePositive", func() {
		Description("Undo a false-positive dismissal for one or more risk results.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("result_ids", ArrayOf(String), "IDs of the risk results to restore.", func() {
				MinLength(1)
				MaxLength(500)
			})
			Required("result_ids")
		})

		HTTP(func() {
			POST("/rpc/risk.unmarkResultsFalsePositive")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "unmarkRiskResultsFalsePositive")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "unmarkFalsePositive")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskUnmarkResultsFalsePositive", "type": "mutation"}`)
	})

	Method("listDismissedRiskResults", func() {
		Description("List suppressed risk results for the current project — findings hidden by an exclusion rule, a manual dismissal, or the automated false-positive sweep. Kept separate from listRiskResults, which never returns suppressed results.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("cursor", String, "Cursor to fetch the next page of results.")
			Attribute("limit", Int, "Maximum number of results to return per page.", func() {
				Minimum(1)
				Maximum(200)
			})
			Attribute("reasons", ArrayOf(String, func() {
				Enum("rule", "manual", "automated")
			}), "Only return results suppressed for these reasons. Omitted or empty means all reasons.")
		})

		Result(ListRiskResultsResult)

		HTTP(func() {
			GET("/rpc/risk.listDismissedResults")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("cursor")
			Param("limit")
			Param("reasons")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listDismissedRiskResults")
		Meta("openapi:extension:x-speakeasy-group", "risk.results")
		Meta("openapi:extension:x-speakeasy-name-override", "listDismissed")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListDismissedResults", "type": "query"}`)
	})

	Method("getRiskOverview", func() {
		Description("Get risk overview metrics and trend data for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("from", String, "Inclusive start of the overview window. Defaults to the start of the 7-day calendar window ending at to.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Exclusive end of the overview window. Defaults to now.", func() {
				Format(FormatDateTime)
			})
		})

		Result(RiskOverviewResult)

		HTTP(func() {
			GET("/rpc/risk.getOverview")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("from")
			Param("to")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskOverview")
		Meta("openapi:extension:x-speakeasy-group", "risk.overview")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskOverview"}`)
	})

	Method("listRiskCategories", func() {
		Description("Return the canonical risk category definitions: metadata (label/description/icon) plus the classification (source / rule_id list / rule_id prefix) used to bucket findings. Dashboards and CLIs should call this instead of maintaining their own copy of the mapping.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(RiskCategoriesResult)

		HTTP(func() {
			GET("/rpc/risk.listCategories")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskCategories")
		Meta("openapi:extension:x-speakeasy-group", "risk.categories")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskCategories"}`)
	})

	Method("listRiskPresets", func() {
		Description("Return the use-case presets a risk policy can start from. Each preset resolves to a complete create payload (policy type, detectors, action, severity and, for prompt-based presets, the judge instruction) so the dashboard and the Platform MCP offer the same starting points.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(RiskPresetsResult)

		HTTP(func() {
			GET("/rpc/risk.listPresets")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskPresets")
		Meta("openapi:extension:x-speakeasy-group", "risk.presets")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskPresets"}`)
	})

	Method("suggestRiskPolicy", func() {
		Description("Map a plain-language description of a risk to a policy draft: the closest preset with its detectors, action and severity, or a bespoke prompt-based guardrail when no preset fits. Uses the configured LLM when available and a deterministic keyword match otherwise. Nothing is created.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("prompt", String, "Plain-language description of what the policy should catch or prevent.", func() {
				MinLength(3)
				MaxLength(500)
			})
			Required("prompt")
		})

		Result(SuggestRiskPolicyResult)

		HTTP(func() {
			POST("/rpc/risk.suggestPolicy")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "suggestRiskPolicy")
		Meta("openapi:extension:x-speakeasy-group", "risk.presets")
		Meta("openapi:extension:x-speakeasy-name-override", "suggest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskSuggestPolicy", "type": "mutation"}`)
	})

	Method("compileExpr", func() {
		Description("Compile a single CEL expression (a detection predicate or a policy scope predicate) without evaluating it, so the editor can validate as the author types. Returns ok=true when it compiles, otherwise ok=false with the compiler error message. An empty expression is valid (ok=true).")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("expr", String, "The CEL expression to compile. Empty is valid and compiles to ok=true.", func() {
				Default("")
			})
		})

		Result(ExprCompileResult)

		HTTP(func() {
			GET("/rpc/risk.compileCELExpression")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("expr")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "compileExpr")
		Meta("openapi:extension:x-speakeasy-group", "risk.expr")
		Meta("openapi:extension:x-speakeasy-name-override", "compile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskCompileExpr"}`)
	})

	Method("getRiskUserBreakdown", func() {
		Description("Per-user breakdowns of findings by category and by rule_id within a time window. Powers the risk panels on identity pages.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("external_user_id", String, "External user identifier to scope the breakdown to.")
			Attribute("from", String, "Inclusive start of the window. Defaults to the same 7-day window as the overview.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Exclusive end of the window. Defaults to now.", func() {
				Format(FormatDateTime)
			})
			Required("external_user_id")
		})

		Result(RiskUserBreakdownResult)

		HTTP(func() {
			GET("/rpc/risk.getUserBreakdown")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("external_user_id")
			Param("from")
			Param("to")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskUserBreakdown")
		Meta("openapi:extension:x-speakeasy-group", "risk.overview")
		Meta("openapi:extension:x-speakeasy-name-override", "userBreakdown")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskUserBreakdown"}`)
	})

	Method("getRiskSignals", func() {
		Description("Get clustered risk signals — findings grouped by rule and ranked by severity score — plus window-level KPI stats and the exposure breakdown by category. Powers the Watchdog page. Served from the ClickHouse findings store.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("from", String, "Inclusive start of the signals window. Defaults to the start of the 7-day calendar window ending at to.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Exclusive end of the signals window. Defaults to now.", func() {
				Format(FormatDateTime)
			})
			Attribute("mcp_server_id", String, "Optional concrete MCP server ID. When set, every signal, KPI and exposure figure is computed from findings on that server only.", func() {
				Format(FormatUUID)
			})
		})

		Result(RiskSignalsResult)

		HTTP(func() {
			GET("/rpc/risk.getSignals")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("from")
			Param("to")
			Param("mcp_server_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskSignals")
		Meta("openapi:extension:x-speakeasy-group", "risk.signals")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskSignals"}`)
	})

	Method("getRiskMcpServerCounts", func() {
		Description("Get live finding counts per concrete MCP server over a window, largest first. Powers the MCP server filter pickers on Risk Events and Watchdog. Served from the ClickHouse findings store.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("from", String, "Inclusive start of the window. Defaults to 7 days before to.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Exclusive end of the window. Defaults to now.", func() {
				Format(FormatDateTime)
			})
		})

		Result(RiskMcpServerCountsResult)

		HTTP(func() {
			GET("/rpc/risk.getMcpServerCounts")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("from")
			Param("to")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskMcpServerCounts")
		Meta("openapi:extension:x-speakeasy-group", "risk.signals")
		Meta("openapi:extension:x-speakeasy-name-override", "mcpServerCounts")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskMcpServerCounts"}`)
	})

	Method("getRiskAnalysisStatus", func() {
		Description("Get the run state of the project's risk analysis coordinator, which produces the findings behind the Watchdog page. Analysis is signal-driven, not scheduled: the coordinator wakes within about 30 seconds of new chat traffic and never runs on a timer, so a quiet project can legitimately go a long time between runs. The state is never when no run is visible (the project has never been analyzed, or its last run is older than Temporal's retention window), idle when the latest run has closed and the coordinator is waiting for the next chat write, and running when a run is in flight.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(RiskAnalysisStatusResult)

		HTTP(func() {
			GET("/rpc/risk.getAnalysisStatus")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskAnalysisStatus")
		Meta("openapi:extension:x-speakeasy-group", "risk.signals")
		Meta("openapi:extension:x-speakeasy-name-override", "analysisStatus")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskAnalysisStatus"}`)
	})

	Method("createRiskPolicyBypassRequest", func() {
		Description("Create or refresh a risk policy bypass request from a signed request URL token.")
		Security(security.Session)
		// The device agent files the request on the user's behalf with the
		// per-user `agent_user` key minted by token-exchange. The key owner is
		// the enrolled user, so the handler's requester binding applies
		// unchanged. Deliberately no ProjectSlug scheme: the project resolves
		// from the request token's claims.
		Security(security.ByKey, func() {
			Scope("agent_user")
		})

		Payload(func() {
			security.SessionPayload()
			security.ByKeyPayload()
			Attribute("request_token", String, "Signed request token generated when a risk policy blocks an action.")
			Attribute("note", String, "The requester's own justification for needing this, shown to whoever decides. Optional: an older client that sends none falls back to the policy's block reason.", func() {
				MaxLength(4000)
			})
			Required("request_token")
		})

		Result(PolicyBypassRedemption)

		HTTP(func() {
			POST("/rpc/risk.createPolicyBypassRequest")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusCreated)
		})

		Meta("openapi:operationId", "createRiskPolicyBypassRequest")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyBypassRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskCreatePolicyBypassRequest", "type": "mutation"}`)
	})

	Method("getRiskPolicyBypassRequestTarget", func() {
		Description("Fetch what a request access link asks for (the blocked server and tool) WITHOUT filing the request. Powers the request access page.")
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
			Attribute("request_token", String, "Signed request token generated when a risk policy blocks an action.")
			Required("request_token")
		})

		Result(func() {
			Attribute("server_name", String, "Display name of the blocked server, when known.")
			Attribute("server_url", String, "URL of the blocked server without credentials, query, or fragment, when it was reached over HTTP.")
			Attribute("server_identifier", String, "How the agent identified the blocked server when it has no URL: its configured name for Claude Code and Codex, or its launch command for Cursor.")
			Attribute("tool_name", String, "The tool the agent tried to call, when known.")
			Attribute("expires_at", String, "When the request link expires.", func() {
				Format(FormatDateTime)
			})
			Required("expires_at")
		})

		HTTP(func() {
			POST("/rpc/risk.getPolicyBypassRequestTarget")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskPolicyBypassRequestTarget")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyBypassRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "getTarget")
		// mutation, not query: the token is a POST body (it is a bearer
		// secret, so it cannot live in a GET URL), and a query cache key built
		// from URL params alone would let two tokens collide.
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskGetPolicyBypassRequestTarget", "type": "mutation"}`)
	})

	Method("acknowledgeRiskPolicyChallenge", func() {
		Description("Acknowledge a risk policy warn/challenge from a warning-link token. Records the acknowledgement so the user's retried action proceeds; self-service (no admin approval).")
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
			Attribute("ack_token", String, "Acknowledgement token generated when a warn policy challenged the action.")
			Required("ack_token")
		})

		Result(func() {
			Attribute("acknowledged", Boolean, "Whether the challenge is now acknowledged.")
			Attribute("policy_name", String, "The policy that issued the warning.")
			Attribute("expires_at", String, "RFC3339 time until which the acknowledgement suppresses re-challenge.", func() {
				Format(FormatDateTime)
			})
			Required("acknowledged")
		})

		HTTP(func() {
			POST("/rpc/risk.acknowledgePolicyChallenge")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "acknowledgeRiskPolicyChallenge")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyChallenges")
		Meta("openapi:extension:x-speakeasy-name-override", "acknowledge")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskAcknowledgePolicyChallenge", "type": "mutation"}`)
	})

	Method("getRiskPolicyChallenge", func() {
		Description("Fetch the details of a risk policy warn/challenge from a warning-link token, WITHOUT acknowledging it. Powers the approval page (shows what was flagged and Approve/Deny actions).")
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
			Attribute("ack_token", String, "Acknowledgement token generated when a warn policy challenged the action.")
			Required("ack_token")
		})

		Result(func() {
			Attribute("policy_name", String, "The policy that issued the warning.")
			Attribute("tool_name", String, "The tool the challenge applies to, if any.")
			Attribute("message", String, "Human-facing challenge message describing what was flagged. Empty when content_withheld is true.")
			Attribute("content_withheld", Boolean, "True when the message is withheld because the session may not read sensitive content.")
			Attribute("expires_at", String, "RFC3339 time the acknowledgement link expires.", func() {
				Format(FormatDateTime)
			})
			Attribute("acknowledged", Boolean, "Whether this challenge has already been acknowledged.")
			Required("message", "acknowledged")
		})

		HTTP(func() {
			POST("/rpc/risk.getPolicyChallenge")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskPolicyChallenge")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyChallenges")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		// mutation, not query: the token is a POST body (it is sensitive, so it
		// cannot live in a GET URL). The generated query cache key is built from
		// URL/query params only and would omit the body, so two different tokens
		// in one session would collide on the same key and return stale data.
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskGetPolicyChallenge", "type": "mutation"}`)
	})

	Method("declineRiskPolicyChallenge", func() {
		Description("Decline a risk policy warn/challenge from a warning-link token: invalidate the link and mark the challenge declined. The blocked action stays blocked.")
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
			Attribute("ack_token", String, "Acknowledgement token generated when a warn policy challenged the action.")
			Required("ack_token")
		})

		Result(func() {
			Attribute("declined", Boolean, "Whether the challenge is now declined.")
			Required("declined")
		})

		HTTP(func() {
			POST("/rpc/risk.declinePolicyChallenge")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "declineRiskPolicyChallenge")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyChallenges")
		Meta("openapi:extension:x-speakeasy-name-override", "decline")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskDeclinePolicyChallenge", "type": "mutation"}`)
	})

	Method("getRiskBlock", func() {
		Description("Get a tool call block by its risk result ID for the durable block page.")
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
			Attribute("id", String, "The block ID (the underlying risk result ID).", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(RiskBlock)

		HTTP(func() {
			GET("/rpc/risk.getBlock")
			security.SessionHeader()
			Param("id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskBlock")
		Meta("openapi:extension:x-speakeasy-group", "risk.blocks")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskGetBlock", "type": "query"}`)
	})

	Method("submitRiskBlockFeedback", func() {
		Description("Record thumbs-up/thumbs-down feedback for a tool call block from the block page.")
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
			Attribute("id", String, "The block ID (the underlying risk result ID).", func() {
				Format(FormatUUID)
			})
			Attribute("sentiment", String, "Feedback sentiment.", func() {
				Enum("up", "down")
			})
			Required("id", "sentiment")
		})

		Result(RiskBlock)

		HTTP(func() {
			PUT("/rpc/risk.submitBlockFeedback")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "submitRiskBlockFeedback")
		Meta("openapi:extension:x-speakeasy-group", "risk.blocks")
		Meta("openapi:extension:x-speakeasy-name-override", "submitFeedback")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskSubmitBlockFeedback", "type": "mutation"}`)
	})

	Method("listRiskPolicyBypassRequests", func() {
		Description("List current risk policy bypass request workflow records.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("policy_id", String, "Optional risk policy ID filter.", func() {
				Format(FormatUUID)
			})
			Attribute("status", String, "Optional request status filter.", func() {
				Enum("requested", "approved", "denied", "revoked")
			})
		})

		Result(ListRiskPolicyBypassRequestsResult)

		HTTP(func() {
			GET("/rpc/risk.listPolicyBypassRequests")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("policy_id")
			Param("status")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskPolicyBypassRequests")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyBypassRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListPolicyBypassRequests"}`)
	})

	Method("approveRiskPolicyBypassRequest", func() {
		Description("Approve a risk policy bypass request for the requested policy target.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The bypass request ID.", func() {
				Format(FormatUUID)
			})
			Attribute("granted_principal_urns", ArrayOf(String), "Principal URNs to grant bypass access to. Defaults to the requester when omitted.")
			Required("id")
		})

		Result(RiskPolicyBypassRequest)

		HTTP(func() {
			POST("/rpc/risk.approvePolicyBypassRequest")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskPolicyBypassApprovalRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "approveRiskPolicyBypassRequest")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyBypassRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "approve")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskApprovePolicyBypassRequest", "type": "mutation"}`)
	})

	Method("denyRiskPolicyBypassRequest", func() {
		Description("Deny a risk policy bypass request, updating workflow state.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The bypass request ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(RiskPolicyBypassRequest)

		HTTP(func() {
			POST("/rpc/risk.denyPolicyBypassRequest")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskIDRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "denyRiskPolicyBypassRequest")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyBypassRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "deny")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskDenyPolicyBypassRequest", "type": "mutation"}`)
	})

	Method("revokeRiskPolicyBypassRequest", func() {
		Description("Revoke a previously approved risk policy bypass request.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The bypass request ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(RiskPolicyBypassRequest)

		HTTP(func() {
			POST("/rpc/risk.revokePolicyBypassRequest")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskIDRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "revokeRiskPolicyBypassRequest")
		Meta("openapi:extension:x-speakeasy-group", "risk.policyBypassRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "revoke")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskRevokePolicyBypassRequest", "type": "mutation"}`)
	})

	Method("listRiskPolicyApprovals", func() {
		Description("List tool approval requests held by require_approval policies, newest first. Org admins see every request; others see requests they can approve and their own.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("status", String, "Optional status filter. An open request past its window counts as expired.", func() {
				Enum("blocked", "pending", "approved", "denied", "consumed", "expired")
			})
			Attribute("cursor", String, "Continue after this approval request ID.", func() {
				Format(FormatUUID)
			})
			Attribute("limit", Int32, "Maximum number of requests to return.", func() {
				Minimum(1)
				Maximum(100)
				Default(50)
			})
		})

		Result(ListRiskPolicyApprovalsResult)

		HTTP(func() {
			GET("/rpc/risk.listApprovals")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("status")
			Param("cursor")
			Param("limit")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskPolicyApprovals")
		Meta("openapi:extension:x-speakeasy-group", "risk.approvals")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListApprovals"}`)
	})

	Method("getRiskPolicyApproval", func() {
		Description("Get one tool approval request, including a preview of the call's arguments.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The approval request ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(RiskPolicyApproval)

		HTTP(func() {
			GET("/rpc/risk.getApproval")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRiskPolicyApproval")
		Meta("openapi:extension:x-speakeasy-group", "risk.approvals")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskGetApproval"}`)
	})

	Method("decideRiskPolicyApproval", func() {
		Description("Approve or deny a pending tool approval request. Only a listed approver may decide, and never the person who made the call. An approval releases one retry of the exact call.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The approval request ID.", func() {
				Format(FormatUUID)
			})
			Attribute("decision", String, "The decision.", func() {
				Enum("approve", "deny")
			})
			Attribute("note", String, "Optional message for the agent.", func() {
				MaxLength(500)
			})
			Required("id", "decision")
		})

		Result(RiskPolicyApproval)

		HTTP(func() {
			POST("/rpc/risk.decideApproval")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskPolicyApprovalDecisionRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "decideRiskPolicyApproval")
		Meta("openapi:extension:x-speakeasy-group", "risk.approvals")
		Meta("openapi:extension:x-speakeasy-name-override", "decide")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskDecideApproval", "type": "mutation"}`)
	})

	Method("triggerRiskAnalysis", func() {
		Description("Manually trigger risk analysis for a policy, starting or signaling the drain workflow. Defaults to the most recent 100 unanalyzed messages; pass `limit=0` to backfill every unanalyzed message.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The policy ID.", func() {
				Format(FormatUUID)
			})
			Attribute("limit", Int32, "Cap the backfill at the most recent N unanalyzed messages. Defaults to 100 (the recent-N drain budget). Pass 0 to request a full backfill of every unanalyzed message.", func() {
				Minimum(0)
				Default(100)
			})
			Required("id")
		})

		HTTP(func() {
			POST("/rpc/risk.triggerPolicy")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "triggerRiskAnalysis")
		Meta("openapi:extension:x-speakeasy-group", "risk.policies")
		Meta("openapi:extension:x-speakeasy-name-override", "trigger")
	})

	Method("createCustomDetectionRule", func() {
		Description("Create a custom regex-backed detection rule for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("rule_id", String, "Stable rule identifier, prefixed with `custom.`.")
			Attribute("title", String, "Human-readable title for the rule.")
			Attribute("description", String, "Description of what the rule detects.")
			Attribute("detection_expr", String, "CEL detection predicate: a boolean expression over message fields whose true verdict produces a finding.")
			Attribute("regex", String, "Deprecated legacy RE2 regex pattern; superseded by detection_expr. Accepted for backward compatibility.")
			Attribute("severity", String, "Severity level for findings produced by this rule.", func() {
				Enum("info", "low", "medium", "high", "critical")
				Default("medium")
			})
			Required("rule_id", "title")
		})

		Result(shared.RiskCustomDetectionRule)

		HTTP(func() {
			POST("/rpc/risk.createCustomRule")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createCustomDetectionRule")
		Meta("openapi:extension:x-speakeasy-group", "risk.customRules")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskCreateCustomDetectionRule", "type": "mutation"}`)
	})

	Method("listCustomDetectionRules", func() {
		Description("List custom detection rules for the current project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListCustomDetectionRulesResult)

		HTTP(func() {
			GET("/rpc/risk.listCustomRules")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listCustomDetectionRules")
		Meta("openapi:extension:x-speakeasy-group", "risk.customRules")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListCustomDetectionRules", "type": "query"}`)
	})

	Method("getCustomDetectionRule", func() {
		Description("Get a custom detection rule by ID.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The custom detection rule ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		Result(shared.RiskCustomDetectionRule)

		HTTP(func() {
			GET("/rpc/risk.getCustomRule")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getCustomDetectionRule")
		Meta("openapi:extension:x-speakeasy-group", "risk.customRules")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskGetCustomDetectionRule", "type": "query"}`)
	})

	Method("updateCustomDetectionRule", func() {
		Description("Update a custom detection rule.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The custom detection rule ID.", func() {
				Format(FormatUUID)
			})
			Attribute("title", String, "Human-readable title for the rule.")
			Attribute("description", String, "Description of what the rule detects.")
			Attribute("detection_expr", String, "CEL detection predicate: a boolean expression over message fields whose true verdict produces a finding.")
			Attribute("regex", String, "Deprecated legacy RE2 regex pattern; superseded by detection_expr. Accepted for backward compatibility.")
			Attribute("severity", String, "Severity level for findings produced by this rule.", func() {
				Enum("info", "low", "medium", "high", "critical")
			})
			Required("id", "title", "severity")
		})

		Result(shared.RiskCustomDetectionRule)

		HTTP(func() {
			POST("/rpc/risk.updateCustomRule")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateCustomDetectionRule")
		Meta("openapi:extension:x-speakeasy-group", "risk.customRules")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskUpdateCustomDetectionRule", "type": "mutation"}`)
	})

	Method("deleteCustomDetectionRule", func() {
		Description("Delete a custom detection rule.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The custom detection rule ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		HTTP(func() {
			POST("/rpc/risk.deleteCustomRule")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Body(RiskIDRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteCustomDetectionRule")
		Meta("openapi:extension:x-speakeasy-group", "risk.customRules")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskDeleteCustomDetectionRule", "type": "mutation"}`)
	})

	Method("listRiskExclusions", func() {
		Description("List risk exclusions for the current project. Optionally filter to a single policy.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("risk_policy_id", String, "Filter to exclusions bound to this policy. Omit to return all exclusions (global plus every policy).", func() {
				Format(FormatUUID)
			})
		})

		Result(ListRiskExclusionsResult)

		HTTP(func() {
			GET("/rpc/risk.listExclusions")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("risk_policy_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskExclusions")
		Meta("openapi:extension:x-speakeasy-group", "risk.exclusions")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListExclusions", "type": "query"}`)
	})

	Method("createRiskExclusion", func() {
		Description("Create a risk exclusion. Omit risk_policy_id to create a global exclusion that applies to every policy in the project.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("risk_policy_id", String, "Bind the exclusion to a single policy. Omit for a global (project-wide) exclusion.", func() {
				Format(FormatUUID)
			})
			Attribute("match_type", String, "How match_value is interpreted.", func() {
				shared.RiskExclusionMatchTypeEnum()
			})
			Attribute("match_value", String, "The value matched against findings, interpreted per match_type.")
			Attribute("rule_id_filter", String, "Optional: only apply within this rule_id. Empty means any.", func() {
				Default("")
			})
			Attribute("source_filter", String, "Optional: only apply within this source. Empty means any.", func() {
				Default("")
			})
			Attribute("enabled", Boolean, "Whether the exclusion is active.", func() {
				Default(true)
			})
			Required("match_type", "match_value")
		})

		Result(shared.RiskExclusion)

		HTTP(func() {
			POST("/rpc/risk.createExclusions")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createRiskExclusion")
		Meta("openapi:extension:x-speakeasy-group", "risk.exclusions")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskCreateExclusion", "type": "mutation"}`)
	})

	Method("updateRiskExclusion", func() {
		Description("Update a risk exclusion.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The exclusion ID.", func() {
				Format(FormatUUID)
			})
			Attribute("risk_policy_id", String, "Bind the exclusion to a single policy. Omit for a global (project-wide) exclusion.", func() {
				Format(FormatUUID)
			})
			Attribute("match_type", String, "How match_value is interpreted.", func() {
				shared.RiskExclusionMatchTypeEnum()
			})
			Attribute("match_value", String, "The value matched against findings, interpreted per match_type.")
			Attribute("rule_id_filter", String, "Optional: only apply within this rule_id. Empty means any.", func() {
				Default("")
			})
			Attribute("source_filter", String, "Optional: only apply within this source. Empty means any.", func() {
				Default("")
			})
			// No default: an omitted `enabled` must leave the exclusion's
			// current state untouched rather than silently re-enabling it.
			Attribute("enabled", Boolean, "Whether the exclusion is active. Omit to leave unchanged.")
			Required("id", "match_type", "match_value")
		})

		Result(shared.RiskExclusion)

		HTTP(func() {
			PUT("/rpc/risk.updateExclusions")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateRiskExclusion")
		Meta("openapi:extension:x-speakeasy-group", "risk.exclusions")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskUpdateExclusion", "type": "mutation"}`)
	})

	Method("deleteRiskExclusion", func() {
		Description("Delete a risk exclusion. Previously suppressed findings are restored.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The exclusion ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
		})

		HTTP(func() {
			DELETE("/rpc/risk.deleteExclusions")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteRiskExclusion")
		Meta("openapi:extension:x-speakeasy-group", "risk.exclusions")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskDeleteExclusion", "type": "mutation"}`)
	})

	Method("suggestCustomDetectionRule", func() {
		Description("Suggest a custom detection rule (rule_id, title, description, regex, severity) from a natural-language prompt. Calls the configured LLM with a JSON-schema constrained response so the dashboard can prefill the create form.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("prompt", String, "Natural-language description of what the rule should detect.", func() {
				MinLength(3)
				MaxLength(500)
			})
			Attribute("existing_rule_ids", ArrayOf(String), "Existing built-in and custom rule ids the suggested id must avoid colliding with.")
			Required("prompt")
		})

		Result(SuggestCustomDetectionRuleResult)

		HTTP(func() {
			POST("/rpc/risk.suggestCustomRules")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "suggestCustomDetectionRule")
		Meta("openapi:extension:x-speakeasy-group", "risk.customRules")
		Meta("openapi:extension:x-speakeasy-name-override", "suggest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskSuggestCustomRule", "type": "mutation"}`)
	})

	Method("suggestExclusion", func() {
		Description("Suggest a risk exclusion (match_type, match_value, filters) from a natural-language prompt, a batch of example findings, or both. Calls the configured LLM with a JSON-schema constrained response so the dashboard can prefill the create exclusion form. At least one of prompt or finding_ids is required.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("prompt", String, "Natural-language description of the findings to stop flagging. Optional when finding_ids is provided.", func() {
				MinLength(3)
				MaxLength(500)
			})
			Attribute("known_rule_ids", ArrayOf(String), "Built-in and custom rule ids the suggestion may reference in rule_id filters.")
			Attribute("finding_ids", ArrayOf(String), "IDs of example findings (e.g. a multiselect batch) to derive a suggestion from. Looked up server-side rather than trusted from the client, but only rule_id/source cross into the suggestion — a finding's matched value (a detected secret/PII value the caller hasn't reviewed) is never read for this, so batch-derived suggestions are rule_id/source scoped rather than exact-value. Optional when prompt is provided.", func() {
				MaxLength(50)
			})
		})

		Result(SuggestExclusionResult)

		HTTP(func() {
			POST("/rpc/risk.suggestExclusion")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "suggestExclusion")
		Meta("openapi:extension:x-speakeasy-group", "risk.exclusions")
		Meta("openapi:extension:x-speakeasy-name-override", "suggest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskSuggestExclusion", "type": "mutation"}`)
	})

	Method("testDetectionRule", func() {
		Description("Run a single detection rule against pasted sample text and return any matches. Reuses the same scanner code (gitleaks, Presidio, prompt-injection, custom regex) that the analyzer runs in production so the playground match shape mirrors the chat-message path.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("rule_id", String, "Rule identifier to evaluate (e.g. `secret.aws_access_token`, `pii.email_address`, `custom.acme_token`).", func() {
				MinLength(1)
				MaxLength(200)
			})
			Attribute("text", String, "Sample text to scan.", func() {
				MinLength(1)
				MaxLength(50000)
			})
			Attribute("detection_expr", String, "CEL detection predicate for `custom.*` rule ids, evaluated against the sample message.")
			Required("rule_id", "text")
		})

		Result(TestDetectionRuleResult)

		HTTP(func() {
			POST("/rpc/risk.testRule")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "testDetectionRule")
		Meta("openapi:extension:x-speakeasy-group", "risk.rules")
		Meta("openapi:extension:x-speakeasy-name-override", "test")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskTestDetectionRule", "type": "mutation"}`)
	})

	Method("evaluatePromptGuardrail", func() {
		Description("Replay a prompt_based guardrail against a single chat session and return the LLM judge's per-message verdict. The guardrail (prompt + judge config + message-type scope + CEL scope) is passed inline so the policy-eval workbench can evaluate an unsaved draft before a policy exists. This path is read-only: it never writes risk_results, publishes to the outbox, or enforces. It exists purely to tune a guardrail against real transcripts. Judges only the chat's latest generation and at most the first 200 in-scope messages in transcript order; message-type scoping and CEL scope predicates are both applied.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("chat_id", String, "The chat session to replay the guardrail against.", func() {
				Format(FormatUUID)
			})
			Attribute("prompt", String, "The guardrail prompt the LLM judge evaluates each in-scope message against.", func() {
				MinLength(1)
				MaxLength(10000)
			})
			Attribute("model_config", shared.RiskPolicyModelConfig, "Optional per-policy LLM-judge model configuration. Omit for the default judge model.")
			Attribute("message_types", ArrayOf(String), "Message types to judge (user_message, assistant_message, tool_request, tool_response, prompt_attachment), matching a policy's message_types. When empty or omitted, judges all supported types.")
			Attribute("scope_include", String, "CEL scope predicate: the replay judges a message only when this boolean expression is true (in addition to message_types). Omit/empty means all messages are in scope.")
			Attribute("scope_exempt", String, "CEL exemption predicate: the replay skips a message when this boolean expression is true. Omit/empty means no inline exemption.")
			Required("chat_id", "prompt")
		})

		Result(PromptGuardrailEvalResult)

		HTTP(func() {
			POST("/rpc/riskEvals.evaluate")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "evaluatePromptGuardrail")
		Meta("openapi:extension:x-speakeasy-group", "risk.evals")
		Meta("openapi:extension:x-speakeasy-name-override", "evaluate")
		// A query hook (not a mutation): the replay is idempotent and read-only,
		// so react-query caches each (guardrail, chat) result by request — the
		// per-guardrail-hash badge/transcript cache the workbench relies on.
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskEvaluatePromptGuardrail", "type": "query"}`)
	})

	Method("saveRiskEvalReview", func() {
		Description("Record (or replace) the current reviewer's ground-truth verdict for one chat session under a prompt-based policy. This is the durable regression set the eval workbench scores the live guardrail against. Upserts: a reviewer has at most one verdict per session per policy.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("policy_id", String, "The prompt-based policy the verdict belongs to.", func() {
				Format(FormatUUID)
			})
			Attribute("chat_id", String, "The chat session being judged.", func() {
				Format(FormatUUID)
			})
			Attribute("verdict", String, "The reviewer's ground-truth verdict for this session.", func() {
				shared.RiskPolicyEvalVerdictEnum()
			})
			Required("policy_id", "chat_id", "verdict")
		})

		Result(shared.RiskPolicyEvalReview)

		HTTP(func() {
			POST("/rpc/riskEvals.saveReview")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "saveRiskEvalReview")
		Meta("openapi:extension:x-speakeasy-group", "risk.evals")
		Meta("openapi:extension:x-speakeasy-name-override", "saveReview")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskSaveEvalReview", "type": "mutation"}`)
	})

	Method("listRiskEvalReviews", func() {
		Description("List the active regression set for a prompt-based policy: every reviewer's current ground-truth verdicts.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("policy_id", String, "The policy whose review set to list.", func() {
				Format(FormatUUID)
			})
			Required("policy_id")
		})

		Result(ListRiskEvalReviewsResult)

		HTTP(func() {
			GET("/rpc/riskEvals.listReviews")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("policy_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRiskEvalReviews")
		Meta("openapi:extension:x-speakeasy-group", "risk.evals")
		Meta("openapi:extension:x-speakeasy-name-override", "listReviews")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskListEvalReviews", "type": "query"}`)
	})

	Method("deleteRiskEvalReview", func() {
		Description("Remove the current reviewer's verdict for one session (the toggle-off path). A reviewer can only clear their own verdict.")

		Payload(func() {
			security.ByKeyPayload()
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("policy_id", String, "The policy the verdict belongs to.", func() {
				Format(FormatUUID)
			})
			Attribute("chat_id", String, "The chat session whose verdict to clear.", func() {
				Format(FormatUUID)
			})
			Required("policy_id", "chat_id")
		})

		HTTP(func() {
			DELETE("/rpc/riskEvals.deleteReview")
			security.ByKeyHeader()
			security.SessionHeader()
			security.ProjectHeader()
			Param("policy_id")
			Param("chat_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteRiskEvalReview")
		Meta("openapi:extension:x-speakeasy-group", "risk.evals")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteReview")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RiskDeleteEvalReview", "type": "mutation"}`)
	})
})

var ListRiskEvalReviewsResult = Type("ListRiskEvalReviewsResult", func() {
	Attribute("reviews", ArrayOf(shared.RiskPolicyEvalReview), "The active review set for the policy.")
	Required("reviews")
})

var PromptGuardrailMessageVerdict = Type("PromptGuardrailMessageVerdict", func() {
	Description("The LLM judge's verdict for one in-scope message in the replayed session.")

	Attribute("message_id", String, "The chat message ID.", func() {
		Format(FormatUUID)
	})
	Attribute("seq", Int64, "Message sequence within the chat generation, ascending.")
	Attribute("message_type", String, "The judged message type (user_message, assistant_message, tool_request, tool_response, prompt_attachment).")
	Attribute("tool_name", String, "Tool name for a single-call tool_request message; empty otherwise.")
	Attribute("matched", Boolean, "True when the guardrail flagged this message.")
	Attribute("confidence", Float64, "Judge confidence in [0,1]; 0 when not matched.")
	Attribute("rationale", String, "One-sentence judge rationale; empty when not matched.")
	Attribute("latency_ms", Int64, "Wall-clock latency for judging this message, in milliseconds.")
	Attribute("cost_usd", Float64, "OpenRouter cost for judging this message, in USD. Zero when cost was not returned.")
	Attribute("prompt_tokens", Int, "Prompt tokens billed for this judge call.")
	Attribute("completion_tokens", Int, "Completion tokens billed for this judge call.")
	Attribute("total_tokens", Int, "Total tokens billed for this judge call.")

	Required("message_id", "seq", "message_type", "matched", "confidence", "rationale", "latency_ms", "cost_usd", "prompt_tokens", "completion_tokens", "total_tokens")
})

var PromptGuardrailEvalResult = Type("PromptGuardrailEvalResult", func() {
	Description("The result of replaying a prompt guardrail against one chat session. Read-only: no findings are persisted.")

	Attribute("chat_id", String, "The chat session that was replayed.", func() {
		Format(FormatUUID)
	})
	Attribute("flagged", Boolean, "True when the guardrail flagged at least one in-scope message.")
	Attribute("judged_count", Int, "Number of in-scope messages the judge evaluated.")
	Attribute("in_scope_message_count", Int, "Total number of messages matching the guardrail scope before the replay limit.")
	Attribute("message_limit_hit", Boolean, "True when the replay judged only the first 200 in-scope messages.")
	Attribute("total_cost_usd", Float64, "Total OpenRouter cost across in-scope judge calls, in USD.")
	Attribute("total_latency_ms", Int64, "Aggregate judge latency overhead across in-scope messages, computed as the sum of per-message judge latencies.")
	Attribute("verdicts", ArrayOf(PromptGuardrailMessageVerdict), "Per-message verdicts for in-scope messages, ordered by seq.")

	Required("chat_id", "flagged", "judged_count", "in_scope_message_count", "message_limit_hit", "total_cost_usd", "total_latency_ms", "verdicts")
})

var SuggestCustomDetectionRuleResult = Type("SuggestCustomDetectionRuleResult", func() {
	Attribute("rule_id", String, "Suggested stable identifier, prefixed with `custom.`.")
	Attribute("title", String, "Short, human-friendly title for the rule.")
	Attribute("description", String, "Description of what the rule detects and why it matters.")
	Attribute("detection_expr", String, "Suggested CEL detection predicate.")
	Attribute("regex", String, "Deprecated legacy regex suggestion; superseded by detection_expr. Present for backward compatibility.")
	Attribute("severity", String, "Suggested severity level.", func() {
		Enum("info", "low", "medium", "high", "critical")
	})
	Required("rule_id", "title", "description", "regex", "severity")
})

var SuggestExclusionResult = Type("SuggestExclusionResult", func() {
	Attribute("match_type", String, "How match_value is interpreted (exact, regex, rule_id, source, entity_type).")
	Attribute("match_value", String, "The value matched against findings, interpreted per match_type.")
	Attribute("rule_id_filter", String, "Only apply within this rule_id. Empty means any.")
	Attribute("source_filter", String, "Only apply within this source. Empty means any.")
	Required("match_type", "match_value")
})

var TestDetectionRuleMatch = Type("TestDetectionRuleMatch", func() {
	Attribute("rule_id", String, "Canonical rule id of the match (may differ from the requested rule id when one input matches multiple rules).")
	Attribute("description", String, "Human-readable description of why this match was flagged.")
	Attribute("match", String, "Matched substring of the sample.")
	Attribute("start_pos", Int, "Inclusive start byte offset of the match in the sample.")
	Attribute("end_pos", Int, "Exclusive end byte offset of the match in the sample.")
	Attribute("source", String, "Detection source (e.g. `gitleaks`, `presidio`, `prompt_injection`, `custom`).")
	Attribute("confidence", Float64, "Confidence score in the range 0.0 to 1.0.")
	Attribute("tags", ArrayOf(String), "Tags from the underlying rule.")
	Required("rule_id", "match", "start_pos", "end_pos", "source", "confidence")
})

var TestDetectionRuleResult = Type("TestDetectionRuleResult", func() {
	Attribute("matches", ArrayOf(TestDetectionRuleMatch), "Matches the rule found in the sample.")
	Attribute("supported", Boolean, "False when the rule has no text-only detector (e.g. `shadow_mcp`, `destructive_tool`).")
	Attribute("reason", String, "Why the rule isn't supported when `supported` is false.")
	Required("matches", "supported")
})

var ListRiskPoliciesResult = Type("ListRiskPoliciesResult", func() {
	Attribute("policies", ArrayOf(shared.RiskPolicy), "The list of risk policies.")
	Required("policies")
})

var RiskMCPPlatformTool = Type("RiskMCPPlatformTool", func() {
	Attribute("name", String, "The Platform MCP tool name.")
	Attribute("annotations", shared.ToolAnnotations, "MCP behavior annotations from the code-owned descriptor.")
	Required("name")
})

var RiskMCPPlatformToolset = Type("RiskMCPPlatformToolset", func() {
	Attribute("id", String, "The stable policy-scope identity for this Platform MCP toolset.", func() {
		Format(FormatUUID)
	})
	Attribute("slug", String, "The reserved Platform MCP toolset slug.")
	Attribute("name", String, "The display name for this Platform MCP toolset.")
	Attribute("tools", ArrayOf(RiskMCPPlatformTool), "The code-owned tools in this Platform MCP toolset.")
	Required("id", "slug", "name", "tools")
})

var ListMCPPlatformToolsetsResult = Type("ListMCPPlatformToolsetsResult", func() {
	Attribute("toolsets", ArrayOf(RiskMCPPlatformToolset), "The available Platform MCP policy scope targets.")
	Required("toolsets")
})

var BuiltinExclusionEntry = Type("BuiltinExclusionEntry", func() {
	Description("One rule in the built-in exclusion library. Deliberately omits internal detection-engine identifiers (sources, rule ids) so they are not exposed to end users.")
	Attribute("id", String, "Stable rule id.")
	Attribute("reason", String, "Label surfaced when this rule suppresses a finding.")
	Attribute("description", String, "Human rationale for why these values are known-safe.")
	Attribute("samples", ArrayOf(String), "Example values — published test/documentation data, never real secrets.")
	Required("id", "reason", "description")
})

var BuiltinExclusionCategory = Type("BuiltinExclusionCategory", func() {
	Description("A named group of built-in exclusion rules.")
	Attribute("label", String, "Human category label, e.g. \"Test credit cards\".")
	Attribute("entries", ArrayOf(BuiltinExclusionEntry), "The rules in this category.")
	Required("label", "entries")
})

var ListBuiltinExclusionsResult = Type("ListBuiltinExclusionsResult", func() {
	Attribute("version", String, "Catalog checksum/version, for provenance.")
	Attribute("categories", ArrayOf(BuiltinExclusionCategory), "The library grouped by category.")
	Required("version", "categories")
})

var ListRiskExclusionsResult = Type("ListRiskExclusionsResult", func() {
	Attribute("exclusions", ArrayOf(shared.RiskExclusion), "The list of risk exclusions.")
	Required("exclusions")
})

var ListCustomDetectionRulesResult = Type("ListCustomDetectionRulesResult", func() {
	Attribute("rules", ArrayOf(shared.RiskCustomDetectionRule), "The list of custom detection rules.")
	Required("rules")
})

var ListRiskResultsResult = Type("ListRiskResultsResult", func() {
	Attribute("results", ArrayOf(shared.RiskResult), "The list of risk results.")
	Attribute("total_count", Int64, "Total number of findings matching the filters across all non-deleted policies.")
	Attribute("next_cursor", String, "Cursor for the next page of results.")
	Required("results", "total_count")
})

var RiskUnmaskResultResult = Type("RiskUnmaskResultResult", func() {
	Attribute("id", String, "The risk result ID.", func() {
		Format(FormatUUID)
	})
	Attribute("match", String, "The plaintext matched secret or sensitive data for this result. Empty string when the finding has no top-level match (e.g. a spans-only finding).")
	Attribute("reveal_state", String, "Whether plaintext was revealed or the MCP finding evidence is unavailable or expired.", func() {
		Enum("available", "evidence_not_stored")
	})
	Required("id", "match", "reveal_state")
})

var RiskRevealPayloadResult = Type("RiskRevealPayloadResult", func() {
	Attribute("id", String, "The risk result ID.", func() {
		Format(FormatUUID)
	})
	Attribute("reveal_state", String, "Whether the payload was revealed or its evidence is unavailable or expired.", func() {
		Enum("available", "evidence_not_stored")
	})
	Attribute("execution_id", String, "The mediated execution the payload belongs to.")
	Attribute("phase", String, "Execution phase the payload was scanned in (request or response).")
	Attribute("payload", String, "The exact text the scanners inspected: the tools/call arguments JSON for a request, or the extracted result text for a response. Empty when reveal_state is evidence_not_stored.")
	Attribute("expires_at", String, "When the stored payload is deleted. Absent when reveal_state is evidence_not_stored.", func() {
		Format(FormatDateTime)
	})
	Required("id", "reveal_state", "payload")
})

var ListRiskResultsForAgentResult = Type("ListRiskResultsForAgentResult", func() {
	Attribute("results", ArrayOf(shared.RiskResultRedacted), "The list of risk results with match content redacted to opaque fingerprints.")
	Attribute("total_count", Int64, "Total number of findings matching the filters across all non-deleted policies.")
	Attribute("next_cursor", String, "Cursor for the next page of results.")
	Required("results", "total_count")
})

var ListRiskResultsByChatResult = Type("ListRiskResultsByChatResult", func() {
	Attribute("chats", ArrayOf(shared.RiskChatSummary), "Risk results grouped by chat.")
	Attribute("next_cursor", String, "Cursor for the next page of results.")
	Required("chats")
})

var RiskOverviewResult = Type("RiskOverviewResult", func() {
	Attribute("from", String, "Inclusive start of the overview window.", func() {
		Format(FormatDateTime)
	})
	Attribute("to", String, "Exclusive end of the overview window.", func() {
		Format(FormatDateTime)
	})
	Attribute("findings", Int64, "Policy findings in the window.")
	Attribute("flagged_sessions", Int64, "Chat sessions with at least one finding in the window.")
	Attribute("top_categories", ArrayOf(RiskOverviewCategory), "Top policy categories by finding count.")
	Attribute("top_users", ArrayOf(RiskOverviewUser), "Top users by finding count.")
	Attribute("top_rules", ArrayOf(RiskRuleBreakdownEntry), "Top rule_ids by finding count.")
	Attribute("time_series_findings", ArrayOf(RiskOverviewTimeSeriesFinding), "Time-series finding counts by category in the window.")

	Required("from", "to", "findings", "flagged_sessions", "top_categories", "top_users", "top_rules", "time_series_findings")
})

var RiskOverviewCategory = Type("RiskOverviewCategory", func() {
	Attribute("category", String, "Policy category key.")
	Attribute("findings", Int64, "Finding count for this category.")

	Required("category", "findings")
})

var RiskCategoryDefinition = Type("RiskCategoryDefinition", func() {
	Description("One canonical risk category and how findings are classified into it.")

	Attribute("key", String, "Canonical category key (e.g. 'secrets', 'pii', 'shadow_mcp').")
	Attribute("label", String, "Human-readable category label for UI rendering.")
	Attribute("description", String, "Plain-English description of what this category covers.")
	Attribute("icon", String, "Lucide icon name suggested for this category.")
	Attribute("source", String, "When non-empty, findings whose source equals this value belong to this category.")
	Attribute("rule_ids", ArrayOf(String), "When non-empty, findings whose rule_id is in this exact list belong to this category. Checked before rule_id_prefix.")
	Attribute("rule_id_prefix", String, "When non-empty, findings whose rule_id starts with this prefix belong to this category. The catch-all for a family (e.g. 'pii.').")
	Attribute("recommended_scope_include", String, "Centrally recommended CEL scope predicate for this category; empty = no include restriction.")
	Attribute("recommended_scope_exempt", String, "Centrally recommended CEL exemption predicate; empty = no exemption.")
	Attribute("recommended_scope_rationale", String, "User-facing explanation of the recommended scope and the consequences of disabling it. Empty when the category has no recommendation.")
	Attribute("recommended_scope_applicable", Boolean, "False when the category is session-scoped and message scoping does not apply (e.g. account_identity).")

	Required("key", "label", "description", "icon", "source", "rule_ids", "rule_id_prefix", "recommended_scope_include", "recommended_scope_exempt", "recommended_scope_rationale", "recommended_scope_applicable")
})

var RiskCategoriesResult = Type("RiskCategoriesResult", func() {
	Description("Canonical risk category definitions used to classify findings, in classification-priority order. Consumers should iterate in order and pick the first match.")

	Attribute("categories", ArrayOf(RiskCategoryDefinition), "Categories in classification-priority order. The last entry is the 'custom' fallback for findings that match none of the others.")
	Attribute("recommended_scopes_version", Int64, "Version of the recommended-scope registry; bumps when any recommendation changes.")

	Required("categories", "recommended_scopes_version")
})

var RiskPreset = Type("RiskPreset", func() {
	Description("One use-case preset a risk policy can start from.")

	Attribute("id", String, "Stable preset identifier (e.g. 'secrets_and_credentials').")
	Attribute("label", String, "Human-readable preset name.")
	Attribute("description", String, "What the preset protects against, in plain language.")
	Attribute("policy_type", String, "Policy type the preset creates.", func() {
		Enum("standard", "prompt_based")
	})
	Attribute("sources", ArrayOf(String), "Detector sources enabled by a standard preset; empty for prompt-based presets.")
	Attribute("presidio_entities", ArrayOf(String), "Presidio entities enabled when sources include presidio.")
	Attribute("action", String, "Default enforcement action.", func() {
		Enum("flag", "warn", "block", "quarantine")
	})
	Attribute("score", Float64, "Default CVSS-style severity (0.1-10).")
	Attribute("prompt", String, "Judge instruction for a prompt-based preset; empty otherwise.")
	Attribute("user_message", String, "Default message shown to the user when the policy warns or blocks; empty when none.")
	Attribute("requires_approved_email_domains", Boolean, "True when the preset is inert until approved_email_domains is supplied.")

	Required("id", "label", "description", "policy_type", "sources", "presidio_entities", "action", "score", "prompt", "user_message", "requires_approved_email_domains")
})

var RiskPresetsResult = Type("RiskPresetsResult", func() {
	Attribute("presets", ArrayOf(RiskPreset), "Presets in display order.")
	Required("presets")
})

var RiskPresetMatch = Type("RiskPresetMatch", func() {
	Attribute("preset_id", String, "Preset identifier.")
	Attribute("label", String, "Preset label.")
	Attribute("confidence", Float64, "Fit between 0 and 1.")
	Required("preset_id", "label", "confidence")
})

var SuggestRiskPolicyResult = Type("SuggestRiskPolicyResult", func() {
	Description("A policy draft derived from a plain-language description. The fields mirror createRiskPolicy so the dashboard can prefill the create form.")

	Attribute("preset_id", String, "Matched preset identifier; empty when the draft is a bespoke prompt-based guardrail.")
	Attribute("policy_type", String, "Policy type of the draft.", func() {
		Enum("standard", "prompt_based")
	})
	Attribute("name", String, "Suggested policy name.")
	Attribute("action", String, "Suggested enforcement action.", func() {
		Enum("flag", "warn", "block", "quarantine")
	})
	Attribute("score", Float64, "Suggested CVSS-style severity (0.1-10).")
	Attribute("sources", ArrayOf(String), "Detector sources for a standard draft; empty for prompt-based drafts.")
	Attribute("presidio_entities", ArrayOf(String), "Presidio entities for a standard draft that includes presidio.")
	Attribute("prompt", String, "Judge instruction for a prompt-based draft; empty otherwise.")
	Attribute("user_message", String, "Suggested user-facing message when the policy warns or blocks; empty when none.")
	Attribute("rationale", String, "Why this draft was chosen.")
	Attribute("confidence", Float64, "Fit between 0 and 1; 0 for a bespoke draft.")
	Attribute("alternatives", ArrayOf(RiskPresetMatch), "Other presets that partially matched, best first.")

	Required("preset_id", "policy_type", "name", "action", "score", "sources", "presidio_entities", "prompt", "user_message", "rationale", "confidence", "alternatives")
})

var ExprCompileResult = Type("ExprCompileResult", func() {
	Description("The result of compiling a single CEL expression for the editor.")

	Attribute("ok", Boolean, "True when the expression compiled successfully.")
	Attribute("error", String, "Compiler error message when ok is false; empty otherwise.")

	Required("ok", "error")
})

var RiskRuleBreakdownEntry = Type("RiskRuleBreakdownEntry", func() {
	Attribute("rule_id", String, "Rule identifier (e.g. 'secret.aws-access-key'). Empty when the finding has no rule_id (treat as 'unspecified').")
	Attribute("source", String, "Source bucket the rule belongs to (gitleaks, presidio, etc.) for label/icon resolution on the dashboard.")
	Attribute("findings", Int64, "Finding count for this rule within the window.")

	Required("rule_id", "source", "findings")
})

var RiskUserBreakdownResult = Type("RiskUserBreakdownResult", func() {
	Attribute("from", String, "Inclusive start of the window used.", func() { Format(FormatDateTime) })
	Attribute("to", String, "Exclusive end of the window used.", func() { Format(FormatDateTime) })
	Attribute("external_user_id", String, "External user the breakdown is scoped to.")
	Attribute("findings", Int64, "Total findings for this user in the window.")
	Attribute("categories", ArrayOf(RiskOverviewCategory), "Category breakdown for this user, ordered by finding count descending.")
	Attribute("rules", ArrayOf(RiskRuleBreakdownEntry), "Rule_id breakdown for this user, ordered by finding count descending.")

	Required("from", "to", "external_user_id", "findings", "categories", "rules")
})

var RiskOverviewUser = Type("RiskOverviewUser", func() {
	Attribute("email", String, "User email, or Unknown user when unavailable.")
	Attribute("external_user_id", String, "External user identifier as recorded on chats, when known. Empty when the finding cannot be attributed to an external user.")
	Attribute("findings", Int64, "Finding count for this user.")

	Required("email", "external_user_id", "findings")
})

var RiskOverviewTimeSeriesFinding = Type("RiskOverviewTimeSeriesFinding", func() {
	Attribute("bucket_start", String, "Time bucket start.", func() {
		Format(FormatDateTime)
	})
	Attribute("category", String, "Policy category key.")
	Attribute("findings", Int64, "Finding count for this category and time bucket.")

	Required("bucket_start", "category", "findings")
})

var PolicyBypassRedemption = Type("PolicyBypassRedemption", func() {
	Description("What a redeemed block-link token turned into: an MCP access request when the approval workflow handles the server, or a legacy policy bypass request otherwise.")
	Required("kind", "id", "status")

	Attribute("kind", String, "The kind of request the token redeemed into.", func() {
		Enum("approval_request", "bypass_request")
	})
	Attribute("id", String, "The id of the created or refreshed request.")
	Attribute("status", String, "The request's current status.")
})

var RiskPolicyBypassRequest = Type("RiskPolicyBypassRequest", func() {
	Attribute("id", String, "The bypass request ID.", func() {
		Format(FormatUUID)
	})
	Attribute("policy_id", String, "The risk policy ID.", func() {
		Format(FormatUUID)
	})
	Attribute("target_kind", String, "Optional target namespace for the request, such as server_url.")
	Attribute("target_label", String, "Optional display label for the target.")
	Attribute("target_key", String, "Canonical key for the target.")
	Attribute("target_dimensions", MapOf(String, String), "Selector dimensions for the request target.")
	Attribute("requester_user_id", String, "Requester user ID.")
	Attribute("requester_email", String, "Requester email when known.")
	Attribute("note", String, "Requester note.")
	Attribute("content_withheld", Boolean, "Whether note is withheld from this caller.")
	Attribute("status", String, "Current request status.", func() {
		Enum("requested", "approved", "denied", "revoked")
	})
	Attribute("decided_by", String, "User ID that approved, denied, or revoked the request.")
	Attribute("granted_principal_urns", ArrayOf(String), "Principal URNs granted when approved.")
	Attribute("decided_at", String, "Decision timestamp.", func() {
		Format(FormatDateTime)
	})
	Attribute("created_at", String, "Creation timestamp.", func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, "Last update timestamp.", func() {
		Format(FormatDateTime)
	})
	Required("id", "policy_id", "target_dimensions", "requester_user_id", "status", "granted_principal_urns", "created_at", "updated_at")
})

var RiskPolicyApproval = Type("RiskPolicyApproval", func() {
	Attribute("id", String, "The approval request ID.", func() {
		Format(FormatUUID)
	})
	Attribute("policy_id", String, "The require_approval risk policy that held the call.", func() {
		Format(FormatUUID)
	})
	Attribute("policy_name", String, "The policy's name.")
	Attribute("policy_version", Int64, "The policy version when the call was held.")
	Attribute("status", String, "The request's status. An open request past its window is expired.", func() {
		Enum("blocked", "pending", "approved", "denied", "consumed", "expired")
	})
	Attribute("requester_urn", String, "The principal that made the call: agent:<id> or user:<id>.")
	Attribute("surface", String, "The MCP surface that received the call.")
	Attribute("toolset_id", String, "The hosted toolset that served the call, when known.", func() {
		Format(FormatUUID)
	})
	Attribute("server_name", String, "The name of the MCP server the call went to. Absent when the server is unknown or deleted.")
	Attribute("requester_name", String, "The name of the agent that made the call. Absent when a person made it or the agent is deleted.")
	Attribute("requester_owner_urn", String, "The user who owns the agent that made the call. Absent when a person made it or the agent is deleted.")
	Attribute("chat_id", String, "The chat the call belongs to, when known.", func() {
		Format(FormatUUID)
	})
	Attribute("tool_name", String, "The tool that was called.")
	Attribute("arguments_preview", MapOf(String, Any), "A shortened preview of the call's arguments: long strings are cut and only the first keys are kept.")
	Attribute("reason", String, "The agent's reason, once it requested approval.")
	Attribute("requested_scope", String, "What the agent asked to be approved, such as exact_once.")
	Attribute("granted_scope", String, "What the approver granted, once approved.")
	Attribute("decided_by_urn", String, "The approver who decided.")
	Attribute("decided_via", String, "Where the decision came from.", func() {
		Enum("slack", "dashboard", "api")
	})
	Attribute("decision_note", String, "The approver's message for the agent.")
	Attribute("can_decide", Boolean, "Whether the caller can decide this request now.")
	Attribute("cannot_decide_reason", String, "Why the caller cannot decide a pending request, so the dashboard can say so. Absent when the caller can decide or the request is no longer pending.", func() {
		Enum("own_request", "not_approver", "content_withheld")
	})
	Attribute("content_withheld", Boolean, "Whether arguments_preview and reason are withheld from this caller. When true, arguments_preview is empty and reason is absent regardless of what the request holds, and the caller cannot decide.")
	Attribute("requested_at", String, "When the agent requested approval.", func() {
		Format(FormatDateTime)
	})
	Attribute("decided_at", String, "When an approver decided.", func() {
		Format(FormatDateTime)
	})
	Attribute("expires_at", String, "When the request stops waiting for a decision, or the approval stops covering a retry.", func() {
		Format(FormatDateTime)
	})
	Attribute("consumed_at", String, "When a retry used the approval.", func() {
		Format(FormatDateTime)
	})
	Attribute("created_at", String, "When the call was first held.", func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, "Last update timestamp.", func() {
		Format(FormatDateTime)
	})
	Required("id", "policy_id", "policy_name", "policy_version", "status", "requester_urn", "surface", "tool_name", "arguments_preview", "can_decide", "created_at", "updated_at")
})

var ListRiskPolicyApprovalsResult = Type("ListRiskPolicyApprovalsResult", func() {
	Attribute("approvals", ArrayOf(RiskPolicyApproval), "Approval requests, newest first.")
	Attribute("next_cursor", String, "Pass as cursor to fetch the next page. Absent on the last page.")
	Required("approvals")
})

var RiskPolicyApprovalDecisionRequestBody = Type("RiskPolicyApprovalDecisionRequestBody", func() {
	Meta("openapi:typename", "RiskPolicyApprovalDecisionRequestBody")

	Attribute("id", String, "The approval request ID.", func() {
		Format(FormatUUID)
	})
	Attribute("decision", String, "The decision.", func() {
		Enum("approve", "deny")
	})
	Attribute("note", String, "Optional message for the agent.", func() {
		MaxLength(500)
	})
	Required("id", "decision")
})

var RiskBlock = Type("RiskBlock", func() {
	Attribute("id", String, "The block ID (the underlying risk result ID).", func() {
		Format(FormatUUID)
	})
	Attribute("project_id", String, "The project the block belongs to.", func() {
		Format(FormatUUID)
	})
	Attribute("reason", String, "Human-readable reason the tool call was blocked.")
	Attribute("policy_name", String, "Name of the risk policy that blocked the call.")
	Attribute("tool_name", String, "Name of the tool that was blocked, when known.")
	Attribute("provider", String, "Agent surface that reported the blocked call (adapter slug, e.g. \"openclaw\"), when known.")
	Attribute("created_at", String, "When the block occurred.", func() {
		Format(FormatDateTime)
	})
	Attribute("feedback", String, "Existing feedback sentiment recorded for this block, when any.", func() {
		Enum("up", "down")
	})
	Attribute("content_withheld", Boolean, "Whether reason is withheld from this caller.")
	Required("id", "project_id", "reason", "policy_name", "created_at")
})

var RiskIDRequestBody = Type("RiskIDRequestBody", func() {
	Meta("openapi:typename", "RiskIDRequestBody")

	Attribute("id", String, "The resource ID.", func() {
		Format(FormatUUID)
	})
	Required("id")
})

var SessionQuarantineReleaseRequestBody = Type("SessionQuarantineReleaseRequestBody", func() {
	Meta("openapi:typename", "SessionQuarantineReleaseRequestBody")

	Attribute("id", String, "The session quarantine ID.", func() {
		Format(FormatUUID)
	})
	Required("id")
})

var RiskPolicyBypassApprovalRequestBody = Type("RiskPolicyBypassApprovalRequestBody", func() {
	Meta("openapi:typename", "RiskPolicyBypassApprovalRequestBody")

	Attribute("id", String, "The bypass request ID.", func() {
		Format(FormatUUID)
	})
	Attribute("granted_principal_urns", ArrayOf(String), "Principal URNs to grant bypass access to. Use user:all for every user in the organization.")
	Required("id")
})

var ListRiskPolicyBypassRequestsResult = Type("ListRiskPolicyBypassRequestsResult", func() {
	Attribute("requests", ArrayOf(RiskPolicyBypassRequest), "Current risk policy bypass request records.")
	Required("requests")
})

var SessionQuarantine = Type("SessionQuarantine", func() {
	Attribute("id", String, "The session quarantine ID.", func() {
		Format(FormatUUID)
	})
	Attribute("organization_id", String, "The organization ID.")
	Attribute("project_id", String, "The project ID.", func() {
		Format(FormatUUID)
	})
	Attribute("session_id", String, "The hook conversation ID that is quarantined.")
	Attribute("risk_policy_id", String, "The risk policy that opened the quarantine, when still available.", func() {
		Format(FormatUUID)
	})
	Attribute("risk_policy_name", String, "The risk policy name captured when the quarantine opened.")
	Attribute("user_id", String, "The user whose hook event opened the quarantine.")
	Attribute("reason", String, "The deny reason captured when the quarantine opened.")
	Attribute("created_at", String, "When the quarantine opened.", func() {
		Format(FormatDateTime)
	})
	Attribute("released_at", String, "When the quarantine was released.", func() {
		Format(FormatDateTime)
	})
	Attribute("released_by", String, "The user who released the quarantine.")
	Attribute("content_withheld", Boolean, "Whether reason is withheld from this caller.")
	Required("id", "organization_id", "project_id", "session_id", "risk_policy_name", "user_id", "reason", "created_at")
})

var ListSessionQuarantinesResult = Type("ListSessionQuarantinesResult", func() {
	Attribute("quarantines", ArrayOf(SessionQuarantine), "Active session quarantines.")
	Required("quarantines")
})

var RiskSignalTopUser = Type("RiskSignalTopUser", func() {
	Attribute("email", String, "User email, or Unknown user when unavailable.")
	Attribute("external_user_id", String, "External user identifier as recorded on chats, when known. Empty when the finding cannot be attributed to an external user.")
	Attribute("team", String, "WorkOS directory department of the user when known; empty otherwise.")
	Attribute("findings", Int64, "Finding count for this user within the signal and window.")

	Required("email", "external_user_id", "team", "findings")
})

var RiskSignal = Type("RiskSignal", func() {
	Description("One clustered risk signal: all live findings for a single rule in the window, with a heuristic severity score and trend/spread stats.")

	Attribute("key", String, "Stable client identity for the signal. Currently 'rule:<rule_id>'.")
	Attribute("rule_id", String, "Rule identifier the signal clusters on (e.g. 'secret.aws_access_token', 'pii.email_address').")
	Attribute("category", String, "Canonical risk category of the rule (secrets, pii, ...).")
	Attribute("description", String, "Representative finding description for this rule. Empty when findings carry no description.")
	Attribute("detection_sources", ArrayOf(String), "Detector sources that produced findings in this signal (gitleaks, presidio, prompt_injection, ...).")
	Attribute("apps", ArrayOf(String), "Source apps (chat surfaces) the findings were observed in. Empty until app attribution is recorded on findings.")
	Attribute("severity", String, "Severity rating derived from the risk score.", func() {
		Enum("low", "medium", "high", "critical")
	})
	Attribute("risk_score", Float64, "Heuristic severity score on the 0.1-10 scale used across risk surfaces.")
	Attribute("findings", Int64, "Deduplicated finding count in the window.")
	Attribute("previous_findings", Int64, "Finding count in the equal-length window immediately before from.")
	Attribute("users", Int64, "Distinct users with at least one finding in the window.")
	Attribute("teams", Int64, "Distinct teams with at least one finding in the window. Zero until team attribution is recorded on findings.")
	Attribute("first_seen", String, "Event time of the earliest finding in the window.", func() {
		Format(FormatDateTime)
	})
	Attribute("last_seen", String, "Event time of the latest finding in the window.", func() {
		Format(FormatDateTime)
	})
	Attribute("mcp_server_ids", ArrayOf(String), "Concrete MCP server IDs the findings in this signal were observed on. Empty when no finding carries server attribution.")
	Attribute("tool_names", ArrayOf(String), "Concrete tool names the findings in this signal were observed on. Empty when no finding carries tool attribution.")
	Attribute("top_users", ArrayOf(RiskSignalTopUser), "Top users by finding count within the signal.")
	Attribute("sparkline", ArrayOf(Int64), "Deduplicated finding counts per equal-width time bucket across the window, oldest bucket first. Powers the per-signal trend sparkline.")
	Attribute("content_withheld", Boolean, "Whether description is withheld from this caller.")

	Required("key", "rule_id", "category", "description", "detection_sources", "apps", "mcp_server_ids", "tool_names", "severity", "risk_score", "findings", "previous_findings", "users", "teams", "first_seen", "last_seen", "top_users", "sparkline")
})

var RiskExposureSlice = Type("RiskExposureSlice", func() {
	Attribute("category", String, "Canonical risk category key.")
	Attribute("findings", Int64, "Deduplicated finding count for this category in the window.")
	Attribute("share", Float64, "Fraction of the window's findings in this category (0-1).")

	Required("category", "findings", "share")
})

var RiskAnalysisStatusResult = Type("RiskAnalysisStatusResult", func() {
	Attribute("state", String, "Coarse run state of the project's risk analysis coordinator. never: no run is visible, either because the project has never been analyzed or because its last run is older than Temporal's retention window. idle: the latest run has closed and the coordinator is waiting for the next chat write to wake it. running: a run is in flight right now.", func() {
		Enum("never", "idle", "running")
	})
	Attribute("running_since", String, "When the in-flight run started. Set only when state is running.", func() {
		Format(FormatDateTime)
	})
	Attribute("last_run_started_at", String, "When the most recent closed run started. Set only when state is idle.", func() {
		Format(FormatDateTime)
	})
	Attribute("last_run_at", String, "When the most recent closed run finished; the moment the Watchdog findings were last brought up to date. Set only when state is idle.", func() {
		Format(FormatDateTime)
	})
	Attribute("last_run_outcome", String, "How the most recent closed run ended: completed, failed, canceled, terminated, continued_as_new, timed_out, or unknown. continued_as_new is the normal outcome for a long-lived coordinator that rolled its history over, so treat it like completed. Set only when state is idle.")

	Required("state")
})

var RiskMcpServerCount = Type("RiskMcpServerCount", func() {
	Attribute("mcp_server_id", String, "Concrete MCP server ID.")
	Attribute("findings", Int64, "Deduplicated live findings on this server in the window.")

	Required("mcp_server_id", "findings")
})

var RiskMcpServerCountsResult = Type("RiskMcpServerCountsResult", func() {
	Attribute("servers", ArrayOf(RiskMcpServerCount), "Per-server finding counts, largest first. Servers with no findings are omitted.")

	Required("servers")
})

var RiskSignalsResult = Type("RiskSignalsResult", func() {
	Attribute("from", String, "Inclusive start of the signals window.", func() {
		Format(FormatDateTime)
	})
	Attribute("to", String, "Exclusive end of the signals window.", func() {
		Format(FormatDateTime)
	})
	Attribute("org_risk_score", Float64, "Heuristic organization risk score on the 0.1-10 scale, blended from the top signal scores and finding volume. Zero when the window has no findings.")
	Attribute("previous_org_risk_score", Float64, "Organization risk score computed the same way over the equal-length window immediately before from.")
	Attribute("findings", Int64, "Deduplicated live findings in the window.")
	Attribute("previous_findings", Int64, "Deduplicated live findings in the equal-length window immediately before from.")
	Attribute("open_signals", Int64, "Signals with at least one live finding in the window.")
	Attribute("critical_signals", Int64, "Signals rated critical in the window.")
	Attribute("users_exposed", Int64, "Distinct users with at least one finding in the window.")
	Attribute("previous_users_exposed", Int64, "Distinct users with at least one finding in the equal-length window immediately before from.")
	Attribute("exposure", ArrayOf(RiskExposureSlice), "Finding counts by category, largest first.")
	Attribute("signals", ArrayOf(RiskSignal), "Signals ranked by risk score, highest first.")

	Required("from", "to", "org_risk_score", "previous_org_risk_score", "findings", "previous_findings", "open_signals", "critical_signals", "users_exposed", "previous_users_exposed", "exposure", "signals")
})
