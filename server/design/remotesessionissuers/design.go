package remotesessionissuers

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

var _ = Service("remoteSessionIssuers", func() {
	Description("Manage remote_session_issuer records — Authorization Server records that Speakeasy talks to as an OAuth client.")
	Security(security.Session, security.ProjectSlug)
	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()

	Method("fetchRemoteSessionIssuerMetadata", func() {
		Description("Hit an Authorization Server's RFC 8414 .well-known/oauth-authorization-server document and return a draft suitable for createRemoteSessionIssuer. Keyed by issuer URL; no record need exist and nothing is persisted. Use refreshMetadata to re-discover and persist against an existing issuer.")

		Payload(func() {
			Attribute("issuer", String, "Issuer URL to fetch metadata for (e.g. https://login.linear.com).")
			Attribute("static_headers", MapOf(String, String), "Static secret headers sent only to the issuer's HTTPS origin during discovery. They are not saved.")
			Required("issuer")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteSessionIssuerDraft)

		HTTP(func() {
			POST("/rpc/remoteSessionIssuers.fetchMetadata")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "fetchRemoteSessionIssuerMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "fetchMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "FetchRemoteSessionIssuerMetadata"}`)
	})

	Method("refreshRemoteSessionIssuerMetadata", func() {
		Description("Re-fetch an existing remote_session_issuer's RFC 8414 metadata document and persist the discovered values. Keyed by issuer id. Only RFC 8414-derived columns are written — endpoints, the *_supported arrays, client_id_metadata_document_supported, and the documentation URLs. Speakeasy behavior and display fields (oidc, passthrough, name, slug, logo, client setup documentation) are left alone. Requires project:write.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteSessionIssuerRefresh)

		HTTP(func() {
			POST("/rpc/remoteSessionIssuers.refreshMetadata")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "refreshRemoteSessionIssuerMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "refreshMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RefreshRemoteSessionIssuerMetadata"}`)
	})

	Method("createRemoteSessionIssuer", func() {
		Description("Create a new remote_session_issuer.")

		Payload(func() {
			Extend(CreateRemoteSessionIssuerForm)
			Attribute("static_headers", MapOf(String, String), "Static secret headers sent only to this Authorization Server's HTTPS origin. Values are encrypted and never returned.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			POST("/rpc/remoteSessionIssuers.create")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateRemoteSessionIssuer"}`)
	})

	Method("updateRemoteSessionIssuer", func() {
		Description("Update fields on an existing remote_session_issuer.")

		Payload(func() {
			Extend(UpdateRemoteSessionIssuerForm)
			Attribute("static_headers", MapOf(String, String), "Replace all static secret headers sent to this Authorization Server's HTTPS origin. An empty value keeps the one saved under that name while the issuer URL is unchanged. Send an empty object to clear them. Omit to keep the existing headers.", func() {
				// An explicit empty map clears the headers; only a nil map omits the patch.
				Meta("struct:tag:json", "static_headers,omitzero")
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			POST("/rpc/remoteSessionIssuers.update")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateRemoteSessionIssuer"}`)
	})

	Method("listRemoteSessionIssuers", func() {
		Description("List the remote_session_issuers the caller's project can use: its own, plus those inherited from its organization and from the platform catalog. Newest first; the search, upstream_host and tier filters narrow the listing without changing its order or cursor.")

		Payload(func() {
			Attribute("cursor", String, "Pagination cursor.")
			Attribute("limit", Int, "Page size (default 50, max 100).")
			Attribute("search", String, "Only issuers whose name, slug or issuer URL contains this text, ignoring case.", func() {
				MaxLength(256)
			})
			Attribute("upstream_host", String, "Only issuers that could sign users in to a service at this host (e.g. mcp.linear.app): those whose issuer URL host equals it or is one of its parent domains (linear.app). Host only, optionally with a port; no scheme or path.", func() {
				MaxLength(260)
			})
			Attribute("tier", String, "Only issuers from one tier: the project's own (project), inherited from its organization (organization), or from the platform catalog (platform). Omitted lists all three.", func() {
				Enum("project", "organization", "platform")
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListRemoteSessionIssuersResult)

		HTTP(func() {
			GET("/rpc/remoteSessionIssuers.list")
			Param("cursor")
			Param("limit")
			Param("search")
			Param("upstream_host")
			Param("tier")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listRemoteSessionIssuers")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoteSessionIssuers"}`)
	})

	Method("getRemoteSessionIssuer", func() {
		Description("Get a remote_session_issuer by id, by slug, or by an Authorization Server's issuer URL. Provide exactly one.\n\nLooking up by issuer is how an automatic setup flow decides whether an Authorization Server is already set up before creating one: a 404 means nothing describes that URL yet, so create it. Unlike id and slug, which address at most one record, several issuers may legitimately describe the same URL — a project may keep its own alongside one inherited from its organization or from the platform catalog. This returns the one this project would use, preferring project over organization over platform and, within a tier, the oldest.\n\nThe issuer URL is canonicalized before matching: scheme and host are lowercased, the scheme's default port is dropped, and trailing slashes are stripped. http and https are deliberately NOT equated, path case is significant, and a URL carrying a query or fragment is rejected (RFC 8414 forbids both on issuer identifiers). Canonicalization applies to the supplied URL only, never to stored values, so an issuer recorded with an unusual spelling may not be found and a duplicate is created instead, which is the safe direction to fail.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Attribute("slug", String, "The remote_session_issuer slug.")
			Attribute("issuer", String, "The Authorization Server's issuer URL (e.g. https://login.linear.app). Returns the issuer this project would use for that URL, or 404 when none describes it.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			GET("/rpc/remoteSessionIssuers.get")
			Param("id")
			Param("slug")
			Param("issuer")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoteSessionIssuer"}`)
	})

	Method("getRemoteSessionIssuerDuplicatePreflight", func() {
		Description("Report the existing remote_session_issuers that already describe an Authorization Server's issuer URL, so a create or edit form can warn before it duplicates one. Covers this project's own issuers plus those inherited from the organization and the platform catalog.\n\nAdvisory only. Duplicating an issuer URL is legitimate — a project may want its own record so it can attach different documentation, branding or scopes — so nothing here blocks a write, and no lock is taken. A create that races another create still produces two records, which is a supported state.\n\nMatching uses the same canonicalization as getRemoteSessionIssuer. A URL that cannot be parsed as an issuer identifier returns no matches rather than an error, because a partially typed URL is the normal state of a form field.")

		Payload(func() {
			// Not Required: Goa cannot tell an absent query parameter from an
			// empty one, so requiring it would turn a blank form field into a
			// 400 at the transport decoder, contradicting the empty-match
			// contract below before the handler ever runs.
			Attribute("issuer", String, "The Authorization Server's issuer URL being entered (e.g. https://login.linear.app). Empty or unparseable returns no matches.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RemoteSessionIssuerDuplicatePreflight)

		HTTP(func() {
			GET("/rpc/remoteSessionIssuers.getDuplicatePreflight")
			Param("issuer")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getRemoteSessionIssuerDuplicatePreflight")
		Meta("openapi:extension:x-speakeasy-name-override", "getDuplicatePreflight")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoteSessionIssuerDuplicatePreflight"}`)
	})

	Method("deleteRemoteSessionIssuer", func() {
		Description("Soft-delete a remote_session_issuer. Blocked if any remote_session_clients still reference it.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			DELETE("/rpc/remoteSessionIssuers.delete")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteRemoteSessionIssuer"}`)
	})
})

// organizationRemoteSessionIssuers manages organization-level (cross-project)
// remote_session_issuers — rows with a NULL project_id scoped to an
// organization. These are administered by org admins and inherited by every
// project in the org. Security is organization-scoped (no ProjectSlug); RBAC
// gates writes on org:admin and reads on org:read.
var _ = Service("organizationRemoteSessionIssuers", func() {
	Description("Manage organization-level remote_session_issuer records — cross-project Authorization Server records inherited by every project in the organization.")
	Security(security.Session)
	Security(security.ByKey, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()

	// --- Organization administrator surface (AIS-119) ---
	// These methods power the org-admin "Authorization Servers" UI. Reads
	// require org:read, writes require org:admin. Unlike the methods above they
	// span both organizational (project_id NULL) and project-specific issuers in
	// the caller's organization, scoped exclusively by organization_id.

	Method("createIssuer", func() {
		Description("Create a remote_session_issuer in the caller's organization. With no project_id the issuer is organization-level (project_id NULL, inherited by every project); with a project_id (which must belong to the organization) it is project-specific. Requires org:admin.")

		Payload(func() {
			Extend(CreateRemoteSessionIssuerForm)
			Attribute("static_headers", MapOf(String, String), "Static secret headers sent only to this Authorization Server's HTTPS origin. Values are encrypted and never returned.")
			Attribute("project_id", String, "Owning project id; the project must belong to the caller's organization. Omit to create an organization-level issuer.", func() {
				Format(FormatUUID)
			})
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.create")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createOrganizationRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateOrganizationRemoteSessionIssuer"}`)
	})

	Method("listIssuers", func() {
		Description("List all remote_session_issuers in the caller's organization — organizational (project_id NULL) and project-specific — each with its associated client count and, for project-specific issuers, the owning project name. Requires org:read.")

		Payload(func() {
			Attribute("cursor", String, "Pagination cursor.")
			Attribute("limit", Int, "Page size (default 50, max 100).")
			Attribute("tier", String, "Only issuers from one tier: organizational (organization), project-specific (project), or from the platform catalog (platform). Omitted lists all three.", func() {
				Enum("organization", "project", "platform")
			})
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(ListOrganizationRemoteSessionIssuersResult)

		HTTP(func() {
			GET("/rpc/organizationRemoteSessionIssuers.list")
			Param("cursor")
			Param("limit")
			Param("tier")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listOrganizationRemoteSessionIssuers")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationRemoteSessionIssuers"}`)
	})

	Method("getIssuer", func() {
		Description("Get any remote_session_issuer (organizational or project-specific) in the caller's organization by id. Requires org:read.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			GET("/rpc/organizationRemoteSessionIssuers.get")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOrganizationRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationRemoteSessionIssuer"}`)
	})

	Method("getIssuerDeletePreflight", func() {
		Description("Authoritative impact summary for deleting a remote_session_issuer: associated client count and affected MCP server names. Requires org:read.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(OrganizationIssuerDeletePreflight)

		HTTP(func() {
			GET("/rpc/organizationRemoteSessionIssuers.getDeletePreflight")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOrganizationRemoteSessionIssuerDeletePreflight")
		Meta("openapi:extension:x-speakeasy-name-override", "getDeletePreflight")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationRemoteSessionIssuerDeletePreflight"}`)
	})

	Method("getIssuerDuplicatePreflight", func() {
		Description("Report the existing remote_session_issuers that already describe an Authorization Server's issuer URL, so a create or edit form can warn before it duplicates one. Requires org:read.\n\nCovers every issuer in the caller's organization — organization-level and project-specific alike — plus the platform catalog. The project-specific rows are the point: an organization administrator about to add an organization-level issuer most needs to know that several of their projects already configured the same URL separately, because those are exactly the records migrateIssuer can consolidate. The answer does not depend on whether the issuer being created is organization-level or project-scoped; an org administrator holds org:read either way.\n\nAdvisory only. Duplicating an issuer URL is legitimate, so nothing here blocks a write and no lock is taken. Matching uses the same canonicalization as getRemoteSessionIssuer, and a URL that cannot be parsed as an issuer identifier returns no matches rather than an error.")

		Payload(func() {
			// Not Required: Goa cannot tell an absent query parameter from an
			// empty one, so requiring it would turn a blank form field into a
			// 400 at the transport decoder, contradicting the empty-match
			// contract below before the handler ever runs.
			Attribute("issuer", String, "The Authorization Server's issuer URL being entered (e.g. https://login.linear.app). Empty or unparseable returns no matches.")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuerDuplicatePreflight)

		HTTP(func() {
			GET("/rpc/organizationRemoteSessionIssuers.getDuplicatePreflight")
			Param("issuer")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOrganizationRemoteSessionIssuerDuplicatePreflight")
		Meta("openapi:extension:x-speakeasy-name-override", "getDuplicatePreflight")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationRemoteSessionIssuerDuplicatePreflight"}`)
	})

	Method("updateIssuer", func() {
		Description("Update any remote_session_issuer (organizational or project-specific) in the caller's organization. Requires org:admin.")

		Payload(func() {
			Extend(UpdateRemoteSessionIssuerForm)
			Attribute("static_headers", MapOf(String, String), "Replace all static secret headers sent to this Authorization Server's HTTPS origin. An empty value keeps the one saved under that name while the issuer URL is unchanged. Send an empty object to clear them. Omit to keep the existing headers.", func() {
				// An explicit empty map clears the headers; only a nil map omits the patch.
				Meta("struct:tag:json", "static_headers,omitzero")
			})
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.update")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateOrganizationRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateOrganizationRemoteSessionIssuer"}`)
	})

	Method("deleteIssuer", func() {
		Description("Soft-delete any remote_session_issuer (organizational or project-specific) in the caller's organization. Blocked when any remote_session_clients still reference it. Requires org:admin.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		HTTP(func() {
			DELETE("/rpc/organizationRemoteSessionIssuers.delete")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "deleteOrganizationRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DeleteOrganizationRemoteSessionIssuer"}`)
	})

	Method("moveIssuer", func() {
		Description("Re-scope a remote_session_issuer in the caller's organization: provide a project_id (which must belong to the organization) to make it project-specific, or omit it to make it organization-level (project_id NULL, inherited by every project). Requires org:admin.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Attribute("project_id", String, "Target owning project id; the project must belong to the caller's organization. Omit to make the issuer organization-level.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuer)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.move")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "moveOrganizationRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "move")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "MoveOrganizationRemoteSessionIssuer"}`)
	})

	Method("getIssuerMigratePreflight", func() {
		Description("Authoritative impact summary for migrating a remote_session_issuer's clients onto another issuer: the clients that would move, the affected MCP servers, and every blocker (endpoint mismatches, conflicting MCP-server bindings). Requires org:read.")

		Payload(func() {
			Attribute("source_id", String, "The remote_session_issuer to migrate away from.", func() {
				Format(FormatUUID)
			})
			Attribute("target_id", String, "The remote_session_issuer to migrate onto.", func() {
				Format(FormatUUID)
			})
			Required("source_id", "target_id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(OrganizationIssuerMigratePreflight)

		HTTP(func() {
			GET("/rpc/organizationRemoteSessionIssuers.getMigratePreflight")
			Param("source_id")
			Param("target_id")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOrganizationRemoteSessionIssuerMigratePreflight")
		Meta("openapi:extension:x-speakeasy-name-override", "getMigratePreflight")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationRemoteSessionIssuerMigratePreflight"}`)
	})

	Method("migrateIssuer", func() {
		Description("Consolidate two remote_session_issuers that point at the same Authorization Server: re-point every client from the source issuer onto the target issuer, then soft-delete the source. Existing connections are preserved, so no user re-authenticates. Both issuers must belong to the caller's organization and agree on issuer, token_endpoint, and authorization_endpoint. The issuer identifier is compared canonically, so two spellings differing only by a trailing slash or an explicit default port count as the same Authorization Server; the two endpoints are compared literally. The target may not be narrower in scope than the source: a project-specific issuer may migrate onto an issuer in the same project or onto an organization-level issuer, and an organization-level issuer may migrate onto another organization-level issuer. Requires org:admin.")

		Payload(func() {
			Attribute("source_id", String, "The remote_session_issuer to migrate away from; soft-deleted on success.", func() {
				Format(FormatUUID)
			})
			Attribute("target_id", String, "The remote_session_issuer to migrate onto; survives and adopts the source's clients.", func() {
				Format(FormatUUID)
			})
			Required("source_id", "target_id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(MigrateOrganizationRemoteSessionIssuerResult)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.migrate")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "migrateOrganizationRemoteSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "migrate")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "MigrateOrganizationRemoteSessionIssuer"}`)
	})

	Method("setEMAProviders", func() {
		Description("Replace the EMA providers the vendor authorization server this issuer names accepts, the providers that may issue ID-JAGs for it. They are stored as an ordered list, but each endpoint can use only the provider its sign-in goes through: the sign-in's trusted external issuer, or the organization's Speakeasy issuer for a sign-in that trusts none. So the list acts as the set of accepted providers, and its order does not change who vouches; a list that leaves out an endpoint's provider leaves that endpoint with nobody to vouch. An empty list restores the derived default, which accepts every provider: an endpoint whose sign-in trusts an external issuer uses that issuer alone, and one that trusts none uses the organization's Speakeasy issuer when it has one. The list applies organization-wide to every issuer with the same canonical issuer URL. With expected_providers, the write happens only while the saved list still matches it. Requires org:admin and the ema-providers rollout; restoring the default only needs org:admin. Not available from support or impersonated sessions.")

		Security(security.Session)

		Payload(func() {
			Attribute("remote_session_issuer_id", String, "Any remote_session_issuer in the caller's organization that names the vendor authorization server.", func() {
				Format(FormatUUID)
			})
			// The handler enforces the 10-provider limit; Goa's length error
			// would print the decoded entries as Go pointers.
			Attribute("providers", ArrayOf(shared.EMAProviderInput), "The accepted providers, at most 10; each at most once. Stored in the given order, though each endpoint uses only the one its sign-in goes through. An empty list restores the derived default.")
			Attribute("expected_providers", ArrayOf(shared.EMAProviderInput), "The saved list the caller started from, in its stored order, empty for the default. When given and the saved list no longer matches it, nothing is written and the request fails with conflict, so a stale editor never overwrites another administrator's change. Send the list you last read when updating; on conflict, re-read and reconcile the list before retrying. Omit only to replace the list unconditionally.")
			Required("remote_session_issuer_id", "providers")
			security.SessionPayload()
		})

		Result(shared.EMAProviderOrder)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.setEMAProviders")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "setOrganizationRemoteSessionIssuerEMAProviders")
		Meta("openapi:extension:x-speakeasy-name-override", "setEMAProviders")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SetOrganizationRemoteSessionIssuerEMAProviders"}`)
	})

	Method("listEMAServices", func() {
		Description("List every service identity chaining reaches in the caller's organization: each vendor authorization server that any identity chaining binding or saved EMA provider order names, with the organization-wide provider order, when the vendor last accepted an assertion from each provider across every binding, and the MCP servers that chain through it: counts include every server, the list only those the caller has mcp:read on. Requires org:read.")

		Security(security.Session)

		Payload(func() {
			security.SessionPayload()
		})

		Result(ListEMAServicesResult)

		HTTP(func() {
			GET("/rpc/organizationRemoteSessionIssuers.listEMAServices")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listOrganizationRemoteSessionIssuerEMAServices")
		Meta("openapi:extension:x-speakeasy-name-override", "listEMAServices")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationRemoteSessionIssuerEMAServices"}`)
	})

	Method("fetchIssuerMetadata", func() {
		Description("Hit an Authorization Server's RFC 8414 .well-known/oauth-authorization-server document and return a draft suitable for organizationRemoteSessionIssuers.create. Keyed by issuer URL; no record need exist and nothing is persisted. The organization-scoped counterpart of remoteSessionIssuers.fetchMetadata, so creating an organization-level issuer no longer has to borrow an unrelated project's scope. Requires org:admin.")

		Payload(func() {
			Attribute("issuer", String, "Issuer URL to fetch metadata for (e.g. https://login.linear.com).")
			Attribute("static_headers", MapOf(String, String), "Static secret headers sent only to the issuer's HTTPS origin during discovery. They are not saved.")
			Required("issuer")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuerDraft)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.fetchMetadata")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "fetchOrganizationRemoteSessionIssuerMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "fetchMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "FetchOrganizationRemoteSessionIssuerMetadata"}`)
	})

	Method("refreshIssuerMetadata", func() {
		Description("Re-fetch an existing remote_session_issuer's RFC 8414 metadata document and persist the discovered values. Keyed by issuer id; serves both organizational and project-specific issuers in the caller's organization. Only RFC 8414-derived columns are written — endpoints, the *_supported arrays, client_id_metadata_document_supported, and the documentation URLs. Speakeasy behavior and display fields (oidc, passthrough, name, slug, logo, client setup documentation) are left alone. Requires org:admin.")

		Payload(func() {
			Attribute("id", String, "The remote_session_issuer id.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
		})

		Result(RemoteSessionIssuerRefresh)

		HTTP(func() {
			POST("/rpc/organizationRemoteSessionIssuers.refreshMetadata")
			security.SessionHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "refreshOrganizationRemoteSessionIssuerMetadata")
		Meta("openapi:extension:x-speakeasy-name-override", "refreshMetadata")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RefreshOrganizationRemoteSessionIssuerMetadata"}`)
	})
})

var CreateRemoteSessionIssuerForm = Type("CreateRemoteSessionIssuerForm", func() {
	Description("Form for creating a remote_session_issuer.")

	Attribute("slug", String, "Project-unique slug.")
	Attribute("issuer", String, "Issuer URL; matches the iss claim.")
	Attribute("name", String, "Optional display name. Stored NULL when empty; clients fall back to the issuer URL/slug.")
	Attribute("logo_asset_id", String, "Optional logo asset id.", func() {
		Format(FormatUUID)
	})
	Attribute("client_setup_documentation_url", String, "URL of OAuth client setup documentation shown when creating clients. Manually set, not RFC 8414; rejected unless an absolute http(s) URL.")
	Attribute("authorization_endpoint", String, "The Authorization Server's authorization endpoint.")
	Attribute("token_endpoint", String, "The Authorization Server's token endpoint.")
	Attribute("revocation_endpoint", String, "The Authorization Server's RFC 7009 revocation endpoint; absent for issuers that advertise none.")
	Attribute("registration_endpoint", String, "The Authorization Server's RFC 7591 registration endpoint; absent for issuers without DCR.")
	Attribute("jwks_uri", String, "The Authorization Server's JWKS URI.")
	Attribute("service_documentation", String, "RFC 8414 service_documentation; developer documentation for the issuer. Discovered from the issuer metadata document; rejected unless an absolute http(s) URL.")
	Attribute("op_policy_uri", String, "RFC 8414 op_policy_uri; the issuer's client data-usage policy. Discovered from the issuer metadata document; rejected unless an absolute http(s) URL.")
	Attribute("op_tos_uri", String, "RFC 8414 op_tos_uri; the issuer's terms of service. Discovered from the issuer metadata document; rejected unless an absolute http(s) URL.")
	Attribute("scopes_supported", ArrayOf(String), "Scopes advertised by the issuer.")
	Attribute("grant_types_supported", ArrayOf(String), "Grant types advertised by the issuer.")
	Attribute("authorization_grant_profiles_supported", ArrayOf(String), "Advertised grant profiles; metadata evidence is not client authorization or user access.")
	Attribute("response_types_supported", ArrayOf(String), "Response types advertised by the issuer.")
	Attribute("token_endpoint_auth_methods_supported", ArrayOf(String), "Token endpoint auth methods advertised by the issuer.")
	Attribute("code_challenge_methods_supported", ArrayOf(String), "PKCE code challenge methods advertised by the issuer (RFC 8414 code_challenge_methods_supported). Omitting the field stores null (\"not captured\"), distinct from an empty array (\"the issuer advertises no methods\").")
	Attribute("oidc", Boolean, "When true, may unlock OIDC-aware behaviour. Default false.")
	Attribute("passthrough", Boolean, "When true, the MCP client registers and transacts directly with this issuer. Default false.")
	Attribute("client_id_metadata_document_supported", Boolean, "When true, the issuer accepts a Client ID Metadata Document URL as client_id (OAuth CIMD draft). Discovered from the issuer metadata document and used to pre-flight outbound CIMD. Default false.")
	Attribute("tunneled_mcp_server_id", String, "Route this issuer's OAuth endpoint calls through an MCP tunnel in the same project. Platform admins only.", func() {
		Format(FormatUUID)
	})
	Attribute("userinfo_endpoint", String, "OpenID Connect userinfo endpoint. Discovered from the issuer metadata document; rejected unless an absolute https URL, or http on loopback.")
	Attribute("introspection_endpoint", String, "RFC 7662 token introspection endpoint. Discovered from the issuer metadata document; rejected unless an absolute https URL, or http on loopback.")
	Attribute("introspection_endpoint_auth_methods_supported", ArrayOf(String), "Client authentication methods the introspection endpoint accepts. Omitting the field stores null (\"not captured\"), distinct from an empty array (\"the issuer advertises none\").")
	Attribute("id_token_signing_alg_values_supported", ArrayOf(String), "JWS algorithms the issuer signs ID tokens with. Omitting the field stores null (\"not captured\"), distinct from an empty array (\"the issuer advertises none\").")
	Attribute("claims_supported", ArrayOf(String), "Claims the issuer can return in ID tokens and from userinfo. Omitting the field stores null (\"not captured\"), distinct from an empty array (\"the issuer advertises none\").")
	Attribute("backchannel_logout_supported", Boolean, "Whether the issuer supports OpenID Connect Back-Channel Logout. Omitting the field stores null (\"not captured\").")
	Attribute("authorization_response_iss_parameter_supported", Boolean, "Whether the issuer includes the RFC 9207 iss parameter in authorization responses. Omitting the field stores null (\"not captured\").")
	Attribute("scope_override", ArrayOf(String), "Operator-pinned scope request. When set, it is sent verbatim on the authorize redirect to the Authorization Server in place of the resolved scope set. Omit or send an empty array to leave it unset.")
	Attribute("omit_scope_fallback", Boolean, "When true, a login that would otherwise request the authorization server's whole scopes_supported omits the scope parameter so the server applies its default. Omit to leave it unset: such a login requests the provider's whole scopes_supported.")
	Attribute("resource_indicator_supported", Boolean, "Whether the issuer accepts the RFC 8707 resource parameter. Omit to leave it unset: the parameter is then sent, and a login or refresh the issuer answers with invalid_target is retried once without it. Set false to never send it.")

	Required("slug", "issuer")
})

var UpdateRemoteSessionIssuerForm = Type("UpdateRemoteSessionIssuerForm", func() {
	Description("Form for updating a remote_session_issuer. All non-id fields are optional patches.")

	Attribute("id", String, "The remote_session_issuer id.", func() {
		Format(FormatUUID)
	})
	Attribute("slug", String, "Rename the slug.")
	Attribute("issuer", String, "Issuer URL; matches the iss claim.")
	Attribute("name", String, "Set or clear the display name. An empty string clears it to NULL.")
	// No FormatUUID: the empty string is the "clear to NULL" sentinel and a
	// format check would reject it before the handler runs. The handler
	// validates any non-empty value as a uuid.
	Attribute("logo_asset_id", String, "Set or clear the logo asset id. An empty string clears it to NULL; any other value must be a uuid.")
	Attribute("client_setup_documentation_url", String, "Set or clear the URL of OAuth client setup documentation shown when creating clients. An empty string clears it to NULL; any other value must be an absolute http(s) URL.")
	Attribute("authorization_endpoint", String, "The Authorization Server's authorization endpoint.")
	Attribute("token_endpoint", String, "The Authorization Server's token endpoint.")
	Attribute("revocation_endpoint", String, "The Authorization Server's RFC 7009 revocation endpoint.")
	Attribute("registration_endpoint", String, "The Authorization Server's RFC 7591 registration endpoint.")
	Attribute("jwks_uri", String, "The Authorization Server's JWKS URI.")
	Attribute("service_documentation", String, "Set or clear RFC 8414 service_documentation. An empty string clears it to NULL; any other value must be an absolute http(s) URL.")
	Attribute("op_policy_uri", String, "Set or clear RFC 8414 op_policy_uri. An empty string clears it to NULL; any other value must be an absolute http(s) URL.")
	Attribute("op_tos_uri", String, "Set or clear RFC 8414 op_tos_uri. An empty string clears it to NULL; any other value must be an absolute http(s) URL.")
	Attribute("scopes_supported", ArrayOf(String))
	Attribute("grant_types_supported", ArrayOf(String))
	Attribute("authorization_grant_profiles_supported", ArrayOf(String), "Advertised grant profiles; metadata evidence is not client authorization or user access.")
	Attribute("response_types_supported", ArrayOf(String))
	Attribute("token_endpoint_auth_methods_supported", ArrayOf(String))
	Attribute("code_challenge_methods_supported", ArrayOf(String), "PKCE code challenge methods advertised by the issuer (RFC 8414 code_challenge_methods_supported). Omitting the field leaves the stored value unchanged; an empty array records that the issuer advertises no methods.")
	Attribute("oidc", Boolean)
	Attribute("passthrough", Boolean)
	Attribute("client_id_metadata_document_supported", Boolean, "Whether the issuer accepts a Client ID Metadata Document URL as client_id (OAuth CIMD draft).")
	// No FormatUUID: the empty string is the "clear the binding" sentinel and
	// a format check would reject it before the handler runs.
	Attribute("tunneled_mcp_server_id", String, "Set or clear this issuer's MCP tunnel binding. Omission keeps the binding; an empty string clears it; any other value must be a tunneled MCP server in the same project. Platform admins only.")
	Attribute("userinfo_endpoint", String, "Set or clear the OpenID Connect userinfo endpoint. An empty string clears it to NULL; any other value must be an absolute https URL, or http on loopback.")
	Attribute("introspection_endpoint", String, "Set or clear the RFC 7662 token introspection endpoint. An empty string clears it to NULL; any other value must be an absolute https URL, or http on loopback.")
	Attribute("introspection_endpoint_auth_methods_supported", ArrayOf(String), "Client authentication methods the introspection endpoint accepts. Omitting the field leaves the stored value unchanged; an empty array records that the issuer advertises none.")
	Attribute("id_token_signing_alg_values_supported", ArrayOf(String), "JWS algorithms the issuer signs ID tokens with. Omitting the field leaves the stored value unchanged; an empty array records that the issuer advertises none.")
	Attribute("claims_supported", ArrayOf(String), "Claims the issuer can return in ID tokens and from userinfo. Omitting the field leaves the stored value unchanged; an empty array records that the issuer advertises none.")
	Attribute("backchannel_logout_supported", Boolean, "Whether the issuer supports OpenID Connect Back-Channel Logout. Omitting the field leaves the stored value unchanged.")
	Attribute("authorization_response_iss_parameter_supported", Boolean, "Whether the issuer includes the RFC 9207 iss parameter in authorization responses. Omitting the field leaves the stored value unchanged.")
	Attribute("scope_override", ArrayOf(String), "Set or clear the operator-pinned scope request. Omitting the field (or sending null) leaves the stored value unchanged; an empty array clears it.", func() {
		// No omitempty: a generated client must be able to send [] to clear.
		Meta("struct:tag:json", "scope_override")
	})
	Attribute("omit_scope_fallback", Boolean, "When true, a login that would otherwise request the authorization server's whole scopes_supported omits the scope parameter so the server applies its default. Omit or send null to keep the stored value; false restores the default.")
	Attribute("resource_indicator_supported", Boolean, "Whether the issuer accepts the RFC 8707 resource parameter. Omitting the field leaves the stored value unchanged.")

	Required("id")
})

var RemoteSessionIssuer = Type("RemoteSessionIssuer", func() {
	Meta("struct:pkg:path", "types")

	Description("A remote_session_issuer record — an Authorization Server that Speakeasy speaks OAuth to.")

	Attribute("id", String, "The remote_session_issuer id.", func() {
		Format(FormatUUID)
	})
	// No FormatUUID: organization-level issuers have no project and serialize
	// this as an empty string, which a UUID format check would reject.
	Attribute("project_id", String, "The owning project id. Empty for organization-level issuers.")
	Attribute("organization_id", String, "The owning organization id. Empty for legacy rows not yet backfilled.")
	Attribute("slug", String, "Project-unique slug.")
	Attribute("issuer", String, "Issuer URL; matches the iss claim.")
	Attribute("static_header_names", ArrayOf(String), "Names of the static headers configured for this Authorization Server. Returned on create, update and get; values are never returned.")
	Attribute("name", String, "Optional display name; null when unset.")
	Attribute("logo_asset_id", String, "Optional logo asset id; null when unset.", func() {
		Format(FormatUUID)
	})
	Attribute("client_setup_documentation_url", String, "URL of OAuth client setup documentation shown when creating clients. Manually set, not RFC 8414; null when unset.")
	Attribute("authorization_endpoint", String, "The Authorization Server's authorization endpoint.")
	Attribute("token_endpoint", String, "The Authorization Server's token endpoint.")
	Attribute("revocation_endpoint", String, "The Authorization Server's RFC 7009 revocation endpoint; null when the issuer advertises none.")
	Attribute("registration_endpoint", String, "The Authorization Server's RFC 7591 registration endpoint; null for issuers without DCR.")
	Attribute("jwks_uri", String, "The Authorization Server's JWKS URI; null when not advertised.")
	Attribute("jwks_fetched_at", String, "When Speakeasy last successfully fetched or revalidated the JWK Set. Null until the first successful refresh.", func() {
		Format(FormatDateTime)
	})
	Attribute("jwks_cache_expires_at", String, "When the persisted JWK Set becomes stale under the Authorization Server's cache policy. Null until the first successful refresh.", func() {
		Format(FormatDateTime)
	})
	Attribute("service_documentation", String, "RFC 8414 service_documentation; developer documentation for the issuer. Null when not advertised.")
	Attribute("op_policy_uri", String, "RFC 8414 op_policy_uri; the issuer's client data-usage policy. Null when not advertised.")
	Attribute("op_tos_uri", String, "RFC 8414 op_tos_uri; the issuer's terms of service. Null when not advertised.")
	Attribute("scopes_supported", ArrayOf(String))
	Attribute("grant_types_supported", ArrayOf(String))
	Attribute("authorization_grant_profiles_supported", ArrayOf(String), "Advertised grant profiles; metadata evidence is not client authorization or user access.")
	Attribute("response_types_supported", ArrayOf(String))
	Attribute("token_endpoint_auth_methods_supported", ArrayOf(String))
	Attribute("code_challenge_methods_supported", ArrayOf(String), "PKCE code challenge methods advertised by the issuer (RFC 8414 code_challenge_methods_supported). Null when neither discovery nor an operator has captured the field for this issuer yet; an empty array means the field was captured and the issuer advertises no methods.", func() {
		// Suppresses omitempty so the wire keeps null ("never captured")
		// distinct from [] ("captured; advertises nothing"). Paired with a
		// nullable:true patch in overlays/goa.yaml, like auth's trial field.
		Meta("struct:tag:json", "code_challenge_methods_supported")
	})
	Attribute("oidc", Boolean, "When true, may unlock OIDC-aware behaviour.")
	Attribute("passthrough", Boolean, "When true, the MCP client registers and transacts directly with this issuer.")
	Attribute("client_id_metadata_document_supported", Boolean, "Whether the issuer accepts a Client ID Metadata Document URL as client_id (OAuth CIMD draft).")
	Attribute("tunneled_mcp_server_id", String, "When set, calls to this issuer's OAuth endpoints ride this MCP tunnel instead of dialing directly.", func() {
		Format(FormatUUID)
	})
	Attribute("userinfo_endpoint", String, "OpenID Connect userinfo endpoint. Null when not advertised or not yet captured by discovery.")
	Attribute("introspection_endpoint", String, "RFC 7662 token introspection endpoint. Null when not advertised or not yet captured by discovery.")
	nullableCapability("introspection_endpoint_auth_methods_supported", "Client authentication methods the introspection endpoint accepts. Null until discovery captures the field; an empty array means the field was captured and the issuer advertises none.")
	nullableCapability("id_token_signing_alg_values_supported", "JWS algorithms the issuer signs ID tokens with. Null until discovery captures the field; an empty array means the field was captured and the issuer advertises none.")
	nullableCapability("claims_supported", "Claims the issuer can return in ID tokens and from userinfo. Null until discovery captures the field; an empty array means the field was captured and the issuer advertises none.")
	Attribute("backchannel_logout_supported", Boolean, "Whether the issuer supports OpenID Connect Back-Channel Logout. Null until discovery captures the field.")
	Attribute("authorization_response_iss_parameter_supported", Boolean, "Whether the issuer includes the RFC 9207 iss parameter in authorization responses. Null until discovery captures the field.")
	nullableCapability("scope_override", "Operator-pinned scope request, sent verbatim on the authorize redirect to the Authorization Server in place of the resolved scope set. Null when unset.")
	Attribute("omit_scope_fallback", Boolean, "When true, a login that would otherwise request the authorization server's whole scopes_supported omits the scope parameter so the server applies its default. Null when unset.")
	Attribute("resource_indicator_supported", Boolean, "Whether the issuer accepts the RFC 8707 resource parameter, as an operator stated it. Null when unset; false omits the parameter on every grant.")
	Attribute("endpoints_from_metadata", Boolean, "Whether the endpoints come from the issuer's published metadata. When true, Speakeasy re-reads them automatically and replaces any other value. False when the metadata has not been read yet or could not be used, so the endpoints are the ones an operator entered.")
	Attribute("metadata_last_error", String, "Why the issuer's metadata could not be read on the latest attempt. Null when that attempt succeeded or none was made.")
	Attribute("ema_providers", shared.EMAProviderOrder, "The organization's EMA provider order for this issuer's vendor. Returned by organizationRemoteSessionIssuers.getIssuer only.")
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Format(FormatDateTime)
	})

	Required("id", "project_id", "organization_id", "slug", "issuer", "oidc", "passthrough", "client_id_metadata_document_supported", "created_at", "updated_at")
})

var RemoteSessionIssuerDraft = Type("RemoteSessionIssuerDraft", func() {
	Meta("struct:pkg:path", "types")

	Description("A draft remote_session_issuer returned by discover. Same shape as RemoteSessionIssuer minus id/project_id/timestamps, plus discovery_warnings describing any RFC 8414 deviations.")

	Attribute("issuer", String, "Issuer URL; matches the iss claim.")
	Attribute("authorization_endpoint", String, "The Authorization Server's authorization endpoint.")
	Attribute("token_endpoint", String, "The Authorization Server's token endpoint.")
	Attribute("revocation_endpoint", String, "The Authorization Server's RFC 7009 revocation endpoint; null when the issuer advertises none.")
	Attribute("registration_endpoint", String, "The Authorization Server's RFC 7591 registration endpoint; null for issuers without DCR.")
	Attribute("jwks_uri", String, "The Authorization Server's JWKS URI; null when not advertised.")
	Attribute("service_documentation", String, "RFC 8414 service_documentation; developer documentation for the issuer. Null when not advertised or when the advertised value is not an absolute http(s) URL.")
	Attribute("op_policy_uri", String, "RFC 8414 op_policy_uri; the issuer's client data-usage policy. Null when not advertised or when the advertised value is not an absolute http(s) URL.")
	Attribute("op_tos_uri", String, "RFC 8414 op_tos_uri; the issuer's terms of service. Null when not advertised or when the advertised value is not an absolute http(s) URL.")
	Attribute("scopes_supported", ArrayOf(String))
	Attribute("grant_types_supported", ArrayOf(String))
	Attribute("authorization_grant_profiles_supported", ArrayOf(String), "Advertised grant profiles; metadata evidence is not client authorization or user access.")
	Attribute("response_types_supported", ArrayOf(String))
	Attribute("token_endpoint_auth_methods_supported", ArrayOf(String))
	Attribute("code_challenge_methods_supported", ArrayOf(String), "PKCE code challenge methods advertised in the discovery document (RFC 8414 code_challenge_methods_supported). Null when the document omits the field.", func() {
		// Suppresses omitempty so a document advertising an empty list stays
		// distinguishable from one omitting the field. Paired with a
		// nullable:true patch in overlays/goa.yaml.
		Meta("struct:tag:json", "code_challenge_methods_supported")
	})
	Attribute("oidc", Boolean, "When true, may unlock OIDC-aware behaviour.")
	Attribute("passthrough", Boolean, "When true, the MCP client registers and transacts directly with this issuer.")
	Attribute("client_id_metadata_document_supported", Boolean, "Whether the issuer advertises support for a Client ID Metadata Document URL as client_id (OAuth CIMD draft), parsed from the discovery document.")
	Attribute("userinfo_endpoint", String, "OpenID Connect userinfo endpoint advertised in the discovery document. Null when not advertised.")
	Attribute("introspection_endpoint", String, "RFC 7662 token introspection endpoint advertised in the discovery document. Null when not advertised.")
	nullableCapability("introspection_endpoint_auth_methods_supported", "Client authentication methods the introspection endpoint accepts. Null when the document omits the field.")
	nullableCapability("id_token_signing_alg_values_supported", "JWS algorithms the issuer signs ID tokens with. Null when the document omits the field.")
	nullableCapability("claims_supported", "Claims the issuer can return in ID tokens and from userinfo. Null when the document omits the field.")
	Attribute("backchannel_logout_supported", Boolean, "Whether the discovery document advertises OpenID Connect Back-Channel Logout support; false when the document omits the field.")
	Attribute("authorization_response_iss_parameter_supported", Boolean, "Whether the discovery document advertises the RFC 9207 iss parameter in authorization responses; false when the document omits the field.")
	nullableCapability("scope_override", "Operator-pinned scope request. Never proposed by discovery, so always null on a draft.")
	Attribute("resource_indicator_supported", Boolean, "Whether the issuer accepts the RFC 8707 resource parameter. Never proposed by discovery, so always null on a draft.")
	Attribute("discovery_warnings", ArrayOf(String), "Warnings describing any RFC 8414 deviations encountered during discovery.")

	Required("issuer", "oidc", "passthrough", "client_id_metadata_document_supported", "backchannel_logout_supported", "authorization_response_iss_parameter_supported", "discovery_warnings")
})

var RemoteSessionIssuerRefresh = Type("RemoteSessionIssuerRefresh", func() {
	Meta("struct:pkg:path", "types")

	Description("Result of refreshMetadata: the stored remote_session_issuer as it now stands, plus any warnings raised while re-reading the Authorization Server's RFC 8414 document. Distinct from RemoteSessionIssuerDraft, which describes an issuer that may not exist yet and is never persisted.")

	Attribute("issuer", RemoteSessionIssuer, "The remote_session_issuer after the refreshed metadata was persisted.")
	Attribute("discovery_warnings", ArrayOf(String), "Warnings describing any RFC 8414 deviations encountered while re-reading the issuer's metadata document. A refresh that returns warnings still persisted its result; deviations severe enough to distrust the document abort the refresh with an error instead.")

	Required("issuer", "discovery_warnings")
})

// RemoteSessionIssuerDuplicateMatch is deliberately a slim projection rather
// than a full RemoteSessionIssuer. The preflight fires from a form while an
// operator types, so the response is kept to what a warning needs to name a
// match and link to it.
//
// It carries no client count and no organization name, and it must stay that
// way: at the platform tier the matches are shared catalog rows, and any
// per-row aggregate computed over them would be unscoped by tenant and would
// report one organization's usage to another.
var RemoteSessionIssuerDuplicateMatch = Type("RemoteSessionIssuerDuplicateMatch", func() {
	Meta("struct:pkg:path", "types")

	Description("An existing remote_session_issuer that already describes the Authorization Server a caller is about to add.")

	Attribute("id", String, "The matching remote_session_issuer id.", func() {
		Format(FormatUUID)
	})
	Attribute("slug", String, "The matching issuer's slug.")
	Attribute("name", String, "The matching issuer's display name. Empty when it has none, in which case a caller should fall back to the slug.")
	Attribute("issuer", String, "The matching issuer's stored issuer URL. May differ in spelling from the URL that was looked up, since canonicalization is applied to the supplied URL only.")
	Attribute("tier", String, "Which tenancy tier owns the match: project-specific, organization-level, or platform-level.", func() {
		Enum("project-specific", "organization-level", "platform-level")
	})
	Attribute("project_name", String, "The owning project's name, for a project-specific match an organization administrator may not otherwise be able to place. Empty for organization-level and platform-level matches, and for project-specific matches returned to a caller already scoped to that project.")

	Required("id", "slug", "name", "issuer", "tier", "project_name")
})

// RemoteSessionIssuerDuplicatePreflight is the shared result of all three
// duplicate preflights. The tiers differ only in which records they can see,
// so they return one shape.
//
// Matches arrive in resolution order — the same precedence getRemoteSessionIssuer
// applies — which makes matches[0] the record a project would actually resolve
// this URL to. Ordering the response that way is what lets the preflight and the
// resolver be checked against each other instead of reimplementing precedence in
// a second place.
var RemoteSessionIssuerDuplicatePreflight = Type("RemoteSessionIssuerDuplicatePreflight", func() {
	Meta("struct:pkg:path", "types")

	Description("Existing remote_session_issuers that already describe an Authorization Server's issuer URL. Advisory: a non-empty result never blocks a create or an update.")

	Attribute("matches", ArrayOf(RemoteSessionIssuerDuplicateMatch), "The matching issuers in resolution order: project-specific first, then organization-level, then platform-level, and oldest first within a tier. The first entry is therefore the issuer this caller would resolve the URL to today. Empty when nothing describes the URL yet, and empty when the supplied URL is not a usable issuer identifier. Truncated to a fixed cap, since a warning only has to establish that duplicates exist and name a few.")

	Required("matches")
})

var ListRemoteSessionIssuersResult = Type("ListRemoteSessionIssuersResult", func() {
	Description("Result type for listing remote_session_issuers.")

	Attribute("items", ArrayOf(RemoteSessionIssuer))
	Attribute("next_cursor", String, "Cursor for the next page; empty when exhausted.")

	Required("items")
})

// nullableCapability declares a discovered capability array whose wire form
// keeps null ("never captured") distinct from [] ("captured; advertises
// nothing"): the struct tag suppresses omitempty, paired with a nullable:true
// patch in overlays/goa.yaml.
func nullableCapability(name, description string) {
	Attribute(name, ArrayOf(String), description, func() {
		Meta("struct:tag:json", name)
	})
}
