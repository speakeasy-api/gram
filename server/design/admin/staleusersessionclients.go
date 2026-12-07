package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminStaleUserSessionClientsOrganization = Type("AdminStaleUserSessionClientsOrganization", func() {
	Description("One organization with stale user session clients that a revoke would remove.")
	Required("organization_id", "name", "slug", "revocable")

	Attribute("organization_id", String, "The organization ID.")
	Attribute("name", String, "The organization's name. Empty when the organization has no metadata row.")
	Attribute("slug", String, "The organization's slug. Empty when the organization has no metadata row.")
	Attribute("revocable", Int64, "Its stale clients a revoke would remove.")
})

var AdminStaleUserSessionClients = Type("AdminStaleUserSessionClients", func() {
	Description("What revoking stale user session clients would do now. A client is stale when it has not been used since the cutoff: no sign-in, refresh, token use or consent for it, and it was registered before the cutoff.")
	Required("cutoff", "idle_days", "revocable", "fingerprint", "never_used", "used_before_cutoff", "skipped_workload", "skipped_metadata_document", "skipped_live_refresh", "organization_count", "platform_global", "organizations")

	Attribute("cutoff", String, "Clients last used before this time are stale. Pass it back unchanged to revoke.", func() {
		Format(FormatDateTime)
	})
	Attribute("idle_days", Int, "How many days before now the cutoff is.")
	Attribute("revocable", Int64, "Stale clients a revoke would remove. Pass it back as expected_count to revoke.")
	Attribute("fingerprint", String, "Identifies exactly which clients a revoke would remove. Pass it back to revoke.")
	Attribute("never_used", Int64, "Of the revocable clients, those with no session or consent at all.")
	Attribute("used_before_cutoff", Int64, "Of the revocable clients, those used at some point, but not since the cutoff.")
	Attribute("skipped_workload", Int64, "Stale clients bound to an assistant runtime or workload. Never revoked here.")
	Attribute("skipped_metadata_document", Int64, "Stale clients resolved from a Client ID Metadata Document. Never revoked here: the next sign-in would resolve the document and register them again.")
	Attribute("skipped_live_refresh", Int64, "Stale clients that still have a live session: one whose refresh token or access token has not expired. Never revoked here.")
	Attribute("organization_count", Int64, "Organizations with revocable clients, not counting platform-wide clients. The organizations list shows at most 200 of them.")
	Attribute("platform_global", Int64, "Of the revocable clients, those that belong to no organization, in total, however many rows the organizations list shows. The list includes them as one row with an empty organization ID only when that row ranks within its first 200.")
	Attribute("organizations", ArrayOf(AdminStaleUserSessionClientsOrganization), "Organizations with revocable clients, most first, with platform-wide clients as one row with an empty organization ID. At most 200 rows, so that row can be left out; platform_global always counts them.")
})

var AdminRevokeStaleUserSessionClientsResult = Type("AdminRevokeStaleUserSessionClientsResult", func() {
	Description("The outcome of revoking stale user session clients.")
	Required("revoked_clients", "closed_sessions")

	Attribute("revoked_clients", Int64, "Clients revoked.")
	Attribute("closed_sessions", Int64, "Sessions of those clients that were still open, all with expired tokens, now soft-deleted as a client revoke does. Upstream grants are left alone: they belong to the person, and their other clients may still use them.")
})

// MCP parity: not exposed through Staff Admin MCP. This is an occasional
// cleanup a person runs from the admin dashboard after reading the preview,
// with a count guard against the preview going stale. A staff tool would add a
// second path to a bulk destructive change without a need for one.
func staleUserSessionClientMethods() {
	Method("getStaleUserSessionClients", func() {
		Description("Previews revoking stale user session clients: counts the clients not used since the cutoff, and the stale ones a revoke leaves alone. Writes nothing.")

		Payload(func() {
			security.AdminAuthPayload()
			Attribute("idle_days", Int, "A client is stale when it has not been used for this many days.", func() {
				Minimum(30)
				Maximum(3650)
				Default(30)
			})
		})

		Result(AdminStaleUserSessionClients)

		HTTP(func() {
			GET("/admin/staleUserSessionClients.get")
			Param("idle_days")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetStaleUserSessionClients")
		Meta("openapi:extension:x-speakeasy-name-override", "getStaleUserSessionClients")
	})

	Method("revokeStaleUserSessionClients", func() {
		Description("Revokes every stale user session client the preview counted, in one transaction: sets deleted_at on each client and soft-deletes its remaining sessions, as a single client revoke does. Unlike a single client revoke, it leaves upstream grants alone, since the person's other clients may still use them. Writes no customer audit log entries; the run is recorded in the staff log. Refused, changing nothing, when the revocable clients are no longer the ones the preview counted, or while another run is in progress.")

		Payload(func() {
			security.AdminAuthPayload()
			Attribute("cutoff", String, "The cutoff from the preview.", func() {
				Format(FormatDateTime)
			})
			Attribute("expected_count", Int64, "The revocable count from the preview.", func() {
				Minimum(1)
			})
			Attribute("fingerprint", String, "The fingerprint from the preview.", func() {
				MinLength(1)
			})
			Required("cutoff", "expected_count", "fingerprint")
		})

		Result(AdminRevokeStaleUserSessionClientsResult)

		HTTP(func() {
			POST("/admin/staleUserSessionClients.revoke")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminRevokeStaleUserSessionClients")
		Meta("openapi:extension:x-speakeasy-name-override", "revokeStaleUserSessionClients")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminRevokeStaleUserSessionClients"}`)
	})
}
