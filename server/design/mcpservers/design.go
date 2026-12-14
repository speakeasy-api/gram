package mcpservers

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

var _ = Service("mcpServers", func() {
	Description("Managing MCP servers, which configure authentication, environment, and backend selection for an MCP server.")
	Security(security.Session, security.ProjectSlug)
	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()
	Error(string(oops.CodeUnavailable), func() {
		Description(oops.CodeUnavailable.UserMessage())
		Fault()
	})
	HTTP(func() {
		shared.DeclareHTTPErrorResponses()
		Response(string(oops.CodeUnavailable), StatusServiceUnavailable, func() {
			ContentType("application/json")
		})
	})

	Method("createMcpServer", func() {
		Description("Create a new MCP server")

		Payload(func() {
			Extend(CreateMcpServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(McpServer)

		HTTP(func() {
			POST("/rpc/mcpServers.create")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateMcpServer"}`)
	})

	Method("getMcpServer", func() {
		Description("Get an MCP server by ID, slug, or backing toolset ID. Exactly one selector must be provided. Toolset lookup prefers enabled servers, then the canonical wrapper, then the oldest server.")

		Payload(func() {
			Attribute("id", String, "The ID of the MCP server. Mutually exclusive with slug.", func() {
				Format(FormatUUID)
			})
			Attribute("slug", String, "The slug of the MCP server. Mutually exclusive with id.")
			Attribute("toolset_id", String, "Resolve the preferred MCP server for this toolset. Mutually exclusive with id and slug.", func() {
				Format(FormatUUID)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(McpServer)

		HTTP(func() {
			GET("/rpc/mcpServers.get")
			Param("id")
			Param("slug")
			Param("toolset_id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GetMcpServer"}`)
	})

	Method("listMcpServers", func() {
		Description("List MCP servers for a project. Accepts optional remote_mcp_server_id, tunneled_mcp_server_id, toolset_id, or unproxied_mcp_server_id filters to scope the result to a single backend; at most one filter may be supplied since the backends are mutually exclusive.")

		Payload(func() {
			Attribute("remote_mcp_server_id", String, "Filter to MCP servers backed by this remote MCP server", func() {
				Format(FormatUUID)
			})
			Attribute("tunneled_mcp_server_id", String, "Filter to MCP servers backed by this tunneled MCP server", func() {
				Format(FormatUUID)
			})
			Attribute("toolset_id", String, "Filter to MCP servers backed by this toolset", func() {
				Format(FormatUUID)
			})
			Attribute("unproxied_mcp_server_id", String, "Filter to MCP servers backed by this unproxied MCP server", func() {
				Format(FormatUUID)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListMcpServersResult)

		HTTP(func() {
			GET("/rpc/mcpServers.list")
			Param("remote_mcp_server_id")
			Param("tunneled_mcp_server_id")
			Param("toolset_id")
			Param("unproxied_mcp_server_id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMcpServers")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpServers"}`)
	})

	Method("listMcpServersForOrg", func() {
		Description("List all MCP servers across the organization")

		// Session-only, unlike the rest of the service: this dashboard flow has
		// no project selector, and API-key auth is not RBAC-enforced, so a
		// project-scoped producer key could otherwise enumerate MCP servers
		// across every project in the organization.
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
		})

		Result(ListMcpServersResult)

		HTTP(func() {
			GET("/rpc/mcpServers.listForOrg")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMcpServersForOrg")
		Meta("openapi:extension:x-speakeasy-name-override", "listForOrg")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListMcpServersForOrg"}`)
	})

	Method("listPublicSecretServers", func() {
		Description("List the organization's public MCP servers that use stored secrets. While the organization setting \"Block public MCP servers that use stored secrets\" is on, people outside the organization can no longer use these servers' tools, resources or requests that need those secrets. Requires organization admin of the requested organization, which must be the session's active organization.")

		// Session-only and organization-wide, like listMcpServersForOrg: the
		// organization settings page has no project selector.
		Security(security.Session)

		Payload(func() {
			Attribute("organization_id", String, "Organization whose servers to list. Must be the session's active organization, so the list always matches the organization whose setting is being changed.")
			Required("organization_id")
			security.SessionPayload()
		})

		Result(ListPublicSecretServersResult)

		HTTP(func() {
			GET("/rpc/mcpServers.listPublicSecretServers")
			Param("organization_id")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listPublicSecretServers")
		Meta("openapi:extension:x-speakeasy-name-override", "listPublicSecretServers")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "PublicSecretServers"}`)
	})

	Method("updateMcpServer", func() {
		Description("Update an MCP server. This is a full-record replace for the optional UUID references: fields omitted from the request become null on the stored record. name is an exception — omitting it leaves the existing display name unchanged, while providing it requires a non-empty value and recomputes the server-side slug. The id and visibility fields are required; exactly one of remote_mcp_server_id, tunneled_mcp_server_id, or toolset_id must be provided.")

		Payload(func() {
			Extend(UpdateMcpServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(McpServer)

		HTTP(func() {
			POST("/rpc/mcpServers.update")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateMcpServer"}`)
	})

	Method("setSetupGuideCompleted", func() {
		Description("Mark the provider's manual setup guide for an MCP server as done, or clear that mark. Marking it done again keeps the original completion time. Requires the same access as updateMcpServer.")

		Payload(func() {
			Attribute("id", String, "The ID of the MCP server", func() {
				Format(FormatUUID)
			})
			Attribute("completed", Boolean, "true marks the setup guide as done; false clears the mark")
			Required("id", "completed")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(McpServer)

		HTTP(func() {
			POST("/rpc/mcpServers.setSetupGuideCompleted")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setMcpServerSetupGuideCompleted")
		Meta("openapi:extension:x-speakeasy-name-override", "setSetupGuideCompleted")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetMcpServerSetupGuideCompleted"}`)
	})

	Method("setSkillsAudience", func() {
		Description("Choose who an MCP server serves its linked skills to over MCP. all_users serves them to every caller the server admits, not only members of your organization, so linked skills become as public as the server. Only a public server can be set to all_users. Requires the same access as updateMcpServer.")

		Payload(func() {
			Attribute("id", String, "The ID of the MCP server", func() {
				Format(FormatUUID)
			})
			Attribute("skills_audience", McpServerSkillsAudience, "Who the server serves its linked skills to")
			Required("id", "skills_audience")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(McpServer)

		HTTP(func() {
			POST("/rpc/mcpServers.setSkillsAudience")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setMcpServerSkillsAudience")
		Meta("openapi:extension:x-speakeasy-name-override", "setSkillsAudience")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetMcpServerSkillsAudience"}`)
	})

	Method("listToolFilters", func() {
		Description("List the tool filter scopes (tags) available on an MCP server and the tools under each, including tools excluded from all filters. Exactly one of id or slug must be provided. Read-only; reflects the explicit tool variations group resolved from the chain (mcp_servers then toolsets), deriving effective tags with the same logic as the runtime ?tags= filter. Returns filtering disabled when no explicit group is set.")

		Payload(func() {
			Attribute("id", String, "The ID of the MCP server. Mutually exclusive with slug.", func() {
				Format(FormatUUID)
			})
			Attribute("slug", String, "The slug of the MCP server. Mutually exclusive with id.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(shared.ListToolFiltersResult)

		HTTP(func() {
			GET("/rpc/mcpServers.listToolFilters")
			Param("id")
			Param("slug")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMcpServerToolFilters")
		Meta("openapi:extension:x-speakeasy-name-override", "listToolFilters")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListMcpServerToolFilters"}`)
	})

	Method("setToolMetadataBatch", func() {
		Description("Authoritative batch upsert of tool metadata for an MCP server. Every tool in the payload is upserted and any stored tool absent from the payload is soft-deleted, all in one transaction.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the MCP server the tool metadata belongs to", func() {
				Format(FormatUUID)
			})
			Attribute("tools", ArrayOf(ToolMetadataForm), "The authoritative set of tools for the MCP server. Stored tools absent from this list are soft-deleted.")
			Required("mcp_server_id", "tools")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SetToolMetadataBatchResult)

		HTTP(func() {
			PUT("/rpc/mcpServers.setToolMetadataBatch")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setMcpServerToolMetadataBatch")
		Meta("openapi:extension:x-speakeasy-name-override", "setToolMetadataBatch")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetMcpServerToolMetadataBatch"}`)
	})

	Method("addToolMetadataBatch", func() {
		Description("Strictly additive batch insert of tool metadata for an MCP server. Every tool in the payload is inserted; if any of them already has a live stored entry the whole batch fails with a conflict and nothing is inserted. Stored tools absent from the payload are left untouched and nothing is deleted. Callers are expected to send only tools they know are new.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the MCP server the tool metadata belongs to", func() {
				Format(FormatUUID)
			})
			Attribute("tools", ArrayOf(ToolMetadataForm), "The net-new tools to record. Every entry must be absent from the server's stored tool metadata.")
			Required("mcp_server_id", "tools")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(AddToolMetadataBatchResult)

		HTTP(func() {
			POST("/rpc/mcpServers.addToolMetadataBatch")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "addMcpServerToolMetadataBatch")
		Meta("openapi:extension:x-speakeasy-name-override", "addToolMetadataBatch")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AddMcpServerToolMetadataBatch"}`)
	})

	Method("listToolMetadata", func() {
		Description("List stored tool metadata for an MCP server.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the MCP server the tool metadata belongs to", func() {
				Format(FormatUUID)
			})
			Attribute("include_deleted", Boolean, "Include soft-deleted tool metadata entries in the result. Deleted entries carry a deleted_at timestamp.")
			Required("mcp_server_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListToolMetadataResult)

		HTTP(func() {
			GET("/rpc/mcpServers.listToolMetadata")
			Param("mcp_server_id")
			Param("include_deleted")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMcpServerToolMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "listToolMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListMcpServerToolMetadata"}`)
	})

	Method("setToolMetadata", func() {
		Description("Set the annotation hints of a single tool metadata entry (manual override). This is a full-record replace: omitted hints become unset on the stored record.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the MCP server the tool metadata belongs to", func() {
				Format(FormatUUID)
			})
			Attribute("tool_name", String, "The name of the tool to update")
			toolMetadataAnnotationHints()
			Required("mcp_server_id", "tool_name")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ToolMetadata)

		HTTP(func() {
			PUT("/rpc/mcpServers.setToolMetadata")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setMcpServerToolMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "setToolMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetMcpServerToolMetadata"}`)
	})

	Method("deleteToolMetadata", func() {
		Description("Soft-delete a single tool metadata entry.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the MCP server the tool metadata belongs to", func() {
				Format(FormatUUID)
			})
			Attribute("tool_name", String, "The name of the tool to delete")
			Required("mcp_server_id", "tool_name")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/mcpServers.deleteToolMetadata")
			Param("mcp_server_id")
			Param("tool_name")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteMcpServerToolMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteToolMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteMcpServerToolMetadata"}`)
	})

	Method("deleteMcpServer", func() {
		Description("Delete an MCP server. A toolset's own hosted server (its id equals the toolset id) is disabled instead, as turning MCP off on the toolset does, and stays listed with visibility disabled. Other servers, including other toolset-backed ones, are deleted.")

		Payload(func() {
			Attribute("id", String, "The ID of the MCP server to delete", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/mcpServers.delete")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteMcpServer"}`)
	})

	Method("getMcpServerUsageImpact", func() {
		Description("Preview who a breaking change to an MCP server affects: the server's active signed-in connections and when each subject last used them. Authorizes the caller as updateMcpServer does. Only sessions issued by the server's MCP sign-in are counted, so servers without sign-in report sign_in_required=false and no subjects.")

		Payload(func() {
			Attribute("id", String, "The ID of the MCP server", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(McpServerUsageImpact)

		HTTP(func() {
			GET("/rpc/mcpServers.getUsageImpact")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getMcpServerUsageImpact")
		Meta("openapi:extension:x-speakeasy-name-override", "getUsageImpact")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpServerUsageImpact"}`)
	})
})

var McpServerUsageImpact = Type("McpServerUsageImpact", func() {
	Meta("struct:pkg:path", "types")

	Description("Active signed-in usage of an MCP server, for confirming a breaking change.")

	Attribute("server_name", String, "The server's display name, which confirmations ask the operator to type.")
	Attribute("sign_in_required", Boolean, "Whether the server has an MCP sign-in. When false nothing is counted: callers are not signed in, so their usage is unknown.")
	Attribute("shared_sign_in", Boolean, "Whether the server's MCP sign-in also serves other MCP servers or gateways. Connections not bound to this server's address may then be using one of those instead.")
	Attribute("active_connection_count", Int, "Unexpired, unrevoked sessions that can reach this server.")
	Attribute("active_subject_count", Int, "Distinct subjects (people, API keys, agents, workloads, anonymous callers) holding those sessions.")
	Attribute("shared_connection_count", Int, "Of active_connection_count, the sessions issued for the whole shared sign-in rather than this server's address. Always zero when shared_sign_in is false.")
	Attribute("last_used_at", String, "Most recent use across all those sessions, accurate to within five minutes. Absent when none has a recorded use.", func() {
		Format(FormatDateTime)
	})
	Attribute("subjects", ArrayOf(McpServerUsageSubject), "Subjects holding active sessions, most recently used first.")
	Attribute("subjects_truncated", Boolean, "Whether more subjects exist than are listed.")

	Required("server_name", "sign_in_required", "shared_sign_in", "active_connection_count", "active_subject_count", "shared_connection_count", "subjects", "subjects_truncated")
})

var McpServerUsageSubject = Type("McpServerUsageSubject", func() {
	Meta("struct:pkg:path", "types")

	Description("One subject's active connections to an MCP server.")

	Attribute("subject_urn", String, "The subject URN (user:<id> | apikey:<uuid> | agent:<uuid> | anonymous:<id> | workload:<issuer-id>:<external-subject>).")
	Attribute("subject_type", String, "Subject kind: 'user', 'apikey', 'agent', 'anonymous', or 'workload'.")
	Attribute("display_name", String, "Resolved human-readable name of the subject, if known.")
	Attribute("email", String, "Email of the subject when it is a Speakeasy user.")
	Attribute("photo_url", String, "Avatar URL of the subject when it is a Speakeasy user with one.")
	Attribute("connection_count", Int, "Active sessions this subject holds.")
	Attribute("last_used_at", String, "Most recent use across this subject's sessions, accurate to within five minutes. Absent when unknown.", func() {
		Format(FormatDateTime)
	})
	Attribute("client_names", ArrayOf(String), "Self-reported names of the MCP clients behind the sessions. Unverified.")
	Attribute("shared_sign_in", Boolean, "Whether every one of this subject's sessions was issued for the whole shared sign-in rather than this server, so the subject may be using another server instead.")

	Required("subject_urn", "subject_type", "connection_count", "client_names", "shared_sign_in")
})

var McpServerVisibility = Type("McpServerVisibility", String, func() {
	Description("The visibility of an MCP server")
	Enum("disabled", "private", "public")
	Meta("struct:pkg:path", "types")
})

var McpServerSkillsAudience = Type("McpServerSkillsAudience", String, func() {
	Description("Who an MCP server serves its linked skills to over MCP. members: live members of the owning organization only. all_users: also every caller the server admits, such as end users who sign in through your own OAuth provider. all_users applies only while the server is public.")
	Enum("members", "all_users")
	Meta("struct:pkg:path", "types")
})

var CreateMcpServerForm = Type("CreateMcpServerForm", func() {
	Description("Form for creating a new MCP server. Exactly one of remote_mcp_server_id, tunneled_mcp_server_id, toolset_id, or unproxied_mcp_server_id must be provided.")

	Attribute("name", String, "A human-readable display name for the server")
	Attribute("environment_id", String, "The ID of the environment to associate with the server", func() {
		Format(FormatUUID)
	})
	Attribute("remote_mcp_server_id", String, "The ID of the remote MCP server to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("tunneled_mcp_server_id", String, "The ID of the tunneled MCP server to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("toolset_id", String, "The ID of the toolset to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("unproxied_mcp_server_id", String, "The ID of the unproxied MCP server to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("tool_variations_group_id", String, "The ID of the tool variations group enabling MCP tool filtering for this server. Omit to leave filtering disabled.", func() {
		Format(FormatUUID)
	})
	Attribute("user_session_issuer_id", String, "The ID of an existing project- or organization-owned MCP sign-in to attach. Omit to have a remote or tunneled backend sign in through the organization's MCP sign-in. This is its one organization-owned MCP sign-in, and the request is refused when it has none or several. A toolset-backed or unproxied server gets none.", func() {
		Format(FormatUUID)
	})
	Attribute("visibility", McpServerVisibility, "The visibility of the server")
	Attribute("network_access_mode", shared.NetworkAccessMode, "The allowed network surfaces. Omit to default to public_only.")

	Attribute("creator_connects", Boolean, "Also give the signed-in user creating the server Connect on it. Creating a server gives its creator Manage only, never Connect. Ignored for API keys. Rejected with toolset_id, since a server over an existing toolset shares its access.")

	Required("name", "visibility")
})

var UpdateMcpServerForm = Type("UpdateMcpServerForm", func() {
	Description("Form for updating an MCP server. This is a full-record replace for backend references: fields omitted from the request become null on the stored record. Exactly one of remote_mcp_server_id, tunneled_mcp_server_id, toolset_id, or unproxied_mcp_server_id must be provided. Omit name or user_session_issuer_id to preserve the existing value, and set clear_user_session_issuer to detach the issuer. A server with no issuer that switches onto a remote or tunneled backend without naming one signs in through the organization's one organization-owned MCP sign-in, and the request is refused when it has none or several; the slug is recomputed server-side from the resulting name.")

	Attribute("id", String, "The ID of the MCP server to update", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "A human-readable display name for the server. Omit to leave the existing name unchanged; if provided, must be non-empty.")
	Attribute("environment_id", String, "The ID of the environment to associate with the server", func() {
		Format(FormatUUID)
	})
	Attribute("remote_mcp_server_id", String, "The ID of the remote MCP server to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("tunneled_mcp_server_id", String, "The ID of the tunneled MCP server to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("toolset_id", String, "The ID of the toolset to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("unproxied_mcp_server_id", String, "The ID of the unproxied MCP server to use as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("tool_variations_group_id", String, "The ID of the tool variations group enabling MCP tool filtering for this server. Omit to disable filtering (cleared to null, consistent with the full-record replace semantics of the other UUID references).", func() {
		Format(FormatUUID)
	})
	Attribute("user_session_issuer_id", String, "The ID of an existing project- or organization-owned MCP sign-in to attach. Omit to preserve the current issuer.", func() {
		Format(FormatUUID)
	})
	Attribute("clear_user_session_issuer", Boolean, "Detach the current MCP sign-in, so the server no longer requires MCP sessions. Must not be true when user_session_issuer_id is set.")
	Attribute("visibility", McpServerVisibility, "The visibility of the server")
	Attribute("network_access_mode", shared.NetworkAccessMode, "The allowed network surfaces. Omit to preserve the stored mode.")

	Required("id", "visibility")
})

var McpServer = Type("McpServer", func() {
	Meta("struct:pkg:path", "types")

	Description("An MCP server configuration: authentication, environment, and backend selection for an MCP server.")

	Attribute("id", String, "The ID of the MCP server", func() {
		Format(FormatUUID)
	})
	Attribute("project_id", String, "The project ID this MCP server belongs to", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "A human-readable display name for the server")
	Attribute("slug", String, "A URL-safe, project-unique slug derived server-side from the name and ID")
	Attribute("platform_endpoint_slug", String, "The slug of this server's primary platform endpoint, the oldest one. Absent when no platform endpoint exists; never a custom-domain slug.")
	Attribute("legacy_platform_slug", String, "Deprecated: always absent.", func() {
		Meta("openapi:extension:x-speakeasy-deprecation-message", "Always absent; use platform_endpoint_slug instead")
	})
	Attribute("environment_id", String, "The ID of the environment associated with the server", func() {
		Format(FormatUUID)
	})
	Attribute("user_session_issuer_id", String, "The ID of the MCP sign-in that gates OAuth-based MCP client authentication for this server, if any.", func() {
		Format(FormatUUID)
	})
	Attribute("remote_mcp_server_id", String, "The ID of the remote MCP server used as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("tunneled_mcp_server_id", String, "The ID of the tunneled MCP server used as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("toolset_id", String, "The ID of the toolset used as the backend", func() {
		Format(FormatUUID)
	})
	Attribute("unproxied_mcp_server_id", String, "The ID of the unproxied MCP server used as the backend, if any. A server backed by an unproxied MCP server is never proxied by Speakeasy.", func() {
		Format(FormatUUID)
	})
	Attribute("tool_variations_group_id", String, "The ID of the tool variations group enabling MCP tool filtering for this server, if any.", func() {
		Format(FormatUUID)
	})
	Attribute("visibility", McpServerVisibility, "The visibility of the server")
	Attribute("network_access_mode", shared.NetworkAccessMode, "The effective allowed network surfaces. Existing NULL rows are public_only.")
	Attribute("toolset", McpServerToolsetSummary, "A summary of the backing toolset. Present only for toolset-backed (hosted) servers whose toolset is live.")
	Attribute("primary_endpoint_id", String, "The ID of the endpoint that stands for this server when a single address must be chosen: domain-root custom-domain endpoints first, then other custom-domain endpoints, then platform endpoints. Absent when the server has no addressable endpoint.", func() {
		Format(FormatUUID)
	})
	Attribute("primary_endpoint_url", String, "The public MCP URL of the primary endpoint. Absent when the server has no addressable endpoint.")
	Attribute("has_endpoint", Boolean, "Whether any endpoint routes to this server, including one on a custom domain that is not live yet. Absent when it could not be read.")
	Attribute("setup_guide_completed_at", String, func() {
		Description("When an admin marked the provider's manual setup guide as done. Absent while it is not done.")
		Format(FormatDateTime)
	})
	Attribute("skills_audience", McpServerSkillsAudience, "Who the server serves its linked skills to over MCP. all_users takes effect only while the server is public.")
	Attribute("created_at", String, func() {
		Description("When the MCP server was created")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("When the MCP server was last updated")
		Format(FormatDateTime)
	})

	Required("id", "project_id", "visibility", "network_access_mode", "skills_audience", "created_at", "updated_at")
})

var McpServerToolsetSummary = Type("McpServerToolsetSummary", func() {
	Meta("struct:pkg:path", "types")

	Description("A summary of the toolset backing a hosted MCP server.")

	Attribute("id", String, "The ID of the toolset", func() {
		Format(FormatUUID)
	})
	Attribute("slug", String, "The slug of the toolset")
	Attribute("name", String, "The name of the toolset")
	Attribute("description", String, "The toolset's description, if any")
	Attribute("tool_count", Int, "Number of tools the toolset serves: deployment-backed tools (HTTP and function) that resolve in the project's latest completed deployment, plus its prompt templates and registered platform tools.")
	Attribute("tool_selection_mode", String, "The toolset's tool selection mode")
	Attribute("external_oauth_server_id", String, "The ID of the external OAuth server attached to the toolset, if any", func() {
		Format(FormatUUID)
	})
	Attribute("registry_specifier", String, "The registry specifier the toolset originated from, if any")
	Attribute("hosting_mcp_server_id", String, "The ID of the MCP server that stands in for the toolset: its canonical server, whose ID is the toolset's, or when it has none, its oldest live server with a live endpoint. Absent when it has neither.", func() {
		Format(FormatUUID)
	})

	Required("id", "slug", "name", "tool_count", "tool_selection_mode")
})

var ListMcpServersResult = Type("ListMcpServersResult", func() {
	Description("Result type for listing MCP servers")

	Attribute("mcp_servers", ArrayOf(McpServer))
	Required("mcp_servers")
})

var PublicSecretServer = Type("PublicSecretServer", func() {
	Description("A public MCP server that uses stored secrets: in its environments, or in a remote MCP server's headers.")

	Attribute("id", String, "The MCP server ID.", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The MCP server's display name.")
	Attribute("slug", String, "The MCP server's slug, when it has one.")
	Attribute("project_id", String, "The ID of the project the server belongs to.", func() {
		Format(FormatUUID)
	})
	Attribute("project_slug", String, "The slug of the project the server belongs to.")
	Attribute("project_name", String, "The name of the project the server belongs to.")

	Required("id", "name", "project_id", "project_slug", "project_name")
})

var ListPublicSecretServersResult = Type("ListPublicSecretServersResult", func() {
	Description("Public MCP servers that use stored secrets.")

	Attribute("servers", ArrayOf(PublicSecretServer), "The servers, ordered by project name and then by server name.")
	Required("servers")
})

// toolMetadataAnnotationHints declares the shared MCP tool annotation hint
// attributes carried by tool metadata payloads and results. Each hint is
// tri-state: true, false, or unset (unknown).
func toolMetadataAnnotationHints() {
	Attribute("title", String, "A human-readable title for the tool")
	Attribute("read_only_hint", Boolean, "Hint that the tool does not modify its environment")
	Attribute("destructive_hint", Boolean, "Hint that the tool may perform destructive updates to its environment")
	Attribute("idempotent_hint", Boolean, "Hint that calling the tool repeatedly with the same arguments has no additional effect")
	Attribute("open_world_hint", Boolean, "Hint that the tool may interact with an open world of external entities")
}

var ToolMetadataForm = Type("ToolMetadataForm", func() {
	Description("A single tool entry in a tool metadata batch.")

	Attribute("tool_name", String, "The name of the tool")
	toolMetadataAnnotationHints()
	Required("tool_name")
})

var ToolMetadata = Type("ToolMetadata", func() {
	Meta("struct:pkg:path", "types")

	Description("Stored metadata about a tool exposed by an MCP server. The annotation hints mirror MCP tool annotations and drive annotation-aware authorization.")

	Attribute("mcp_server_id", String, "The ID of the MCP server the tool metadata belongs to", func() {
		Format(FormatUUID)
	})
	Attribute("tool_name", String, "The name of the tool")
	toolMetadataAnnotationHints()
	Attribute("created_at", String, func() {
		Description("When the tool metadata entry was created")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("When the tool metadata entry was last updated")
		Format(FormatDateTime)
	})
	Attribute("deleted_at", String, func() {
		Description("When the tool metadata entry was deleted. Only present on deleted entries returned by listToolMetadata with include_deleted.")
		Format(FormatDateTime)
	})

	Required("mcp_server_id", "tool_name", "created_at", "updated_at")
})

var SetToolMetadataBatchResult = Type("SetToolMetadataBatchResult", func() {
	Description("Result of an authoritative tool metadata batch upsert.")

	Attribute("tools", ArrayOf(ToolMetadata), "The stored tool metadata after the upsert")
	Attribute("deleted", Int, "The number of stored tools soft-deleted because they were absent from the payload")
	Required("tools", "deleted")
})

var AddToolMetadataBatchResult = Type("AddToolMetadataBatchResult", func() {
	Description("Result of a strictly additive tool metadata batch insert.")

	Attribute("tools", ArrayOf(ToolMetadata), "The tool metadata entries created by this call")
	Required("tools")
})

var ListToolMetadataResult = Type("ListToolMetadataResult", func() {
	Description("Result type for listing tool metadata")

	Attribute("tools", ArrayOf(ToolMetadata), "The stored tool metadata for the MCP server")
	Required("tools")
})
