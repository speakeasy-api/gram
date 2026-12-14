package plugins

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// --- Service ---

var _ = Service("plugins", func() {
	Description("Manage distributable plugin bundles of MCP servers and hooks.")
	Security(security.Session, security.ProjectSlug)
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

	distributionMethods()

	Method("listPlugins", func() {
		Description("List all plugins for the current project.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListPluginsResult)

		HTTP(func() {
			GET("/rpc/plugins.listPlugins")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listPlugins")
		Meta("openapi:extension:x-speakeasy-name-override", "listPlugins")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Plugins"}`)
	})

	Method("getPlugin", func() {
		Description("Get a plugin with its servers and assignments.")

		Payload(func() {
			Attribute("id", String, func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PluginModel)

		HTTP(func() {
			GET("/rpc/plugins.getPlugin")
			Param("id")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getPlugin")
		Meta("openapi:extension:x-speakeasy-name-override", "getPlugin")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Plugin"}`)
	})

	Method("createPlugin", func() {
		Description("Create a new plugin.")

		Payload(func() {
			Extend(CreatePluginForm)
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PluginModel)

		HTTP(func() {
			POST("/rpc/plugins.createPlugin")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusCreated)
		})

		Meta("openapi:operationId", "createPlugin")
		Meta("openapi:extension:x-speakeasy-name-override", "createPlugin")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreatePlugin"}`)
	})

	Method("updatePlugin", func() {
		Description("Update plugin metadata.")

		Payload(func() {
			Extend(UpdatePluginForm)
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PluginModel)

		// Refused when turning auto sync off while the plugin has unsynced
		// changes, or when changing the slug while auto sync is off.
		Error(string(oops.CodeFailedPrecondition), func() { Description(oops.CodeFailedPrecondition.UserMessage()) })

		HTTP(func() {
			PUT("/rpc/plugins.updatePlugin")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeFailedPrecondition), StatusPreconditionFailed, func() {
				ContentType("application/json")
			})
		})

		Meta("openapi:operationId", "updatePlugin")
		Meta("openapi:extension:x-speakeasy-name-override", "updatePlugin")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdatePlugin"}`)
	})

	Method("deletePlugin", func() {
		Description("Delete a plugin.")

		Payload(func() {
			Attribute("id", String, func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/plugins.deletePlugin")
			Param("id")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "deletePlugin")
		Meta("openapi:extension:x-speakeasy-name-override", "deletePlugin")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeletePlugin"}`)
	})

	Method("addPluginServer", func() {
		Description("Add an MCP server to a plugin.")

		Payload(func() {
			Extend(AddPluginServerForm)
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PluginServerModel)

		HTTP(func() {
			POST("/rpc/plugins.addPluginServer")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusCreated)
		})

		Meta("openapi:operationId", "addPluginServer")
		Meta("openapi:extension:x-speakeasy-name-override", "addPluginServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AddPluginServer"}`)
	})

	Method("updatePluginServer", func() {
		Description("Update a server's configuration within a plugin.")

		Payload(func() {
			Extend(UpdatePluginServerForm)
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PluginServerModel)

		HTTP(func() {
			PUT("/rpc/plugins.updatePluginServer")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updatePluginServer")
		Meta("openapi:extension:x-speakeasy-name-override", "updatePluginServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdatePluginServer"}`)
	})

	Method("removePluginServer", func() {
		Description("Remove a server from a plugin.")

		Payload(func() {
			Attribute("id", String, func() {
				Description("The plugin server ID to remove.")
				Format(FormatUUID)
			})
			Attribute("plugin_id", String, func() {
				Format(FormatUUID)
			})
			Required("id", "plugin_id")
			security.SessionPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/plugins.removePluginServer")
			Param("id")
			Param("plugin_id")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "removePluginServer")
		Meta("openapi:extension:x-speakeasy-name-override", "removePluginServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemovePluginServer"}`)
	})

	Method("setPluginAssignments", func() {
		Description("Replace all assignments for a plugin with the given list of principal URNs.")

		Payload(func() {
			Extend(SetPluginAssignmentsForm)
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(func() {
			Required("assignments")
			Attribute("assignments", ArrayOf(PluginAssignmentModel), "The updated assignments.")
		})

		HTTP(func() {
			PUT("/rpc/plugins.setPluginAssignments")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setPluginAssignments")
		Meta("openapi:extension:x-speakeasy-name-override", "setPluginAssignments")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetPluginAssignments"}`)
	})

	Method("listAudiences", func() {
		Description("List the audiences that can be assigned to plugins.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ListAudiencesResult)

		HTTP(func() {
			GET("/rpc/plugins.listAudiences")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listAudiences")
		Meta("openapi:extension:x-speakeasy-name-override", "listAudiences")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Audiences"}`)
	})

	Method("downloadPluginPackage", func() {
		Description("Download a ZIP of a single plugin package for direct installation.")
		Error(string(oops.CodeFailedPrecondition), func() { Description(oops.CodeFailedPrecondition.UserMessage()) })

		Payload(func() {
			Attribute("plugin_id", String, func() {
				Description("The plugin to download.")
				Format(FormatUUID)
			})
			Attribute("platform", String, func() {
				Description("Target platform to download plugins for.")
				Enum("claude", "cursor", "codex", "agent-plugin")
			})
			Required("plugin_id", "platform")
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(func() {
			Attribute("content_type", String)
			Attribute("content_disposition", String)
			Required("content_type", "content_disposition")
		})

		HTTP(func() {
			GET("/rpc/plugins.downloadPluginPackage")
			Param("plugin_id")
			Param("platform")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK, func() {
				ContentType("application/zip")
				Header("content_type:Content-Type")
				Header("content_disposition:Content-Disposition")
			})
			Response(string(oops.CodeFailedPrecondition), StatusPreconditionFailed, func() {
				ContentType("application/json")
			})
			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "downloadPluginPackage")
		Meta("openapi:extension:x-speakeasy-name-override", "downloadPluginPackage")
	})

	Method("rotateObservabilityCredential", func() {
		Description("Rotate the observability plugin's hooks-scoped ingest credential. Mints a replacement key, republishes the marketplace when possible so installs pick it up, and either revokes previous plugin hooks keys immediately or keeps them valid for a grace window.")

		Payload(func() {
			Attribute("previous_key_fate", String, func() {
				Description("What happens to existing observability plugin hooks keys after the replacement is minted.")
				Enum("revoke_immediately", "grace")
			})
			Required("previous_key_fate")
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(RotateObservabilityCredentialResult)

		// Refused when a plugin server has no usable package address.
		Error(string(oops.CodeFailedPrecondition), func() { Description(oops.CodeFailedPrecondition.UserMessage()) })

		HTTP(func() {
			POST("/rpc/plugins.rotateObservabilityCredential")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeFailedPrecondition), StatusPreconditionFailed, func() {
				ContentType("application/json")
			})
		})

		Meta("openapi:operationId", "rotateObservabilityCredential")
		Meta("openapi:extension:x-speakeasy-name-override", "rotateObservabilityCredential")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RotateObservabilityCredential"}`)
	})

	Method("downloadObservabilityPlugin", func() {
		Description("Download a ZIP of the per-org observability plugin (Speakeasy hooks). Mints a fresh hooks-scoped API key on each download and embeds it in the plugin's hook script.")

		Payload(func() {
			Attribute("platform", String, func() {
				Description("Target platform.")
				Enum("claude", "cursor", "codex", "opencode", "copilot", "openclaw", "pi", "vibe")
			})
			Required("platform")
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(func() {
			Attribute("content_type", String)
			Attribute("content_disposition", String)
			Required("content_type", "content_disposition")
		})

		HTTP(func() {
			GET("/rpc/plugins.downloadObservabilityPlugin")
			Param("platform")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK, func() {
				ContentType("application/zip")
				Header("content_type:Content-Type")
				Header("content_disposition:Content-Disposition")
			})
			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "downloadObservabilityPlugin")
		Meta("openapi:extension:x-speakeasy-name-override", "downloadObservabilityPlugin")
	})

	Method("downloadCodexInstallScript", func() {
		Description("Download a bash install script that registers the Codex observability marketplace and pre-approves all hook events. Requires a published marketplace.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(func() {
			Attribute("content_type", String)
			Attribute("content_disposition", String)
			Required("content_type", "content_disposition")
		})

		HTTP(func() {
			GET("/rpc/plugins.downloadCodexInstallScript")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK, func() {
				ContentType("text/x-shellscript")
				Header("content_type:Content-Type")
				Header("content_disposition:Content-Disposition")
			})
			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "downloadCodexInstallScript")
		Meta("openapi:extension:x-speakeasy-name-override", "downloadCodexInstallScript")
	})

	Method("getPublishStatus", func() {
		Description("Check whether GitHub publishing is configured and connected for this project.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PublishStatusResult)

		HTTP(func() {
			GET("/rpc/plugins.getPublishStatus")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getPublishStatus")
		Meta("openapi:extension:x-speakeasy-name-override", "getPublishStatus")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "PublishStatus"}`)
	})

	Method("publishPlugins", func() {
		Description("Generate and publish all plugin packages to a GitHub repository.")

		Payload(func() {
			Attribute("github_usernames", ArrayOf(String), "GitHub usernames to add as collaborators on the repo.")
			Attribute("include_paused_plugins", Boolean, "Whether to publish pending edits of plugins with automatic sync paused. Defaults to true for manual sync; set false for observability setup or collaborator management.")
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(PublishPluginsResult)

		// Refused when a plugin server has no usable package address.
		Error(string(oops.CodeFailedPrecondition), func() { Description(oops.CodeFailedPrecondition.UserMessage()) })

		HTTP(func() {
			POST("/rpc/plugins.publishPlugins")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeFailedPrecondition), StatusPreconditionFailed, func() {
				ContentType("application/json")
			})
		})

		Meta("openapi:operationId", "publishPlugins")
		Meta("openapi:extension:x-speakeasy-name-override", "publishPlugins")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "PublishPlugins"}`)
	})

	Method("getMarketplaceSettings", func() {
		Description("Get the marketplace settings for the current project, including the effective marketplace name and the server-side default.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(MarketplaceSettingsResult)

		HTTP(func() {
			GET("/rpc/plugins.getMarketplaceSettings")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getMarketplaceSettings")
		Meta("openapi:extension:x-speakeasy-name-override", "getMarketplaceSettings")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "MarketplaceSettings"}`)
	})

	Method("updateMarketplaceSettings", func() {
		Description("Update the marketplace settings for the current project. If a marketplace is already published, the updated settings are pushed to GitHub before the call returns.")

		Payload(func() {
			Attribute("marketplace_name", String, "Override for the marketplace name (the identifier users type as `<plugin>@<marketplace>`). Pass an empty string to clear the override and fall back to the default. Omit to leave the current override unchanged.")
			Attribute("observability_enabled", Boolean, "Whether this project's observability plugin is included in the published marketplace and installed by the device agent. Omit to leave the current value unchanged.")
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(UpdateMarketplaceSettingsResult)

		// Refused when the republish finds a plugin server with no usable
		// package address. The settings are saved before the republish.
		Error(string(oops.CodeFailedPrecondition), func() { Description(oops.CodeFailedPrecondition.UserMessage()) })

		HTTP(func() {
			POST("/rpc/plugins.updateMarketplaceSettings")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeFailedPrecondition), StatusPreconditionFailed, func() {
				ContentType("application/json")
			})
		})

		Meta("openapi:operationId", "updateMarketplaceSettings")
		Meta("openapi:extension:x-speakeasy-name-override", "updateMarketplaceSettings")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateMarketplaceSettings"}`)
	})
})

// --- Models ---

// PluginServerModel represents one toolset, MCP server, or gateway in a plugin.
var PluginServerModel = Type("PluginServer", func() {
	Required("id", "display_name", "policy", "sort_order", "created_at")

	Attribute("id", String, func() {
		Description("Unique plugin server identifier.")
		Format(FormatUUID)
	})
	Attribute("toolset_id", String, func() {
		Description("Speakeasy toolset ID. A hosted MCP server with a live canonical MCP server sets toolset_id and mcp_server_id to the same id; otherwise exactly one backend ID is set.")
		Format(FormatUUID)
	})
	Attribute("mcp_server_id", String, func() {
		Description("Speakeasy MCP server ID. A hosted MCP server with a live canonical MCP server sets toolset_id and mcp_server_id to the same id; otherwise exactly one backend ID is set.")
		Format(FormatUUID)
	})
	Attribute("meta_mcp_server_id", String, func() {
		Description("MCP gateway ID. When set, no other backend ID is set.")
		Format(FormatUUID)
	})
	Attribute("display_name", String, "Display name shown in generated plugin config.")
	Attribute("policy", String, func() {
		Description("Whether this server is required or optional.")
		Enum("required", "optional")
	})
	Attribute("sort_order", Int32, "Ordering within the plugin.")
	Attribute("address_issue", String, "Why this server has no usable address, so plugin packages cannot include it. Absent when its address resolves. Set only on plugin reads.", func() {
		Enum("private_network_not_set_up", "no_private_endpoint", "no_public_endpoint", "unproxied_requires_public_only", "unknown_network_mode")
	})
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
})

// PluginAssignmentModel represents a role or user assignment for a plugin.
var PluginAssignmentModel = Type("PluginAssignment", func() {
	Required("id", "principal_urn", "install_mode", "created_at")

	Attribute("id", String, func() {
		Description("Unique assignment identifier.")
		Format(FormatUUID)
	})
	Attribute("principal_urn", String, "Principal URN (e.g. role:organization:<uuid>, user:id, or *).")
	Attribute("install_mode", String, func() {
		Description("How the device agent installs the plugin for this audience. `required`: installed, and the user can't turn it off. `default`: installed, and the user can turn it off. `available`: not installed until the user turns it on.")
		shared.InstallModeEnum()
	})
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
})

var PluginAudienceModel = Type("PluginAudience", func() {
	Required("kind", "display_name", "principal_urn")

	Attribute("kind", String, func() {
		Description("Audience kind.")
		Enum("everyone", "role", "directory_group", "directory_attribute")
	})
	Attribute("display_name", String, "Display name for the audience.")
	Attribute("member_count", Int64, "Number of current members, when the audience has an enumerable membership.")
	Attribute("principal_urn", String, "Principal URN used to assign the audience to a plugin.")
})

// PluginModel is the full plugin representation.
var PluginModel = Type("Plugin", func() {
	Required("id", "name", "slug", "auto_created", "auto_sync_enabled", "auto_add_servers_enabled", "agent_plugins_v1_compatible", "created_at", "updated_at")

	Attribute("id", String, func() {
		Description("Unique plugin identifier.")
		Format(FormatUUID)
	})
	Attribute("name", String, "Display name.")
	Attribute("slug", String, "URL-safe identifier, unique per org.")
	Attribute("description", String, "Optional description.")
	Attribute("is_default", Boolean, "Whether this is the project's fallback plugin that new servers attach to.")
	Attribute("auto_created", Boolean, "Whether automatic role distribution created this plugin. Read-only; preserved after edits and reuse.")
	Attribute("auto_sync_enabled", Boolean, "Whether changes to this plugin publish to the marketplace automatically. When false, they wait until someone syncs the marketplace by hand.")
	Attribute("auto_add_servers_enabled", Boolean, "Whether the plugin's role audiences add and remove its MCP servers automatically, based on the MCP servers those roles can use. When false, only manual changes alter the plugin's server list.")
	Attribute("server_count", Int64, "Number of active servers in this plugin.")
	Attribute("skill_count", Int64, "Number of active skills in this plugin.")
	Attribute("assignment_count", Int64, "Number of role/user assignments.")
	Attribute("agent_plugins_v1_compatible", Boolean, "Whether the plugin's complete current intended state can be published as an Agent Plugins 1.0 package.")
	Attribute("servers", ArrayOf(PluginServerModel), "Servers included in this plugin.")
	Attribute("assignments", ArrayOf(PluginAssignmentModel), "Role/user assignments.")
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Format(FormatDateTime)
	})
})

// --- Forms ---

var CreatePluginForm = Type("CreatePluginForm", func() {
	Required("name")

	Attribute("name", String, "Display name for the plugin.")
	Attribute("slug", String, "Optional URL-safe identifier. Auto-generated from name if omitted.")
	Attribute("description", String, "Optional description.")
	Attribute("auto_sync_enabled", Boolean, "Whether changes to this plugin publish to the marketplace automatically. Defaults to true. When false, the plugin stays out of the marketplace until someone syncs it by hand.")
	Attribute("auto_add_servers_enabled", Boolean, "Whether the plugin's role audiences add and remove its MCP servers automatically. Defaults to false.")
})

var UpdatePluginForm = Type("UpdatePluginForm", func() {
	Required("id", "name", "slug")

	Attribute("id", String, func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "Updated display name.")
	Attribute("slug", String, "Updated slug.")
	Attribute("description", String, "Updated description.")
	Attribute("auto_sync_enabled", Boolean, "Whether changes to this plugin publish to the marketplace automatically. Omit to keep the current setting. Turning it off is refused while the plugin has changes that haven't been synced, and the slug can't change while it is off.")
	Attribute("auto_add_servers_enabled", Boolean, "Whether the plugin's role audiences add and remove its MCP servers automatically. Omit to keep the current setting. Turning it on adds the MCP servers its assigned roles can use now, except ones an admin removed before.")
})

var AddPluginServerForm = Type("AddPluginServerForm", func() {
	Required("plugin_id")

	Attribute("plugin_id", String, func() {
		Format(FormatUUID)
	})
	Attribute("toolset_id", String, func() {
		Description("Speakeasy toolset ID. Provide exactly one of toolset_id, mcp_server_id, or meta_mcp_server_id; a hosted MCP server's toolset_id and mcp_server_id may both be sent when equal.")
		Format(FormatUUID)
	})
	Attribute("mcp_server_id", String, func() {
		Description("Speakeasy MCP server ID. Provide exactly one backend ID; a hosted MCP server's toolset_id and mcp_server_id may both be sent when equal.")
		Format(FormatUUID)
	})
	Attribute("meta_mcp_server_id", String, func() {
		Description("MCP gateway ID. Provide exactly one backend ID.")
		Format(FormatUUID)
	})
	Attribute("display_name", String, "Display name for the server. Defaults to the backing server name when omitted.")
	Attribute("policy", String, func() {
		Enum("required", "optional")
		Default("required")
	})
	Attribute("sort_order", Int32, func() {
		Default(0)
	})
})

var UpdatePluginServerForm = Type("UpdatePluginServerForm", func() {
	Required("id", "plugin_id", "display_name")

	Attribute("id", String, func() {
		Format(FormatUUID)
	})
	Attribute("plugin_id", String, func() {
		Format(FormatUUID)
	})
	Attribute("display_name", String)
	Attribute("policy", String, func() {
		Enum("required", "optional")
		Default("required")
	})
	Attribute("sort_order", Int32, func() {
		Default(0)
	})
})

var SetPluginAssignmentsForm = Type("SetPluginAssignmentsForm", func() {
	Required("plugin_id", "principal_urns")

	Attribute("plugin_id", String, func() {
		Format(FormatUUID)
	})
	Attribute("principal_urns", ArrayOf(String), "List of principal URNs to assign.")
	Attribute("install_modes", MapOf(String, String, func() {
		Elem(func() {
			shared.InstallModeEnum()
		})
	}), "Install mode per principal URN in principal_urns. A principal missing from this map keeps its current mode, or gets `default` when it is newly assigned.")
})

// --- Results ---

var ListPluginsResult = Type("ListPluginsResult", func() {
	Required("plugins")
	Attribute("plugins", ArrayOf(PluginModel), "The plugins in the organization.")
})

var ListAudiencesResult = Type("ListAudiencesResult", func() {
	Required("audiences")

	Attribute("audiences", ArrayOf(PluginAudienceModel), "Audiences that can be assigned to plugins.")
})

var PublishStatusResult = Type("PublishStatusResult", func() {
	Required("configured", "connected", "observability_published")

	Attribute("observability_published", Boolean, "Whether observability is enabled and the published marketplace carries the current hooks release and configuration. False when missing or deferred by the rollout.")
	Attribute("configured", Boolean, "Whether GitHub publishing is configured on the server.")
	Attribute("connected", Boolean, "Whether this project's GitHub marketplace connection is ready to publish.")
	Attribute("configuration_write_allowed", Boolean, "Whether the current session can edit plugin configuration under the marketplace restrictions. Does not replace plugin write authorization.")
	Attribute("repo_owner", String, "GitHub repo owner, if connected.")
	Attribute("repo_name", String, "GitHub repo name, if connected.")
	Attribute("repo_url", String, "Full GitHub repository URL, if connected.")
	Attribute("marketplace_url", String, "Git-based Claude Code marketplace URL — the value to pass to `/plugin marketplace add` or set as the source URL in `extraKnownMarketplaces`. Present once a marketplace token has been minted, which happens automatically on the first publish.")
	Attribute("claude_observability_plugin", String, "Slug of the generated Claude Code observability plugin in the published marketplace — install as `<slug>@<marketplace name>`. Present when connected.")
	Attribute("codex_observability_plugin", String, "Slug of the generated Codex observability plugin in the published marketplace — install as `<slug>@<marketplace name>`. Present when connected.")
	Attribute("cursor_observability_plugin", String, "Slug of the generated Cursor observability plugin in the published marketplace — the value to mark required in Cursor's team marketplace. Present when connected.")
	Attribute("vibe_observability_available", Boolean, "Whether the Mistral Vibe observability plugin ZIP can be downloaded right now: the pinned hooks release's relay carries the vibe provider and the org name satisfies the Agent Plugins 1.0 name schema. Present (true or false) when connected and observability is enabled for the project.")
	Attribute("vibe_observability_plugin", String, "Slug of the generated Mistral Vibe observability plugin's install directory (`~/.vibe/plugins/<slug>`) — present only when connected, observability is enabled, the vibe package is available, and the stored published hooks version equals the current generator version, i.e. the published marketplace repo actually carries the package. The marketplace repo directory is `<slug>-vibe`.")
	Attribute("has_collaborators", Boolean, "Whether the repo has at least one directly-added GitHub collaborator (excludes access granted via org membership/teams). Absent when the project is not connected.")
	Attribute("up_to_date", Boolean, "Whether the project's current plugin state matches what was last published to GitHub, including changes of plugins whose auto sync is off that wait for a manual sync. Absent when the project is not connected, or when the connection predates content fingerprinting (freshness can't be determined).")
	Attribute("automatic_sync_pending", Boolean, "Whether an automatic publish would change the published marketplace. False while the only pending changes belong to plugins whose auto sync is off, which publish only on a manual sync. Absent when up_to_date is absent.")
	Attribute("plugins", ArrayOf(PluginPublishStatus), "Each live plugin's own freshness. Absent when up_to_date is absent.")
	Attribute("last_published_at", String, func() {
		Description("When the project was last published to GitHub. Absent when the project is not connected.")
		Format(FormatDateTime)
	})
	Attribute("live_version", String, "Version stamped into the currently published plugin.json manifests (e.g. 0.1.1783692954) — the version plugin clients such as Claude Code report for installed plugins. Absent when the project is not connected or the live version could not be determined.")
})

var PluginPublishStatus = Type("PluginPublishStatus", func() {
	Required("slug", "up_to_date", "awaiting_manual_sync")

	Attribute("slug", String, "The plugin's slug.")
	Attribute("up_to_date", Boolean, "Whether the plugin's published package is current. With auto sync on: an automatic publish would push nothing new for it, its package and the marketplace manifests alike. With auto sync off: its package matches what it was last published with.")
	Attribute("awaiting_manual_sync", Boolean, "Whether the plugin's auto sync is off and it has changes, or has never been published, so only a manual sync publishes it.")
})

var PublishPluginsResult = Type("PublishPluginsResult", func() {
	Required("repo_url")
	Attribute("repo_url", String, "The URL of the published GitHub repository.")
})

var MarketplaceSettingsResult = Type("MarketplaceSettingsResult", func() {
	Required("default_name", "effective_name", "observability_enabled")

	Attribute("marketplace_name", String, "User-provided override for the marketplace name. Absent when no override is configured.")
	Attribute("default_name", String, "The default marketplace name used when no override is configured.")
	Attribute("effective_name", String, "The marketplace name that will be used at publish time (override if set, otherwise default).")
	Attribute("observability_enabled", Boolean, "Whether this project's observability plugin is included in the published marketplace and installed by the device agent. New marketplaces require explicit opt-in; existing publications retain observability when already enabled.")
})

var UpdateMarketplaceSettingsResult = Type("UpdateMarketplaceSettingsResult", func() {
	Required("settings", "republished")

	Attribute("settings", MarketplaceSettingsResult, "The updated marketplace settings.")
	Attribute("republished", Boolean, "Whether the marketplace was automatically republished to GitHub as part of this update.")
	Attribute("hooks_update_deferred", Boolean, "True when the new name reached the MCP plugins and marketplace manifests but the observability (hooks) plugin could not be updated yet because the organization is not approved for the latest hooks version; it will update automatically once the organization is rolled forward.")
})

var RotatedObservabilityKey = Type("RotatedObservabilityKey", func() {
	Required("id", "name", "key_prefix")

	Attribute("id", String, func() {
		Description("The API key ID.")
		Format(FormatUUID)
	})
	Attribute("name", String, "The API key name.")
	Attribute("key_prefix", String, "The recognizable prefix of the previous key.")
	Attribute("expires_at", String, func() {
		Description("When this key stops authenticating. A key already inside a shorter grace window keeps its earlier deadline, so this can precede the rotation's own deadline. Absent when the key was revoked immediately.")
		Format(FormatDateTime)
	})
})

var RotateObservabilityCredentialResult = Type("RotateObservabilityCredentialResult", func() {
	Required("key", "key_prefix", "previous_key_fate", "previous_keys", "previous_keys_retired", "marketplace_republished")

	Attribute("key", String, "The newly minted hooks-scoped API key. Returned only on this response.")
	Attribute("key_prefix", String, "The recognizable prefix of the new key.")
	Attribute("previous_key_fate", String, func() {
		Description("What happened to previous observability plugin hooks keys.")
		Enum("revoke_immediately", "grace")
	})
	Attribute("previous_keys", ArrayOf(RotatedObservabilityKey), "Previous observability plugin hooks keys that were revoked or scheduled to expire.")
	Attribute("previous_keys_expire_at", String, func() {
		Description("The latest deadline among previous keys when previous_key_fate is grace. Individual keys can expire earlier, so this is an upper bound rather than a shared deadline; per-key deadlines are on previous_keys.")
		Format(FormatDateTime)
	})
	Attribute("previous_keys_retired", Boolean, "Whether the chosen fate was applied to the previous keys. False means the replacement was created and published but retiring the previous keys failed, so they are still valid and the rotation should be retried.")
	Attribute("marketplace_republished", Boolean, "Whether the published marketplace was updated with the new credential.")
	Attribute("marketplace_update_deferred", Boolean, "True when a marketplace exists but could not be updated yet (for example the organization is not approved for the latest hooks version, or GitHub publishing is unavailable). Existing marketplace installs keep the previous credential until the marketplace is republished.")
})
