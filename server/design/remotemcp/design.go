package remotemcp

import (
	. "goa.design/goa/v3/dsl"

	mcpservers "github.com/speakeasy-api/gram/server/design/mcpservers"
	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

var _ = Service("remoteMcp", func() {
	Description("Managing remote MCP servers.")
	Security(security.Session, security.ProjectSlug)
	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()

	Method("createServer", func() {
		Description("Create a new remote MCP server")

		Payload(func() {
			Extend(CreateServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServer)

		HTTP(func() {
			POST("/rpc/remoteMcp.createServer")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createRemoteMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "createServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateRemoteMcpServer"}`)
	})

	Method("createServerAndMcpServer", func() {
		Description("Create a remote MCP server and its linked, disabled MCP server atomically. The dashboard uses this workflow so a failed linked-server creation never leaves an orphan remote source.")

		Payload(func() {
			Extend(CreateServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(CreateServerAndMcpServerResult)

		HTTP(func() {
			POST("/rpc/remoteMcp.createServerAndMcpServer")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createRemoteMcpServerAndMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "createServerAndMcpServer")
	})

	Method("listServers", func() {
		Description("List all remote MCP servers for a project")

		Payload(func() {
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListServersResult)

		HTTP(func() {
			GET("/rpc/remoteMcp.listServers")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRemoteMcpServers")
		Meta("openapi:extension:x-speakeasy-name-override", "listServers")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoteMcpServers"}`)
	})

	Method("getServer", func() {
		Description("Get a remote MCP server by ID or slug. Exactly one of id or slug must be provided.")

		Payload(func() {
			Attribute("id", String, "The ID of the remote MCP server. Mutually exclusive with slug.", func() {
				Format(FormatUUID)
			})
			Attribute("slug", String, "The slug of the remote MCP server. Mutually exclusive with id.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServer)

		HTTP(func() {
			GET("/rpc/remoteMcp.getServer")
			Param("id")
			Param("slug")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRemoteMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "getServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GetRemoteMcpServer"}`)
	})

	Method("updateServer", func() {
		Description("Update a remote MCP server")

		Payload(func() {
			Extend(UpdateServerForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServer)

		HTTP(func() {
			POST("/rpc/remoteMcp.updateServer")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateRemoteMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "updateServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateRemoteMcpServer"}`)
	})

	Method("upgradeServer", func() {
		Description("Upgrade a remote MCP server installed from Speakeasy's catalogue to the entry's current default version. Allowed only when the server's upgrade has self_serve set: the versions sign in the same way and the server's endpoint can be chosen safely. When the URL changes, users who signed in through the old URL may need to sign in again.")

		Payload(func() {
			Attribute("id", String, "The ID of the remote MCP server", func() {
				Format(FormatUUID)
			})
			Attribute("to_version", String, "The version to upgrade to, from the server's upgrade. The upgrade is refused if the catalogue's default has moved on.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
			Required("id", "to_version")
		})

		Result(RemoteMcpServer)

		HTTP(func() {
			POST("/rpc/remoteMcp.upgradeServer")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "upgradeRemoteMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "upgradeServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpgradeRemoteMcpServer"}`)
	})

	Method("discoverProtectedResourceMetadata", func() {
		Description("Probe the remote MCP server's origin for an RFC 9728 .well-known/oauth-protected-resource document and return either the parsed metadata or a typed unavailability reason. Runs server-side under guardian.Policy so production resource servers without CORS can still be inspected.")

		Payload(func() {
			Attribute("remote_mcp_server_id", String, "The ID of the remote MCP server to probe.", func() {
				Format(FormatUUID)
			})
			Required("remote_mcp_server_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ProtectedResourceMetadataDiscovery)

		HTTP(func() {
			POST("/rpc/remoteMcp.discoverProtectedResourceMetadata")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "discoverRemoteMcpProtectedResourceMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "discoverProtectedResourceMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DiscoverRemoteMcpProtectedResourceMetadata"}`)
	})

	Method("getServerScopes", func() {
		Description("Report the scope state of the protected resource a remote-backed MCP server's logins are for: the operator pin, which belongs to the protected resource and so is shared by every server in the project with the same remote URL, the scopes the resource advertises and last challenged with, the organization's resource scope discovery flag, and what a login through each bound client would request now. Requires read access to the server only. Reads cached state only; never contacts the resource.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the remote-backed MCP server.", func() {
				Format(FormatUUID)
			})
			Required("mcp_server_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServerScopes)

		HTTP(func() {
			GET("/rpc/remoteMcp.getServerScopes")
			Param("mcp_server_id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRemoteMcpServerScopes")
		Meta("openapi:extension:x-speakeasy-name-override", "getServerScopes")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GetRemoteMcpServerScopes"}`)
	})

	Method("setServerScopePin", func() {
		Description("Pin the scopes logins to a remote-backed MCP server's protected resource request, or clear the pin with an empty list. The pin belongs to the protected resource, so it applies to every server in the project with the same remote URL, and the caller needs write access to all of them. Returns the scope state re-read after the write.")

		Payload(func() {
			Attribute("mcp_server_id", String, "The ID of the remote-backed MCP server.", func() {
				Format(FormatUUID)
			})
			Attribute("scopes", ArrayOf(String, func() {
				MaxLength(256)
			}), "Scopes to pin on the server's protected resource, shared by servers with the same remote URL, in request order. Whitespace is trimmed, blanks and duplicates are dropped, and at most 100 scopes may remain; an empty list clears the pin.", func() {
				MaxLength(1000)
			})
			Required("mcp_server_id", "scopes")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServerScopes)

		HTTP(func() {
			POST("/rpc/remoteMcp.setServerScopePin")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setRemoteMcpServerScopePin")
		Meta("openapi:extension:x-speakeasy-name-override", "setServerScopePin")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetRemoteMcpServerScopePin"}`)
	})

	Method("probeURL", func() {
		Description("Probe a candidate remote MCP server URL by issuing an MCP initialize request and reporting whether MCP is available, authentication is required, the response is invalid, or the server is unreachable.")

		Payload(func() {
			Extend(ProbeURLForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ProbeURLResult)

		HTTP(func() {
			POST("/rpc/remoteMcp.probeURL")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "probeRemoteMcpURL")
		Meta("openapi:extension:x-speakeasy-name-override", "probeURL")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ProbeRemoteMcpURL"}`)
	})

	Method("verifyURL", func() {
		Description("Probe a candidate remote MCP server URL and return the legacy boolean verification result.\n\nDeprecated: use probeURL instead.")

		Payload(func() {
			Extend(VerifyURLForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(VerifyURLResult)

		HTTP(func() {
			POST("/rpc/remoteMcp.verifyURL")
			Deprecated()
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "verifyRemoteMcpURL")
		Meta("openapi:extension:x-speakeasy-name-override", "verifyURL")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "VerifyRemoteMcpURL"}`)
	})

	Method("deleteServer", func() {
		Description("Delete a remote MCP server")

		Payload(func() {
			Attribute("id", String, "The ID of the remote MCP server to delete")
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/remoteMcp.deleteServer")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteRemoteMcpServer")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteServer")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteRemoteMcpServer"}`)
	})

	Method("listServerHeaders", func() {
		Description("List the headers configured for a remote MCP server")

		Payload(func() {
			Attribute("remote_mcp_server_id", String, "The ID of the remote MCP server", func() {
				Format(FormatUUID)
			})
			Required("remote_mcp_server_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListServerHeadersResult)

		HTTP(func() {
			GET("/rpc/remoteMcp.listServerHeaders")
			Param("remote_mcp_server_id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listRemoteMcpServerHeaders")
		Meta("openapi:extension:x-speakeasy-name-override", "listServerHeaders")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoteMcpServerHeaders"}`)
	})

	Method("getServerHeader", func() {
		Description("Get a remote MCP server header by ID")

		Payload(func() {
			Attribute("id", String, "The ID of the header", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServerHeader)

		HTTP(func() {
			GET("/rpc/remoteMcp.getServerHeader")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRemoteMcpServerHeader")
		Meta("openapi:extension:x-speakeasy-name-override", "getServerHeader")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GetRemoteMcpServerHeader"}`)
	})

	Method("createServerHeader", func() {
		Description("Create a header on a remote MCP server")

		Payload(func() {
			Extend(CreateServerHeaderForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServerHeader)

		HTTP(func() {
			POST("/rpc/remoteMcp.createServerHeader")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createRemoteMcpServerHeader")
		Meta("openapi:extension:x-speakeasy-name-override", "createServerHeader")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateRemoteMcpServerHeader"}`)
	})

	Method("updateServerHeader", func() {
		Description("Update a remote MCP server header")

		Payload(func() {
			Extend(UpdateServerHeaderForm)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteMcpServerHeader)

		HTTP(func() {
			POST("/rpc/remoteMcp.updateServerHeader")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateRemoteMcpServerHeader")
		Meta("openapi:extension:x-speakeasy-name-override", "updateServerHeader")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateRemoteMcpServerHeader"}`)
	})

	Method("deleteServerHeader", func() {
		Description("Delete a remote MCP server header")

		Payload(func() {
			Attribute("id", String, "The ID of the header to delete", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/remoteMcp.deleteServerHeader")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteRemoteMcpServerHeader")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteServerHeader")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteRemoteMcpServerHeader"}`)
	})
})

var CreateServerForm = Type("CreateServerForm", func() {
	Description("Form for creating a new remote MCP server")

	Attribute("name", String, "Optional human-readable name for the remote MCP server. Empty values are stored as null.")
	Attribute("url", String, "The URL of the remote MCP server", func() {
		Format(FormatURI)
	})
	Attribute("transport_type", String, "The transport type for the remote MCP server (e.g. streamable-http)")
	Attribute("user_session_issuer_id", String, "For createServerAndMcpServer, the ID of an existing project- or organization-owned MCP sign-in to attach to the linked MCP server. Omit to sign in through the organization's MCP sign-in. This is its one organization-owned MCP sign-in, and the request is refused when it has none or several. The source-only createServer method rejects this field.", func() {
		Format(FormatUUID)
	})
	Attribute("creator_connects", Boolean, "For createServerAndMcpServer, also give the signed-in user creating the server Connect on the linked MCP server. Creating a server gives its creator Manage only, never Connect. Ignored for API keys. The source-only createServer method rejects this field.")
	Attribute("registry_specifier", String, "The catalogue entry the server is installed from, such as com.example/mcp. Send together with registry_version. Recorded only when it names a version in Speakeasy's catalogue; entries from other registries are accepted and not recorded.")
	Attribute("registry_version", String, "The version of the catalogue entry the server is installed from, such as 1.0.0. Send together with registry_specifier.")

	Required("url", "transport_type")
})

var UpdateServerForm = Type("UpdateServerForm", func() {
	Description("Form for updating a remote MCP server")

	Attribute("id", String, "The ID of the remote MCP server to update")
	Attribute("name", String, "Optional human-readable name. Pass an empty string to clear the existing name.")
	Attribute("url", String, "The URL of the remote MCP server", func() {
		Format(FormatURI)
	})
	Attribute("transport_type", String, "The transport type for the remote MCP server")

	Required("id")
})

var CreateServerHeaderForm = Type("CreateServerHeaderForm", func() {
	Description("Form for creating a header on a remote MCP server. Exactly one of value or value_from_request_header must be provided.")

	Attribute("remote_mcp_server_id", String, "The ID of the remote MCP server to add the header to", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The header name")
	Attribute("description", String, "Description of the header")
	Attribute("is_required", Boolean, "Whether the header is required. Defaults to false.")
	Attribute("is_secret", Boolean, "Whether the header value is a secret. Defaults to false. Incompatible with value_from_request_header.")
	Attribute("value", String, "Static header value (mutually exclusive with value_from_request_header)")
	Attribute("value_from_request_header", String, "Name of the inbound request header to pass through (mutually exclusive with value)")

	Required("remote_mcp_server_id", "name")
})

var UpdateServerHeaderForm = Type("UpdateServerHeaderForm", func() {
	Description("Form for updating a remote MCP server header. Replaces every mutable field, so omitted optional fields are reset to their defaults. The one exception is value: omitting it for a header that is already secret preserves the stored value rather than clearing it.")

	Attribute("id", String, "The ID of the header to update", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The header name")
	Attribute("description", String, "Description of the header")
	Attribute("is_required", Boolean, "Whether the header is required. Defaults to false.")
	Attribute("is_secret", Boolean, "Whether the header value is a secret. Defaults to false. Incompatible with value_from_request_header.")
	Attribute("value", String, "Static header value (mutually exclusive with value_from_request_header). Omit on an existing secret header to preserve its stored value.")
	Attribute("value_from_request_header", String, "Name of the inbound request header to pass through (mutually exclusive with value)")

	Required("id", "name")
})

var ProtectedResourceMetadata = Type("ProtectedResourceMetadata", func() {
	Description("RFC 9728 OAuth Protected Resource Metadata advertised by a remote MCP server. Only fields the dashboard renders are typed; the RFC allows additional members.")

	Attribute("resource", String, "The resource server's identifier.")
	Attribute("authorization_servers", ArrayOf(String), "Authorization servers that can issue access tokens for this resource.")
	Attribute("scopes_supported", ArrayOf(String), "Scopes advertised by the resource server.")
	Attribute("bearer_methods_supported", ArrayOf(String), "Bearer token presentation methods accepted by the resource server.")
	Attribute("resource_documentation", String, "URL of human-readable documentation for the resource server.")
	Attribute("resource_name", String, "Human-readable display name of the resource server.")
	Attribute("resource_policy_uri", String, "URL of the resource server's data-usage policy.")
	Attribute("resource_tos_uri", String, "URL of the resource server's terms of service.")
})

var ProtectedResourceMetadataUnavailable = Type("ProtectedResourceMetadataUnavailable", func() {
	Description("Reason an RFC 9728 protected resource metadata probe was unavailable. Surfaced when available is false.")

	Attribute("code", String, "Machine-readable failure code (e.g. not_found, http_error, transport_error, timeout, malformed, host_blocked, invalid_url). Intentionally a free-form string so adding new failure modes is not a breaking SDK change.")
	Attribute("message", String, "Human-readable summary of the unavailability reason, composed by the backend. Dashboards should render verbatim.")

	Required("code", "message")
})

var ProtectedResourceMetadataDiscovery = Type("ProtectedResourceMetadataDiscovery", func() {
	Description("Outcome of an RFC 9728 protected resource metadata probe against a remote MCP server. available=true exposes the parsed metadata; available=false exposes a typed unavailability reason. Always returned with HTTP 200 — probe failures (including 404 from the MCP server) are not errors at this layer because non-OAuth resource servers are an expected, normal outcome.")

	Attribute("available", Boolean, "True when the MCP server advertised an RFC 9728 document. False for any unavailability reason — see the unavailable field for the cause.")
	Attribute("metadata", ProtectedResourceMetadata, "Parsed RFC 9728 document. Present when available is true.")
	Attribute("unavailable", ProtectedResourceMetadataUnavailable, "Reason the probe was unavailable. Present when available is false.")
	Attribute("discovery_warnings", ArrayOf(String), "Informational deviations from RFC 9728 detected on a successful probe (e.g. missing resource field, mismatched resource value). Empty when available is false.")

	Required("available", "discovery_warnings")
})

var ProbeURLForm = Type("ProbeURLForm", func() {
	Description("Form for probing a remote MCP server URL")

	Attribute("url", String, "The URL of the remote MCP server to probe", func() {
		Format(FormatURI)
	})

	Required("url")
})

var VerifyURLForm = Type("VerifyURLForm", func() {
	Description("Legacy form for probing a remote MCP server URL")

	Attribute("url", String, "The URL of the remote MCP server to probe", func() {
		Format(FormatURI)
	})
	Attribute("transport_type", String, "The transport type for the remote MCP server (e.g. streamable-http)")

	Required("url", "transport_type")
})

var ProbeURLResult = Type("ProbeURLResult", func() {
	Description("Structured outcome of probing a remote MCP server URL. Variant-specific fields are populated only when applicable.")

	Attribute("outcome", String, "Probe outcome.", func() {
		Enum("mcp_available", "authentication_required", "invalid_mcp_response", "unreachable")
	})
	Attribute("protected_resource_metadata_url", String, "Absolute HTTP(S) protected resource metadata URL advertised by a WWW-Authenticate challenge. Present only when authentication is required and the advertised URL is valid.", func() {
		Format(FormatURI)
	})
	Attribute("http_status", Int, "HTTP status returned by the remote server. Required for invalid_mcp_response and present for HTTP-based unreachable outcomes.")
	Attribute("reason", String, "Stable machine-readable reason code. Present only when outcome is unreachable; currently timeout, rate_limited, server_error, dns_error, tls_error, guardian_rejected, or transport_error.")
	Attribute("server_name", String, "The name the server reports for itself in the MCP handshake: its title, or its name when it has no title. Present only when outcome is mcp_available and the server reports one.")
	Attribute("sign_in_setup", String, "How Speakeasy can register as a client with the server's Authorization Server. Present only when authentication is required and the challenge advertised protected resource metadata: dcr (dynamic client registration), cimd (client ID metadata document), manual (a client must be registered by hand), or unknown (the provider's metadata could not be read).", func() {
		Enum("dcr", "cimd", "manual", "unknown")
	})

	Required("outcome")
})

var VerifyURLResult = Type("VerifyURLResult", func() {
	Description("Legacy outcome of a remote MCP server URL verification")

	Attribute("verified", Boolean, "Whether the URL responded in a way consistent with a remote MCP server")
	Attribute("http_status", Int, "HTTP status code returned by the URL, if any")
	Attribute("message", String, "Human-readable summary of the verification outcome")

	Required("verified", "message")
})

var RemoteMcpServer = Type("RemoteMcpServer", func() {
	Meta("struct:pkg:path", "types")

	Description("A remote MCP server configuration")

	Attribute("id", String, "The ID of the remote MCP server", func() {
		Format(FormatUUID)
	})
	Attribute("project_id", String, "The project ID this remote MCP server belongs to", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "Optional human-readable name for the remote MCP server")
	Attribute("slug", String, "URL-friendly slug derived from the URL and ID.")
	Attribute("url", String, "The URL of the remote MCP server", func() {
		Format(FormatURI)
	})
	Attribute("transport_type", String, "The transport type for the remote MCP server")
	Attribute("created_at", String, func() {
		Description("When the remote MCP server was created")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("When the remote MCP server was last updated")
		Format(FormatDateTime)
	})
	Attribute("catalogue_entry", String, "The Speakeasy catalogue entry the server was installed from, such as com.example/mcp. Absent when none is recorded, or when the server's URL and transport are no longer one of the recorded version's remotes. Unlike the URL, it stays the same when the server is upgraded to a version with a new URL.")
	Attribute("catalogue_version", String, "The version of the Speakeasy catalogue entry the server was installed from or last upgraded to. Absent when none is recorded.")
	Attribute("upgrade", RemoteMcpServerUpgrade, "Present when the catalogue entry the server came from has a newer default version.")

	Required("id", "project_id", "url", "transport_type", "created_at", "updated_at")
})

var RemoteMcpServerUpgrade = Type("RemoteMcpServerUpgrade", func() {
	Meta("struct:pkg:path", "types")

	Description("A newer default version of the catalogue entry a remote MCP server was installed from")

	Attribute("version", String, "The entry's default version")
	Attribute("url", String, "The URL the server would use after the upgrade. Absent when the upgrade can't be done in place.")
	Attribute("self_serve", Boolean, "Whether the server can be upgraded in place with upgradeServer. When false, reinstall the server from the catalogue.")
	Attribute("reason", String, "Why the upgrade can't be done in place, such as a change to how the server signs in. Present only when self_serve is false.")
	Attribute("reconnect_required", Boolean, "Whether the upgrade changes the server's stored URL, so users who signed in through the old URL may need to sign in again.")

	Required("version", "self_serve", "reconnect_required")
})

var RemoteMcpServerHeader = Type("RemoteMcpServerHeader", func() {
	Meta("struct:pkg:path", "types")

	Description("A header configured for a remote MCP server")

	Attribute("id", String, "The ID of the header", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The header name")
	Attribute("description", String, "Description of the header")
	Attribute("is_required", Boolean, "Whether the header is required")
	Attribute("is_secret", Boolean, "Whether the header value is a secret")
	Attribute("value", String, "The header value (redacted if secret)")
	Attribute("value_from_request_header", String, "Name of the inbound request header to pass through")
	Attribute("created_at", String, func() {
		Description("When the header was created")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("When the header was last updated")
		Format(FormatDateTime)
	})

	Required("id", "name", "is_required", "is_secret", "created_at", "updated_at")
})

var CreateServerAndMcpServerResult = Type("CreateServerAndMcpServerResult", func() {
	Description("The atomically created remote MCP source and its linked disabled MCP server.")

	Attribute("remote_mcp_server", RemoteMcpServer)
	Attribute("mcp_server", mcpservers.McpServer)

	Required("remote_mcp_server", "mcp_server")
})

var ListServersResult = Type("ListServersResult", func() {
	Description("Result type for listing remote MCP servers")

	Attribute("remote_mcp_servers", ArrayOf(RemoteMcpServer))
	Required("remote_mcp_servers")
})

var ListServerHeadersResult = Type("ListServerHeadersResult", func() {
	Description("Result type for listing the headers of a remote MCP server")

	Attribute("headers", ArrayOf(RemoteMcpServerHeader))
	Required("headers")
})

var RemoteMcpServerClientScopes = Type("RemoteMcpServerClientScopes", func() {
	Description("What a login through one client bound to the MCP server would request now, resolved from cached state.")

	Attribute("client_id", String, "The Client's ID.", func() {
		Format(FormatUUID)
	})
	Attribute("issuer_name", String, "The configured name of the client's authorization server; absent when it has none.")
	Attribute("issuer_url", String, "The issuer URL of the client's authorization server.")
	Attribute("scope_source", String, "The precedence step that decided the request.", func() {
		Enum("resource_pin", "client_scope", "challenge_scope", "live_resource", "cached_resource", "issuer_override", "issuer_omitted", "issuer_catalogue", "none")
	})
	Attribute("requested_scopes", ArrayOf(String), "The scope parameter the login would send; empty sends none.")
	Attribute("unadvertised_pinned_scopes", ArrayOf(String), "Pinned scopes the resource does not advertise; sent regardless. Empty when the pin does not decide or the resource's list is unknown.")
	Attribute("pin_would_decide", Boolean, "Whether a pin, if set, decides this client's request: discovery is on, the client owns the resource, and neither its own scope nor a challenge outranks the pin.")

	Required("client_id", "scope_source", "requested_scopes", "unadvertised_pinned_scopes", "pin_would_decide")
})

var RemoteMcpServerScopes = Type("RemoteMcpServerScopes", func() {
	Description("Scope state of the protected resource a remote-backed MCP server's logins are for.")

	Attribute("resource_url", String, "The protected resource: the URL of the resource behind the server.", func() {
		Format(FormatURI)
	})
	Attribute("pinned_scopes", ArrayOf(String), "The operator's scope pin on the protected resource, shared by servers with the same remote URL; empty when unset.")
	Attribute("advertised_scopes_known", Boolean, "Whether a read of the resource's metadata within the last good window captured an advertised list.")
	Attribute("advertised_scopes", ArrayOf(String), "The resource's advertised scopes_supported from that read. Absent when unknown or empty; see advertised_scopes_known.")
	Attribute("challenge_scopes", ArrayOf(String), "The scope parameter of the resource's last WWW-Authenticate challenge; empty when none was seen.")
	Attribute("discovery_enabled", Boolean, "Whether the organization's logins consult the protected resource (challenge scopes, pin, advertised list). Off, the pin is stored but not applied.")
	Attribute("clients", ArrayOf(RemoteMcpServerClientScopes), "One entry per client bound to the server's MCP sign-in.")
	Attribute("shared_server_count", Int, "How many other live MCP servers in the project share this remote URL, and so this pin.")
	Attribute("can_pin", Boolean, "Whether the caller may change the pin: write access to this server and every server in the project with the same remote URL.")

	Required("resource_url", "pinned_scopes", "advertised_scopes_known", "challenge_scopes", "discovery_enabled", "clients", "shared_server_count", "can_pin")
})
