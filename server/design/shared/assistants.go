package shared

import . "goa.design/goa/v3/dsl"

var AssistantToolsetRef = Type("AssistantToolsetRef", func() {
	Meta("struct:pkg:path", "types")

	Attribute("toolset_slug", String, "The toolset slug exposed to the assistant.")
	Attribute("environment_slug", String, "Optional environment slug used when invoking the toolset.")

	Required("toolset_slug")
})

var AssistantMCPServerRef = Type("AssistantMCPServerRef", func() {
	Meta("struct:pkg:path", "types")

	Attribute("mcp_server_slug", String, "The MCP server slug exposed to the assistant. Covers every backend, including hosted (toolset-backed) servers.")
	Attribute("environment_slug", String, "Optional environment slug used when connecting to the MCP server.")
	Attribute("endpoint_slug", String, "The slug of the server's Speakeasy-hosted MCP endpoint (/mcp/{endpoint_slug}). Populated on reads; ignored on writes. Absent when the server has no Speakeasy-hosted endpoint.")

	Required("mcp_server_slug")
})

var AssistantSkillRef = Type("AssistantSkillRef", func() {
	Meta("struct:pkg:path", "types")

	Attribute("skill_id", String, "The attached skill ID.", func() { Format(FormatUUID) })
	Attribute("pinned_version_id", String, "The pinned version, absent when tracking latest valid.", func() { Format(FormatUUID) })
	Attribute("resolved_version_id", String, "The currently resolved valid version. Absent when the attachment has no version it can serve: a skill with an authored version never resolves an unpinned attachment to a captured version.", func() { Format(FormatUUID) })

	Required("skill_id")
})

var Assistant = Type("Assistant", func() {
	Meta("struct:pkg:path", "types")

	Attribute("id", String, "The assistant ID.", func() {
		Format(FormatUUID)
	})
	Attribute("project_id", String, "The project ID owning the assistant.", func() {
		Format(FormatUUID)
	})
	Attribute("created_by_user_id", String, "The ID of the user who created the assistant, if known.")
	Attribute("identity_state", String, "NEVER_CONFIGURED when the assistant has no dedicated agent, ACTIVE when its dedicated agent is usable, and UNAVAILABLE when that agent is suspended, revoked, or deleted. This is configuration state, not permission to execute.", func() {
		Enum("NEVER_CONFIGURED", "ACTIVE", "UNAVAILABLE")
	})
	Attribute("agent_id", String, "The assistant's dedicated agent ID, when it has one.", func() { Format(FormatUUID) })
	Attribute("name", String, "The assistant name.")
	Attribute("model", String, "The model identifier used by the assistant.")
	Attribute("reasoning_effort", String, "The reasoning effort used by the assistant.", func() { Enum("none", "low", "medium", "high") })
	Attribute("instructions", String, "The system instructions for the assistant.")
	Attribute("toolsets", ArrayOf(AssistantToolsetRef), "Hosted (toolset-backed) MCP servers attached to the assistant, by toolset slug.")
	Attribute("mcp_servers", ArrayOf(AssistantMCPServerRef), "MCP servers attached to the assistant that are not hosted (toolset-backed); hosted servers are listed under toolsets.")
	Attribute("skills", ArrayOf(AssistantSkillRef), "Skills attached to the assistant.")
	Attribute("warm_ttl_seconds", Int, "Warm runtime TTL in seconds.")
	Attribute("max_concurrency", Int, "Maximum active warm runtimes for the assistant.")
	Attribute("runtime_version", Int, "Desired runtime protocol version: 2 is the default runtime, 3 is Kit. Runtime changes require a settled assistant and available destination.", func() {
		Enum(2, 3)
	})
	Attribute("status", String, "The assistant status.", func() {
		Enum("active", "paused")
	})
	Attribute("created_at", String, "Creation timestamp.", func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, "Last update timestamp.", func() {
		Format(FormatDateTime)
	})

	Required(
		"id",
		"project_id",
		"name",
		"model",
		"reasoning_effort",
		"instructions",
		"toolsets",
		"mcp_servers",
		"skills",
		"warm_ttl_seconds",
		"max_concurrency",
		"runtime_version",
		"status",
		"created_at",
		"updated_at",
	)
})

var AssistantMemory = Type("AssistantMemory", func() {
	Meta("struct:pkg:path", "types")

	Attribute("id", String, "The assistant memory ID.", func() {
		Format(FormatUUID)
	})
	Attribute("assistant_id", String, "The assistant ID owning the memory.", func() {
		Format(FormatUUID)
	})
	Attribute("content", String, "The memory content.")
	Attribute("tags", ArrayOf(String), "Tags associated with the memory.")
	Attribute("created_at", String, "Creation timestamp.", func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, "Last update timestamp.", func() {
		Format(FormatDateTime)
	})
	Attribute("last_access", String, "Timestamp of the most recent access.", func() {
		Format(FormatDateTime)
	})
	Attribute("valid_at", String, "Timestamp at which the memory becomes valid.", func() {
		Format(FormatDateTime)
	})
	Attribute("superseded_at", String, "Timestamp at which the memory was superseded by another memory.", func() {
		Format(FormatDateTime)
	})
	Attribute("deleted_at", String, "Timestamp at which the memory was soft-deleted.", func() {
		Format(FormatDateTime)
	})
	Attribute("supersedes_id", String, "The ID of the memory this one supersedes, if any.", func() {
		Format(FormatUUID)
	})

	Required(
		"id",
		"assistant_id",
		"content",
		"tags",
		"created_at",
		"updated_at",
		"last_access",
		"valid_at",
	)
})
