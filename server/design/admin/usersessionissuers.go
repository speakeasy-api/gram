package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	usersessionissuers "github.com/speakeasy-api/gram/server/design/usersessionissuers"
)

// organizationUserSessionIssuerMethods lets staff consolidate one
// organization's MCP sign-ins (user_session_issuers) onto an organization-level
// one. Each method runs the same code as its organizationUserSessionIssuers
// counterpart, for an organization the caller names rather than the caller's
// own.
func organizationUserSessionIssuerMethods() {
	Method("listOrganizationUserSessionIssuers", func() {
		Description("List an organization's user_session_issuers, organization-owned and project-specific, each with the number of live MCP servers attached to it, how many of those are hosted, and whether Platform MCP setup created it. Requires platform admin.")

		Payload(func() {
			Attribute("organization_id", String, "The organization whose issuers are listed.")
			Attribute("cursor", String, "Pagination cursor: id of the last item from the previous page.", func() { Format(FormatUUID) })
			Attribute("limit", Int, "Page size (default 50, max 100).")
			Required("organization_id")
			security.AdminAuthPayload()
		})

		Result(ListAdminOrganizationUserSessionIssuersResult)

		HTTP(func() {
			GET("/admin/user-session-issuers.listOrganizationIssuers")
			Param("organization_id")
			Param("cursor")
			Param("limit")

			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "adminListOrganizationUserSessionIssuers")
		Meta("openapi:extension:x-speakeasy-name-override", "listOrganizationUserSessionIssuers")
	})

	Method("createOrganizationUserSessionIssuer", func() {
		Description("Create the first organization-owned user_session_issuer in the named organization, with the default session limits new MCP sign-ins get, as a shared authorization server on the server URL. Refused with 409 when the organization already has a live organization-owned issuer, whatever its slug; project-specific issuers do not count. Recorded in the organization's audit log with the staff member as the actor. Requires platform admin.")

		Payload(func() {
			Attribute("organization_id", String, "The organization the issuer is created in.")
			Attribute("slug", String, "Issuer slug.")
			Required("organization_id", "slug")
			security.AdminAuthPayload()
		})

		Result(usersessionissuers.UserSessionIssuer)

		HTTP(func() {
			POST("/admin/user-session-issuers.createOrganizationIssuer")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminCreateOrganizationUserSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "createOrganizationUserSessionIssuer")
	})

	Method("renameOrganizationUserSessionIssuer", func() {
		Description("Rename an organization-owned user_session_issuer in the named organization, exactly as organizationUserSessionIssuers.update does when given only a slug. The slug is not part of any issuer URL, so clients and tokens are unaffected. Recorded in the organization's audit log with the staff member as the actor. Requires platform admin.")

		Payload(func() {
			Attribute("organization_id", String, "The organization the issuer belongs to.")
			Attribute("id", String, "The organization-owned user_session_issuer to rename.", func() { Format(FormatUUID) })
			Attribute("slug", String, "The new slug.")
			Required("organization_id", "id", "slug")
			security.AdminAuthPayload()
		})

		Result(usersessionissuers.UserSessionIssuer)

		HTTP(func() {
			POST("/admin/user-session-issuers.renameOrganizationIssuer")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminRenameOrganizationUserSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "renameOrganizationUserSessionIssuer")
	})

	Method("getOrganizationUserSessionIssuerMigratePreflight", func() {
		Description("Report the impact, blockers, and configuration warnings for consolidating one user_session_issuer onto another in the named organization, exactly as organizationUserSessionIssuers.getMigratePreflight reports them. It takes the consolidation's locks and returns 409 when another writer holds them for too long. Requires platform admin.")

		Payload(func() {
			Attribute("organization_id", String, "The organization both issuers belong to.")
			Attribute("source_id", String, "The user_session_issuer to migrate away from.", func() { Format(FormatUUID) })
			Attribute("target_id", String, "The user_session_issuer to migrate onto. Must be the organization's one live organization-owned issuer with slug default; anything else is refused with 409.", func() { Format(FormatUUID) })
			Required("organization_id", "source_id", "target_id")
			security.AdminAuthPayload()
			Meta("openapi:typename", "AdminGetOrganizationUserSessionIssuerMigratePreflightRequestBody")
		})

		Result(usersessionissuers.OrganizationUserSessionIssuerMigratePreflight)

		// POST although it changes nothing: it takes the consolidation's
		// locks, so a cross-site navigation must not be able to start one.
		HTTP(func() {
			POST("/admin/user-session-issuers.getOrganizationIssuerMigratePreflight")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetOrganizationUserSessionIssuerMigratePreflight")
		Meta("openapi:extension:x-speakeasy-name-override", "getOrganizationUserSessionIssuerMigratePreflight")
	})

	Method("migrateOrganizationUserSessionIssuer", func() {
		Description("Consolidate a source user_session_issuer onto a target issuer in the named organization, exactly as organizationUserSessionIssuers.migrate does: clients, sessions, attachments, and remote-session credentials move and the source is soft-deleted. Refused while the preflight reports a blocker, or when its warnings fingerprint is not confirmed. Recorded in the organization's audit log with the staff member as the actor. Requires platform admin.")

		Payload(func() {
			Attribute("organization_id", String, "The organization both issuers belong to.")
			Attribute("source_id", String, "The user_session_issuer to migrate away from; soft-deleted on success.", func() { Format(FormatUUID) })
			Attribute("target_id", String, "The surviving user_session_issuer. Must be the organization's one live organization-owned issuer with slug default; anything else is refused with 409.", func() { Format(FormatUUID) })
			Attribute("confirmed_warnings_fingerprint", String, "The exact warnings_fingerprint returned by the latest preflight. Required whenever that fingerprint is non-empty; informational server impacts do not contribute to it.")
			Required("organization_id", "source_id", "target_id")
			security.AdminAuthPayload()
			Meta("openapi:typename", "AdminMigrateOrganizationUserSessionIssuerRequestBody")
		})

		Result(usersessionissuers.MigrateOrganizationUserSessionIssuerResult)

		HTTP(func() {
			POST("/admin/user-session-issuers.migrateOrganizationIssuer")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminMigrateOrganizationUserSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "migrateOrganizationUserSessionIssuer")
	})

	Method("countOrganizationsWithoutUserSessionIssuer", func() {
		Description("Count the active organizations with no live organization-owned user_session_issuer. Requires platform admin.")

		Payload(func() {
			security.AdminAuthPayload()
		})

		Result(CountOrganizationsWithoutUserSessionIssuerResult)

		HTTP(func() {
			GET("/admin/user-session-issuers.countOrganizationsWithoutIssuer")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminCountOrganizationsWithoutUserSessionIssuer")
		Meta("openapi:extension:x-speakeasy-name-override", "countOrganizationsWithoutUserSessionIssuer")
	})

	Method("createDefaultUserSessionIssuers", func() {
		Description("Give the next batch of active organizations with no live organization-owned user_session_issuer, in id order after the cursor, a default one, exactly as a new organization gets: slug default, the default session limits, a shared authorization server on the server URL. An organization that gained an organization-owned issuer meanwhile is skipped, so running it again is safe. Each creation is recorded in that organization's audit log with the staff member as the actor. Requires platform admin.")

		Payload(func() {
			Attribute("cursor", String, "Organization id the previous batch ended at; omit to start from the first organization.")
			security.AdminAuthPayload()
		})

		Result(CreateDefaultUserSessionIssuersResult)

		HTTP(func() {
			POST("/admin/user-session-issuers.createDefaultIssuers")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminCreateDefaultUserSessionIssuers")
		Meta("openapi:extension:x-speakeasy-name-override", "createDefaultUserSessionIssuers")
	})
}

var CountOrganizationsWithoutUserSessionIssuerResult = Type("CountOrganizationsWithoutUserSessionIssuerResult", func() {
	Description("How many active organizations have no live organization-owned user_session_issuer.")
	Attribute("count", Int64, "The number of such organizations.")
	Required("count")
})

var DefaultUserSessionIssuerFailure = Type("DefaultUserSessionIssuerFailure", func() {
	Description("An organization whose default user_session_issuer could not be created.")
	Attribute("organization_id", String, "The organization.")
	Attribute("error", String, "Why it failed.")
	Required("organization_id", "error")
})

var CreateDefaultUserSessionIssuersResult = Type("CreateDefaultUserSessionIssuersResult", func() {
	Description("What one batch of createDefaultUserSessionIssuers did.")
	Attribute("processed", Int, "Organizations in the batch.")
	Attribute("created", Int, "Organizations given a default user_session_issuer.")
	Attribute("skipped", Int, "Organizations skipped because they gained an organization-owned issuer meanwhile.")
	Attribute("failures", ArrayOf(DefaultUserSessionIssuerFailure), "Organizations whose creation failed.")
	Attribute("next_cursor", String, "Cursor for the next batch; empty when this batch reached the last organization.")
	Required("processed", "created", "skipped", "failures")
})

var AdminOrganizationUserSessionIssuer = Type("AdminOrganizationUserSessionIssuer", func() {
	Description("A user_session_issuer in an organization, with what staff need to decide whether to consolidate it.")
	Attribute("issuer", usersessionissuers.UserSessionIssuer, "The issuer.")
	Attribute("mcp_server_count", Int, "Live MCP servers, toolsets, and meta MCP servers attached to the issuer, counted as organizationUserSessionIssuers.listMcpServers lists them.")
	Attribute("hosted_mcp_server_count", Int, "How many of the attached MCP servers are hosted.")
	Attribute("created_by_platform_mcp_setup", Boolean, "Whether Platform MCP setup created the issuer.")
	Required("issuer", "mcp_server_count", "hosted_mcp_server_count", "created_by_platform_mcp_setup")
})

var ListAdminOrganizationUserSessionIssuersResult = Type("ListAdminOrganizationUserSessionIssuersResult", func() {
	Description("Result type for listing an organization's user_session_issuers as staff.")
	Attribute("items", ArrayOf(AdminOrganizationUserSessionIssuer))
	Attribute("next_cursor", String, "Cursor for the next page; empty when exhausted.")
	Required("items")
})
