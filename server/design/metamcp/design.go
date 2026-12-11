package metamcp

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

var _ = Service("metaMcp", func() {
	Description("Managing meta MCP servers: aggregate servers that front an explicitly managed set of MCP servers through a single endpoint.")
	Security(security.Session, security.ProjectSlug)
	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()

	Method("createMetaMcpServer", func() {
		Description("Create a new meta MCP server")

		Payload(func() {
			Extend(CreateMetaMcpServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(MetaMcpServer)

		HTTP(func() {
			POST("/rpc/metaMcp.create")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createMetaMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateMetaMcpServer"}`)
	})

	Method("getMetaMcpServer", func() {
		Description("Get a meta MCP server by id")

		Payload(func() {
			Attribute("id", String, "The ID of the meta MCP server", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(MetaMcpServer)

		HTTP(func() {
			GET("/rpc/metaMcp.get")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getMetaMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GetMetaMcpServer"}`)
	})

	Method("listMetaMcpServers", func() {
		Description("List meta MCP servers for a project")

		Payload(func() {
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListMetaMcpServersResult)

		HTTP(func() {
			GET("/rpc/metaMcp.list")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMetaMcpServers")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "MetaMcpServers"}`)
	})

	Method("listMetaMcpServersForOrg", func() {
		Description("List the ID, display name and owning project of every gateway (meta MCP server) in the organization, for choosing gateways in a role. Requires organization admin.")

		// Session-only: role editing is a dashboard flow with no project
		// selector, and the result names gateways in every project.
		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
		})

		Result(ListMetaMcpServersForOrgResult)

		HTTP(func() {
			GET("/rpc/metaMcp.listForOrg")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMetaMcpServersForOrg")
		Meta("openapi:extension:x-speakeasy-name-override", "listForOrg")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListMetaMcpServersForOrg"}`)
	})

	Method("updateMetaMcpServer", func() {
		Description("Update a meta MCP server. Omitting user_session_issuer_id preserves the stored issuer, and a gateway that would end up without one signs in through the organization's MCP sign-in, so an update can never leave a gateway serving anonymously. This is its one organization-owned MCP sign-in, and the request is refused when it has none or several. Omitting visibility or network_access_mode preserves the respective stored value, so a caller that does not manage those policies cannot change them by saving an unrelated field.")

		Payload(func() {
			Extend(UpdateMetaMcpServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(MetaMcpServer)

		HTTP(func() {
			POST("/rpc/metaMcp.update")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateMetaMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateMetaMcpServer"}`)
	})

	Method("deleteMetaMcpServer", func() {
		Description("Delete a meta MCP server. Its live memberships and MCP endpoints are deleted along with it.")

		Payload(func() {
			Attribute("id", String, "The ID of the meta MCP server to delete", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/metaMcp.delete")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteMetaMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteMetaMcpServer"}`)
	})

	Method("listMetaMcpMembers", func() {
		Description("List the members of a meta MCP server, ordered by sort order")

		Payload(func() {
			Attribute("meta_mcp_server_id", String, "The ID of the meta MCP server", func() {
				Format(FormatUUID)
			})
			Required("meta_mcp_server_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListMetaMcpMembersResult)

		HTTP(func() {
			GET("/rpc/metaMcp.listMembers")
			Param("meta_mcp_server_id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listMetaMcpMembers")
		Meta("openapi:extension:x-speakeasy-name-override", "listMembers")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "MetaMcpMembers"}`)
	})

	Method("addMetaMcpMember", func() {
		Description("Add an MCP server to a meta MCP server's member set")

		Payload(func() {
			Extend(AddMetaMcpMemberForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(MetaMcpMember)

		HTTP(func() {
			POST("/rpc/metaMcp.addMember")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "addMetaMcpMember")
		Meta("openapi:extension:x-speakeasy-name-override", "addMember")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AddMetaMcpMember"}`)
	})

	Method("updateMetaMcpMember", func() {
		Description("Update a meta MCP membership's sort order")

		Payload(func() {
			Extend(UpdateMetaMcpMemberForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(MetaMcpMember)

		HTTP(func() {
			POST("/rpc/metaMcp.updateMember")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateMetaMcpMember")
		Meta("openapi:extension:x-speakeasy-name-override", "updateMember")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateMetaMcpMember"}`)
	})

	Method("removeMetaMcpMember", func() {
		Description("Remove a member from a meta MCP server")

		Payload(func() {
			Attribute("id", String, "The ID of the membership to remove", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/metaMcp.removeMember")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "removeMetaMcpMember")
		Meta("openapi:extension:x-speakeasy-name-override", "removeMember")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoveMetaMcpMember"}`)
	})
})

var MetaMcpServerVisibility = Type("MetaMcpServerVisibility", String, func() {
	Description("The visibility of a meta MCP server. Disabled refuses traffic; private requires an MCP session.")
	Enum("disabled", "private")
	Meta("struct:pkg:path", "types")
})

var CreateMetaMcpServerForm = Type("CreateMetaMcpServerForm", func() {
	Description("Form for creating a new meta MCP server. URL addressability is managed separately through MCP endpoints.")

	Attribute("name", String, "The display name of the meta MCP server", func() {
		MinLength(1)
		MaxLength(100)
	})
	Attribute("user_session_issuer_id", String, "The ID of the MCP sign-in used to authenticate callers. Omit to use the organization's MCP sign-in. This is its one organization-owned MCP sign-in, and the request is refused when it has none or several.", func() {
		Format(FormatUUID)
	})
	Attribute("visibility", MetaMcpServerVisibility, "The visibility of the gateway. Defaults to private, which requires callers to authenticate.")
	Attribute("network_access_mode", shared.NetworkAccessMode, "The allowed network surfaces. Omit to default to public_only.")

	Attribute("creator_connects", Boolean, "Also give the signed-in user creating the server Connect on it. Creating a server gives its creator Manage only, never Connect. Ignored for API keys.")
	Required("name")
})

var UpdateMetaMcpServerForm = Type("UpdateMetaMcpServerForm", func() {
	Description("Form for updating a meta MCP server. Omitting user_session_issuer_id preserves the stored issuer, and a gateway with none signs in through the organization's MCP sign-in on the same rule as create; omitting visibility or network_access_mode preserves the respective stored value.")

	Attribute("id", String, "The ID of the meta MCP server to update", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The display name of the meta MCP server", func() {
		MinLength(1)
		MaxLength(100)
	})
	Attribute("user_session_issuer_id", String, "The ID of the MCP sign-in used to authenticate callers. Omit to keep the stored MCP sign-in.", func() {
		Format(FormatUUID)
	})
	Attribute("visibility", MetaMcpServerVisibility, "The visibility of the gateway. Omit to leave it unchanged.")
	Attribute("network_access_mode", shared.NetworkAccessMode, "The allowed network surfaces. Omit to preserve the stored mode.")
	Attribute("instructions", String, "Custom server instructions replace Speakeasy's built-in gateway instructions in MCP initialize and server/discover responses. Omit to leave them unchanged; send an empty string to restore Speakeasy's built-in gateway instructions. Limited to 10000 Unicode characters after removing NUL characters and trimming whitespace.")

	Attribute("discovery_mode", String, "The default discovery mode for connections without an explicit override. Omit to preserve the stored default.", func() { Enum("progressive", "direct", "code_mode") })

	Required("id", "name")
})

var MetaMcpServer = Type("MetaMcpServer", func() {
	Meta("struct:pkg:path", "types")

	Description("A meta MCP server: an aggregate server fronting an explicitly managed set of MCP servers. URL addressability lives on its MCP endpoints.")

	Attribute("id", String, "The ID of the meta MCP server", func() {
		Format(FormatUUID)
	})
	Attribute("organization_id", String, "The organization this meta MCP server belongs to")
	Attribute("project_id", String, "The project this meta MCP server belongs to", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The display name of the meta MCP server")
	Attribute("user_session_issuer_id", String, "The ID of the MCP sign-in used to authenticate callers. Null when no issuer is attached.", func() {
		Format(FormatUUID)
	})
	Attribute("visibility", MetaMcpServerVisibility, "The visibility of the gateway.")
	Attribute("network_access_mode", shared.NetworkAccessMode, "The effective allowed network surfaces. Existing NULL rows are public_only.")
	Attribute("instructions", String, "Operator-authored server instructions returned in the gateway's MCP initialize response. Null when the gateway serves Speakeasy's built-in instructions.")
	Attribute("code_mode_enabled", Boolean, "Whether this gateway can select Code Mode. True only when the code runtime is available, the organization has Code Mode, and the gateway requires sign-in through an MCP sign-in.")
	Attribute("discovery_mode", String, "The effective default discovery mode. Unconfigured connections follow this value.", func() { Enum("progressive", "direct", "code_mode") })

	Attribute("created_at", String, func() {
		Description("When the meta MCP server was created")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("When the meta MCP server was last updated")
		Format(FormatDateTime)
	})
	Attribute("member_count", Int, "The number of live members. Only populated by listMetaMcpServers.")

	Required("id", "organization_id", "project_id", "name", "visibility", "network_access_mode", "discovery_mode", "created_at", "updated_at")
})

var AddMetaMcpMemberForm = Type("AddMetaMcpMemberForm", func() {
	Description("Form for adding an MCP server to a meta MCP server's member set.")

	Attribute("meta_mcp_server_id", String, "The ID of the meta MCP server", func() {
		Format(FormatUUID)
	})
	Attribute("mcp_server_id", String, "The ID of the MCP server to add as a member", func() {
		Format(FormatUUID)
	})
	Attribute("sort_order", Int, "The position of the member in the ordered member set. Defaults to 0.")

	Required("meta_mcp_server_id", "mcp_server_id")
})

var UpdateMetaMcpMemberForm = Type("UpdateMetaMcpMemberForm", func() {
	Description("Form for updating a meta MCP membership.")

	Attribute("id", String, "The ID of the membership to update", func() {
		Format(FormatUUID)
	})
	Attribute("sort_order", Int, "The position of the member in the ordered member set")

	Required("id", "sort_order")
})

var MetaMcpMember = Type("MetaMcpMember", func() {
	Meta("struct:pkg:path", "types")

	Description("A membership row linking an MCP server into a meta MCP server's member set.")

	Attribute("id", String, "The ID of the membership", func() {
		Format(FormatUUID)
	})
	Attribute("mcp_server_id", String, "The ID of the member MCP server", func() {
		Format(FormatUUID)
	})
	Attribute("mcp_server_name", String, "The name of the member MCP server, when configured")
	Attribute("mcp_server_slug", String, "The slug of the member MCP server, when configured")
	Attribute("sort_order", Int, "The position of the member in the ordered member set")

	Required("id", "mcp_server_id", "sort_order")
})

var ListMetaMcpServersResult = Type("ListMetaMcpServersResult", func() {
	Description("Result type for listing meta MCP servers")

	Attribute("meta_mcp_servers", ArrayOf(MetaMcpServer))
	Required("meta_mcp_servers")
})

var MetaMcpServerName = Type("MetaMcpServerName", func() {
	Meta("struct:pkg:path", "types")

	Description("A gateway's ID, display name and owning project, without its settings.")

	Attribute("id", String, "The ID of the gateway", func() {
		Format(FormatUUID)
	})
	Attribute("project_id", String, "The project this gateway belongs to", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The display name of the gateway")

	Required("id", "project_id", "name")
})

var ListMetaMcpServersForOrgResult = Type("ListMetaMcpServersForOrgResult", func() {
	Description("Result type for listing every gateway in an organization")

	Attribute("meta_mcp_servers", ArrayOf(MetaMcpServerName))
	Required("meta_mcp_servers")
})

var ListMetaMcpMembersResult = Type("ListMetaMcpMembersResult", func() {
	Description("Result type for listing meta MCP members")

	Attribute("members", ArrayOf(MetaMcpMember))
	Required("members")
})
