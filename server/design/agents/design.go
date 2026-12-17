// Package agents declares the human-only first-class agent management API.
package agents

import (
	"fmt"

	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

var Lifecycle = Type("AgentLifecycle", String, func() {
	Enum("active", "suspended", "revoked")
})

var RuntimeGateway = Type("AgentRuntimeGateway", func() {
	Description("The project gateway an agent runtime must call, resolved from the agent's bound project under agent credential-management authorization.")
	Attribute("available", Boolean, "Whether the agent runtime may use its bound project's gateway.")
	Attribute("url", String, "The bound project's gateway MCP URL. Set only when available.")
	Attribute("unavailable_reason", String, "Why runtime setup is unavailable. Set only when not available.", func() {
		Enum("project_assignment_required", "machine_access_disabled", "no_organization_issuer", "multiple_organization_issuers", "custom_domain_only", "organization_disabled", "turned_off")
	})
	Required("available")
})

var Permissions = Type("AgentPermissions", func() {
	Required("read", "write", "authorize", "transfer")
	Attribute("read", Boolean, "Whether the current human may read this agent")
	Attribute("write", Boolean, "Whether the current human may configure or change this agent")
	Attribute("authorize", Boolean, "Whether the current human may manage credentials for this agent")
	Attribute("transfer", Boolean, "Whether the current human may transfer or reassign this agent")
})

var CreateForm = Type("CreateAgentForm", func() {
	Attribute("name", String, func() { MinLength(1); MaxLength(120) })
	// Deliberately unconstrained at the transport: a cleared form field arrives
	// as "" and means organization-wide, which Format(FormatUUID) would reject
	// before the service could read it that way. Non-empty values are parsed
	// and rejected in the service.
	Attribute("project_id", String, "Optional project binding. Omit or send an empty string for an organization-wide agent; independent of policy grants and the Gram-Project header.")
	Attribute("owner_user_id", String, "Eligible same-organization human owner; defaults to the caller")
	Attribute("policy_grants", ArrayOf(PolicyGrantForm), "Optional initial allow-only agent policy ceilings, created atomically with the agent. Effective credential permissions remain limited by the live owner and authorizer.")
	Required("name")
})

var RenameForm = Type("RenameAgentForm", func() {
	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("name", String, func() { MinLength(1); MaxLength(120) })
	Required("id", "name")
})

var AgentIDForm = Type("AgentIDForm", func() {
	Attribute("agent_id", String, "First-class agent identifier", func() { Format(FormatUUID) })
	Required("agent_id")
})

var PolicySelector = Type("AgentPolicySelector", func() {
	Description("A constraint that narrows which resources an agent grant applies to.")
	Required("resource_kind", "resource_id")
	Attribute("resource_kind", String, "The kind of resource this selector targets.", func() {
		Enum("project", "mcp", "org", "environment", "skill", "assistant", "risk_policy", "chat", "inference", "agent", "device_agent", "mcp_auth_client", "*")
	})
	Attribute("resource_id", String, "The resource identifier, or '*' for all resources of this kind.")
	Attribute("client_type", String, "Auth client type filter (mcp:auth and mcp:blocked_auth scopes only).", func() {
		Enum("remote_session", "service_account", "static_credential", "pass_through", "ema", "slack_app", "*")
	})
	Attribute("connection_owner", String, "Personal connection owner filter (mcp:auth and mcp:blocked_auth scopes on remote_session clients only): a user ID, '*', or '$represented_user'.")
	Attribute("upstream_client", String, "Client filter (mcp:auth and mcp:blocked_auth scopes on remote_session clients only). Together with connection_owner it names one person's connection across every auth client sharing that Client.")
	Attribute("disposition", String, "Tool disposition filter (MCP scopes only).", func() {
		Enum("read_only", "destructive", "idempotent", "open_world", "unannotated")
	})
	Attribute("tool", String, "Specific tool name filter (MCP scopes only).")
	Attribute("project_id", String, "Project filter (MCP, environment, assistant, inference, mcp:auth and mcp:blocked_auth scopes).")
	Attribute("server_url", String, "Server URL filter (risk policy scopes only).", func() { Format(FormatURI) })
	Attribute("server_identity", String, "Server identity filter (risk policy scopes only).")
})

var PolicyGrantForm = Type("AgentPolicyGrantForm", func() {
	Required("scope", "effect", "selector")
	Attribute("scope", String, "Agent-runtime-safe scope to grant", func() { MinLength(1) })
	Attribute("effect", String, "Grant effect; direct agent policy is allow-only", func() { Enum("allow") })
	Attribute("selector", PolicySelector)
})

var PolicyGrant = Type("AgentPolicyGrant", func() {
	Required("id", "scope", "effect", "selector", "created_at", "updated_at")
	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("scope", String)
	Attribute("effect", String, func() { Enum("allow") })
	Attribute("selector", PolicySelector)
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
})

var CheckPolicyGrantsForm = Type("CheckAgentPolicyGrantsForm", func() {
	Attribute("agent_id", String, "The agent the grants would be written to. Omit for an agent the caller would create.", func() { Format(FormatUUID) })
	Attribute("owner_user_id", String, "Owner of the agent the caller would create, as agents.create takes it; defaults to the caller. Not allowed with agent_id, whose owner is its own.")
	Attribute("policy_grants", ArrayOf(PolicyGrantForm), "The grants to check, answered in the same order.", func() {
		MinLength(1)
		MaxLength(100)
	})
	Required("policy_grants")
})

var PolicyGrantCheck = Type("AgentPolicyGrantCheck", func() {
	Description("Whether one policy grant could be written, by the same rule agents.create and agents.createPolicyGrant enforce.")
	Required("allowed")
	Attribute("allowed", Boolean, "Whether the grant fits within the caller's and the owner's permissions.")
	Attribute("limited_by", String, "Whose permissions the grant exceeds; absent when allowed.", func() {
		Enum("caller", "owner")
	})
})

var CheckPolicyGrantsResult = Type("CheckAgentPolicyGrantsResult", func() {
	Required("results")
	Attribute("results", ArrayOf(PolicyGrantCheck), "One answer per requested grant, in request order.")
})

var ServerRef = Type("AgentServerRef", func() {
	Description("An MCP server as connect grants name it: the toolset id for a hosted server, else the server id.")
	Attribute("resource_id", String, "The id connect grants name.", func() { Format(FormatUUID) })
	Attribute("project_id", String, "The server's project.", func() { Format(FormatUUID) })
	Required("resource_id", "project_id")
})

var CheckServerAccessForm = Type("CheckAgentServerAccessForm", func() {
	Attribute("agent_id", String, "The agent to check.", func() { Format(FormatUUID) })
	Attribute("servers", ArrayOf(ServerRef), "The servers to check, answered in the same order.", func() {
		MinLength(1)
		MaxLength(100)
	})
	Required("agent_id", "servers")
})

var ServerAccess = Type("AgentServerAccess", func() {
	Description("Whether a run of the agent may connect to one server now, from the agent's own rules and its owner's.")
	Required("agent_allowed", "owner")
	Attribute("agent_allowed", Boolean, "Whether the agent's own rules allow Connect.")
	Attribute("owner", String, "The owner's Connect on the server. An agent can only do what its owner can, so a run is refused unless this is allowed.", func() {
		Enum("allowed", "missing", "blocked")
	})
})

var CheckServerAccessResult = Type("CheckAgentServerAccessResult", func() {
	Required("results")
	Attribute("results", ArrayOf(ServerAccess), "One answer per requested server, in request order.")
})

var ListServerAddressesForm = Type("ListAgentServerAddressesForm", func() {
	Attribute("agent_id", String, "The agent whose servers are addressed.", func() { Format(FormatUUID) })
	Attribute("mcp_server_ids", ArrayOf(String, func() { Format(FormatUUID) }), "The MCP servers assigned to the agent. A server the caller may not read, or that is not in the caller's organization, is left out of the result. A repeated ID is answered once.", func() {
		MinLength(1)
		MaxLength(100)
	})
	Required("agent_id", "mcp_server_ids")
})

var ServerAddress = Type("AgentServerAddress", func() {
	Description("One address the runtime serves, and the network it is served on.")
	Required("url", "network")
	Attribute("url", String, "The absolute MCP URL.")
	Attribute("network", String, "The network the address is served on.", func() {
		Enum("public", "private")
	})
})

var ServerGatewayAddress = Type("AgentServerGatewayAddress", func() {
	Description("A gateway that serves an MCP server as a member, at an address the runtime serves.")
	Required("id", "project_id", "name", "address", "admits_machine_callers", "admission_depends_on_credential", "depends_on_server_sign_in")
	Attribute("id", String, "The gateway's ID.", func() { Format(FormatUUID) })
	Attribute("project_id", String, "The project the gateway belongs to.", func() { Format(FormatUUID) })
	Attribute("name", String, "The gateway's name.")
	Attribute("address", ServerAddress, "The gateway's address.")
	Attribute("admits_machine_callers", Boolean, "Whether gateway admission lets this agent's credentials in. Entering a gateway authorizes no member: the agent's own rules still decide each server.")
	Attribute("admission_depends_on_credential", Boolean, "True when whether the gateway lets the agent in depends on the project of the credential it presents, because the agent is bound to no project. admits_machine_callers is then false.")
	Attribute("depends_on_server_sign_in", Boolean, "True when the gateway runs no caller admission and serves the server, but whether a call through it reaches the server depends on the server's own sign-in upstream, which the gateway does not perform for the agent. admits_machine_callers still reports gateway admission alone, so a route with this set is not usable on admission alone.")
})

var ServerAddresses = Type("AgentServerAddresses", func() {
	Description("The addresses an agent can call one MCP server at, as the runtime resolves them now.")
	Required("mcp_server_id", "gateways", "private_address_withheld")
	Attribute("mcp_server_id", String, "The MCP server's ID.", func() { Format(FormatUUID) })
	Attribute("address", ServerAddress, "The server's own address: its primary endpoint when the runtime serves it, otherwise another of its endpoints. Absent when the runtime serves none, such as for a disabled server, and when private_address_withheld is true.")
	Attribute("private_address_withheld", Boolean, "True when the runtime serves the server at an address on the organization's private network that the caller may not see, because only an organization admin may read the private network's host. address is then absent.")
	Attribute("gateways", ArrayOf(ServerGatewayAddress), "The gateways the caller may read that serve this server, by name. The built-in Project Gateway and Organization Gateway are not listed.")
})

var ListServerAddressesResult = Type("ListAgentServerAddressesResult", func() {
	Required("servers")
	Attribute("servers", ArrayOf(ServerAddresses), "One entry per distinct requested server the caller may read, in the order each ID first occurs in the request. A server ID sent more than once is answered once.")
})

var PolicyGrantIDForm = Type("AgentPolicyGrantIDForm", func() {
	Extend(AgentIDForm)
	Attribute("grant_id", String, "Direct policy grant identifier", func() { Format(FormatUUID) })
	Required("grant_id")
})

var ExpectedPolicy = Type("AgentExpectedPolicy", func() {
	Attribute("scope", String, "Scope of the grant originally read", func() { MinLength(1) })
	Attribute("selector", PolicySelector, "Selector of the grant originally read")
	Required("scope", "selector")
})

var DeletePolicyGrantForm = Type("DeleteAgentPolicyGrantForm", func() {
	Extend(PolicyGrantIDForm)
	Attribute("expected_policy", ExpectedPolicy, "Optional delete precondition. Returns conflict if the current scope or selector differs; omission preserves unconditional deletion.")
})

var OwnerAssignmentForm = Type("AgentOwnerAssignmentForm", func() {
	Attribute("agent_id", String, "First-class agent identifier", func() { Format(FormatUUID) })
	Attribute("owner_user_id", String, "Eligible same-organization human replacement owner")
	Required("agent_id", "owner_user_id")
})

var CreatePolicyGrantForm = Type("CreateAgentPolicyGrantForm", func() {
	Extend(AgentIDForm)
	Extend(PolicyGrantForm)
})

var UpdatePolicyGrantForm = Type("UpdateAgentPolicyGrantForm", func() {
	Extend(PolicyGrantIDForm)
	Extend(PolicyGrantForm)
})

var ConnectionBlock = Type("AgentConnectionBlock", func() {
	Description("An agent the caller blocked from their own connection through one Client.")
	Required("id", "agent_id", "remote_session_client_id", "created_at")
	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("agent_id", String, "The blocked agent", func() { Format(FormatUUID) })
	Attribute("remote_session_client_id", String, "The Client the connection uses; the block covers every auth client sharing it", func() { Format(FormatUUID) })
	Attribute("created_at", String, func() { Format(FormatDateTime) })
})

var ListConnectionBlocksResult = Type("ListAgentConnectionBlocksResult", func() {
	Required("items")
	Attribute("items", ArrayOf(ConnectionBlock), "Blocks the caller wrote on their own connections")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
})

var BlockAgentOnConnectionForm = Type("BlockAgentOnConnectionForm", func() {
	Attribute("agent_id", String, "The agent to block; any agent in the caller's organization", func() { Format(FormatUUID) })
	Attribute("remote_session_client_id", String, "The Client of the caller's own connection", func() { Format(FormatUUID) })
	Required("agent_id", "remote_session_client_id")
})

var ConnectionBlockIDForm = Type("AgentConnectionBlockIDForm", func() {
	Attribute("block_id", String, "Connection block identifier", func() { Format(FormatUUID) })
	Required("block_id")
})

var OwnerProfile = Type("AgentOwnerProfile", func() {
	Required("display_name")
	Attribute("display_name", String)
	Attribute("photo_url", String)

})

var Agent = Type("ManagedAgent", func() {
	Required("id", "owner_user_id", "name", "lifecycle", "permissions", "created_at", "updated_at")
	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("owner_user_id", String)
	Attribute("owner_profile", OwnerProfile, "Safe profile of the active same-organization owner; does not require directory access")
	Attribute("owner_reassignment_required_at", String, "When owner loss durably blocked this agent", func() { Format(FormatDateTime) })
	Attribute("owner_reassignment_reason", String, "Stable reason that explicit reassignment is required")
	Attribute("name", String)
	Attribute("project_id", String, "The optional project this agent is scoped to; absent for an organization-wide agent", func() { Format(FormatUUID) })
	Attribute("lifecycle", Lifecycle)
	Attribute("connection_needs_refresh", Boolean, "An assigned connection has expired or is no longer available; an authorized editor must reconnect their own account and assign it again")
	Attribute("permissions", Permissions)
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
})

var ListAgentsResult = Type("ListAgentsResult", func() {
	Description("A page of managed agents, ordered by name.")

	Attribute("items", ArrayOf(Agent), "The agents in this page.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("items")
})

var _ = Service("agents", func() {
	Description("Human-only management of first-class agent principals.")
	Security(security.Session)
	shared.DeclareErrorResponses()
	sessionMethods()

	Method("list", func() {
		shared.CursorPagination()
		Meta("openapi:operationId", "listAgents")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Agents"}`)
		Payload(func() {
			security.SessionPayload()
			Attribute("cursor", String, "Cursor for the next page of agents.")
			Attribute("limit", Int, "The number of agents to return per page.", func() {
				Default(50)
				Minimum(1)
				Maximum(200)
			})
			Attribute("project_id", String, "Keep only agents assigned to this project in the active organization.", func() { Format(FormatUUID) })
			Attribute("search", String, "Case-insensitive substring match on the agent name.")
			Attribute("lifecycle", ArrayOf(String), "Keep only agents in these lifecycle states.", func() {
				Elem(func() { Enum("active", "suspended", "revoked") })
			})
			Attribute("owner_user_ids", ArrayOf(String), "Keep only agents owned by these users.")
			Attribute("registered_after", String, "Keep only agents registered at or after this moment.", func() {
				Format(FormatDateTime)
			})
			Attribute("registered_before", String, "Keep only agents registered before this moment.", func() {
				Format(FormatDateTime)
			})
			Attribute("name_order", String, "Name order for the page.", func() {
				Enum("asc", "desc")
				Default("asc")
			})
		})
		Result(ListAgentsResult)
		HTTP(func() {
			GET("/rpc/agents.list")
			security.SessionHeader()
			Param("cursor")
			Param("limit")
			Param("project_id")
			Param("search")
			Param("name_order")
			Param("lifecycle")
			Param("owner_user_ids")
			Param("registered_after")
			Param("registered_before")
			Response(StatusOK)
		})
	})

	Method("create", func() {
		Meta("openapi:operationId", "createAgent")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateAgent"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(CreateForm)
		})
		Result(Agent)
		HTTP(func() {
			POST("/rpc/agents.create")
			security.SessionHeader()
			Body(CreateForm)
			Response(StatusCreated)
		})
	})

	Method("get", func() {
		Meta("openapi:operationId", "getAgent")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Agent"}`)
		Payload(func() {
			security.SessionPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Required("id")
		})
		Result(Agent)
		HTTP(func() {
			GET("/rpc/agents.get")
			Param("id")
			security.SessionHeader()
			Response(StatusOK)
		})
	})

	Method("getRuntimeGateway", func() {
		Description("Get the project gateway an agent runtime must call. Uses the same agent authorization as credential issuance and does not require project:read. Unscoped agents must be assigned to a project before setup.")
		Meta("openapi:operationId", "getAgentRuntimeGateway")
		Meta("openapi:extension:x-speakeasy-name-override", "getRuntimeGateway")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AgentRuntimeGateway"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(AgentIDForm)
		})
		Result(RuntimeGateway)
		HTTP(func() {
			GET("/rpc/agents.getRuntimeGateway")
			Param("agent_id")
			security.SessionHeader()
			Response(StatusOK)
		})
	})

	Method("rename", func() {
		Meta("openapi:operationId", "renameAgent")
		Meta("openapi:extension:x-speakeasy-name-override", "rename")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RenameAgent"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(RenameForm)
		})
		Result(Agent)
		HTTP(func() {
			POST("/rpc/agents.rename")
			security.SessionHeader()
			Body(RenameForm)
			Response(StatusOK)
		})
	})

	Method("listDelegableGrants", func() {
		Description("List safe allow-only credential grant candidates shared by the live agent, owner, and current authorizer. Candidates with unrepresentable exclusions are conservatively omitted unless carry_exclusions is set. Issuance revalidates every grant.")
		Meta("openapi:operationId", "listAgentDelegableGrants")
		Meta("openapi:extension:x-speakeasy-name-override", "listDelegableGrants")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListAgentDelegableGrants"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(AgentIDForm)
			Attribute("toolset_id", String, "Optional MCP authorization resource identifier: the toolset ID when present, otherwise the MCP server ID. Narrows discovery to this server and its project before evaluating exclusions.", func() { Format(FormatUUID) })
			Attribute("toolset_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Optional MCP authorization resource identifiers, discovered in one request. Each narrows discovery like toolset_id; the result is the union of candidates across all of them.", func() { MaxLength(100) })
			Attribute("carry_exclusions", Boolean, "Keep a wildcard candidate that a narrower exclusion overlaps, and return that exclusion beside it as a blocklist-scope grant, instead of omitting the candidate. Requesting both on a key needs delegated grants version 4 or later.", func() { Default(false) })
		})
		Result(ArrayOf(PolicyGrantForm))
		HTTP(func() {
			GET("/rpc/agents.listDelegableGrants")
			Param("agent_id")
			Param("toolset_id")
			Param("toolset_ids")
			Param("carry_exclusions")
			security.SessionHeader()
			Response(StatusOK)
		})
	})

	Method("listPolicyGrants", func() {
		Meta("openapi:operationId", "listAgentPolicyGrants")
		Meta("openapi:extension:x-speakeasy-name-override", "listPolicyGrants")
		Payload(func() {
			security.SessionPayload()
			Extend(AgentIDForm)
		})
		Result(ArrayOf(PolicyGrant))
		HTTP(func() {
			GET("/rpc/agents.listPolicyGrants")
			Param("agent_id")
			security.SessionHeader()
			Response(StatusOK)
		})
	})

	Method("checkPolicyGrants", func() {
		Description("Check whether policy grants could be written without writing them: to agent_id, or to a new agent the caller would create for owner_user_id (the caller by default). Uses the authorization and containment rule of agents.create and agents.createPolicyGrant, which still check every write.")
		Meta("openapi:operationId", "checkAgentPolicyGrants")
		Meta("openapi:extension:x-speakeasy-name-override", "checkPolicyGrants")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CheckAgentPolicyGrants"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(CheckPolicyGrantsForm)
		})
		Result(CheckPolicyGrantsResult)
		HTTP(func() {
			POST("/rpc/agents.checkPolicyGrants")
			security.SessionHeader()
			Body(CheckPolicyGrantsForm)
			Response(StatusOK)
		})
	})

	Method("checkServerAccess", func() {
		Description("Check whether the agent's runs may connect to each server now, from the agent's own rules and its owner's live access, loaded as a run loads them. Writes nothing. Open to people who can change the agent's policy.")
		Meta("openapi:operationId", "checkAgentServerAccess")
		Meta("openapi:extension:x-speakeasy-name-override", "checkServerAccess")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CheckAgentServerAccess"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(CheckServerAccessForm)
		})
		Result(CheckServerAccessResult)
		HTTP(func() {
			POST("/rpc/agents.checkServerAccess")
			security.SessionHeader()
			Body(CheckServerAccessForm)
			Response(StatusOK)
		})
	})

	Method("listServerAddresses", func() {
		Description("List the addresses the agent can call each of its MCP servers at: the server's own address and the gateways that serve it. Resolved by the runtime's endpoint resolution, custom-domain lockdown and gateway admission. Open to people who can read the agent; each server and gateway also needs mcp:read, and private-network addresses need org:admin; anyone else is told only that a private address is withheld.")
		Meta("openapi:operationId", "listAgentServerAddresses")
		Meta("openapi:extension:x-speakeasy-name-override", "listServerAddresses")
		// No generated hook: a generated query hook keys on the parameters,
		// not on this POST's body, so two agents or two server lists would
		// share one cached answer. The dashboard keys its own query on both.
		Meta("openapi:extension:x-speakeasy-react-hook", `{"disabled": true}`)
		Payload(func() {
			security.SessionPayload()
			Extend(ListServerAddressesForm)
		})
		Result(ListServerAddressesResult)
		HTTP(func() {
			POST("/rpc/agents.listServerAddresses")
			security.SessionHeader()
			Body(ListServerAddressesForm)
			Response(StatusOK)
		})
	})

	Method("createPolicyGrant", func() {
		Meta("openapi:operationId", "createAgentPolicyGrant")
		Meta("openapi:extension:x-speakeasy-name-override", "createPolicyGrant")
		Payload(func() {
			security.SessionPayload()
			Extend(CreatePolicyGrantForm)
		})
		Result(PolicyGrant)
		HTTP(func() {
			POST("/rpc/agents.createPolicyGrant")
			security.SessionHeader()
			Body(CreatePolicyGrantForm)
			Response(StatusCreated)
		})
	})

	Method("updatePolicyGrant", func() {
		Meta("openapi:operationId", "updateAgentPolicyGrant")
		Meta("openapi:extension:x-speakeasy-name-override", "updatePolicyGrant")
		Payload(func() {
			security.SessionPayload()
			Extend(UpdatePolicyGrantForm)
		})
		Result(PolicyGrant)
		HTTP(func() {
			POST("/rpc/agents.updatePolicyGrant")
			security.SessionHeader()
			Body(UpdatePolicyGrantForm)
			Response(StatusOK)
		})
	})

	Method("deletePolicyGrant", func() {
		Meta("openapi:operationId", "deleteAgentPolicyGrant")
		Meta("openapi:extension:x-speakeasy-name-override", "deletePolicyGrant")
		Payload(func() {
			security.SessionPayload()
			Extend(DeletePolicyGrantForm)
		})
		HTTP(func() {
			POST("/rpc/agents.deletePolicyGrant")
			security.SessionHeader()
			Body(DeletePolicyGrantForm)
			Response(StatusNoContent)
		})
	})
	Method("listConnectionBlocks", func() {
		shared.CursorPagination()
		Description("List the agents the caller blocked from their own connections. Needs no agent management access.")
		Meta("openapi:operationId", "listAgentConnectionBlocks")
		Meta("openapi:extension:x-speakeasy-name-override", "listConnectionBlocks")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AgentConnectionBlocks"}`)
		Payload(func() {
			security.SessionPayload()
			Attribute("cursor", String, "Cursor for the next page of blocks.")
			Attribute("limit", Int, "The number of blocks to return per page.", func() {
				Default(50)
				Minimum(1)
				Maximum(100)
			})
		})
		Result(ListConnectionBlocksResult)
		HTTP(func() {
			GET("/rpc/agents.listConnectionBlocks")
			security.SessionHeader()
			Param("cursor")
			Param("limit")
			Response(StatusOK)
		})
	})

	Method("blockAgentOnConnection", func() {
		Description("Block one agent in the caller's organization from the caller's own connection through a Client, across every auth client sharing it. Only the connection owner can do this, and it needs no agent management access. Blocks only; it never grants access.")
		Meta("openapi:operationId", "blockAgentOnConnection")
		Meta("openapi:extension:x-speakeasy-name-override", "blockOnConnection")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "BlockAgentOnConnection"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(BlockAgentOnConnectionForm)
		})
		Result(ConnectionBlock)
		HTTP(func() {
			POST("/rpc/agents.blockOnConnection")
			security.SessionHeader()
			Body(BlockAgentOnConnectionForm)
			Response(StatusOK)
		})
	})

	Method("removeConnectionBlock", func() {
		Description("Remove a block the caller wrote on their own connection. Blocks written by an agent manager are not affected.")
		Meta("openapi:operationId", "removeAgentConnectionBlock")
		Meta("openapi:extension:x-speakeasy-name-override", "removeConnectionBlock")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoveAgentConnectionBlock"}`)
		Payload(func() {
			security.SessionPayload()
			Extend(ConnectionBlockIDForm)
		})
		HTTP(func() {
			POST("/rpc/agents.removeConnectionBlock")
			security.SessionHeader()
			Body(ConnectionBlockIDForm)
			Response(StatusNoContent)
		})
	})
	for _, operation := range []struct {
		name string
		hook string
	}{
		{name: "transfer", hook: "TransferAgent"},
		{name: "reassign", hook: "ReassignAgent"},
	} {
		Method(operation.name, func() {
			Meta("openapi:operationId", operation.name+"Agent")
			Meta("openapi:extension:x-speakeasy-name-override", operation.name)
			Meta("openapi:extension:x-speakeasy-react-hook", fmt.Sprintf(`{"name": %q}`, operation.hook))
			Payload(func() {
				security.SessionPayload()
				Extend(OwnerAssignmentForm)
			})
			Result(Agent)
			HTTP(func() {
				POST("/rpc/agents." + operation.name)
				security.SessionHeader()
				Body(OwnerAssignmentForm)
				Response(StatusOK)
			})
		})
	}

	for _, operation := range []string{"suspend", "resume", "revoke", "delete"} {
		Method(operation, func() {
			Meta("openapi:operationId", operation+"Agent")
			Meta("openapi:extension:x-speakeasy-name-override", operation)
			Payload(func() {
				security.SessionPayload()
				Extend(AgentIDForm)
			})
			if operation != "delete" {
				Result(Agent)
			}
			HTTP(func() {
				POST("/rpc/agents." + operation)
				security.SessionHeader()
				Body(AgentIDForm)
				if operation == "delete" {
					Response(StatusNoContent)
				} else {
					Response(StatusOK)
				}
			})
		})
	}
})
