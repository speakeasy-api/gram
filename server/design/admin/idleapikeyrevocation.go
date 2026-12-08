package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminIdleAPIKey = Type("AdminIdleAPIKey", func() {
	Description("An idle API key. It never holds the key itself.")
	Required("id", "name", "key_prefix", "created_at")

	Attribute("id", String, "API key ID.")
	Attribute("name", String, "API key name.")
	Attribute("key_prefix", String, "Start of the key, as shown in the dashboard.")
	Attribute("project_id", String, "Project the key is bound to, if any.")
	Attribute("created_at", String, "When the key was created.", func() { Format(FormatDateTime) })
	Attribute("last_used_at", String, "When the key was last used. Absent for a key never used.", func() { Format(FormatDateTime) })
	Attribute("expires_at", String, "When the key expires, if it does.", func() { Format(FormatDateTime) })
})

var AdminIdleAPIKeyOrganization = Type("AdminIdleAPIKeyOrganization", func() {
	Description("One organization's idle API keys.")
	Required("id", "slug", "name", "account_type", "internal", "enforced", "idle_keys", "keys")

	Attribute("id", String, "Organization ID.")
	Attribute("slug", String, "Organization slug.")
	Attribute("name", String, "Organization name.")
	Attribute("account_type", String, "Plan stored for the organization. Used keys are idle only on the free plan, or in the staff organization.")
	Attribute("internal", Boolean, "Whether this is the Speakeasy staff organization, whose used keys are idle on any plan.")
	Attribute("enforced", Boolean, "Whether this preview read the organization's dry-run kill switch as off. With the switch off a run revokes these keys. False when the switch is on or could not be read; a later run that reads it as off can still revoke them.")
	Attribute("idle_keys", Int, "Idle keys counted for the organization. keys can hold fewer when the listing was truncated.")
	Attribute("keys", ArrayOf(AdminIdleAPIKey), "The organization's idle keys, oldest first.")
})

var AdminIdleAPIKeyRevocationPreview = Type("AdminIdleAPIKeyRevocationPreview", func() {
	Description("Idle API keys and their stored plans, read in one snapshot at as_of. Each organization's kill switch is evaluated separately after that read. Nothing is revoked.")
	Required("as_of", "idle_keys", "truncated", "organizations")

	Attribute("as_of", String, "Database time the key inventory and stored plans were read at. The idle window is measured from it. Kill switches are evaluated after it.", func() { Format(FormatDateTime) })

	Attribute("idle_keys", Int, "Idle keys counted across all organizations.")
	Attribute("truncated", Boolean, "Whether the key listing stopped at its limit. Counts still cover every key.")
	Attribute("organizations", ArrayOf(AdminIdleAPIKeyOrganization), "Organizations with idle keys: those whose kill switch this preview read as off, then the rest, each group by slug. This is not the order a run visits them in; that order changes daily.")
})

var AdminRevokedIdleAPIKey = Type("AdminRevokedIdleAPIKey", func() {
	Description("An idle API key a run revoked. It never holds the key itself.")
	Required("organization_id", "organization_slug", "organization_name", "id", "name", "key_prefix", "created_at")

	Attribute("organization_id", String, "Organization the key belonged to.")
	Attribute("organization_slug", String, "Organization slug.")
	Attribute("organization_name", String, "Organization name.")
	Attribute("id", String, "API key ID.")
	Attribute("name", String, "API key name.")
	Attribute("key_prefix", String, "Start of the key, as shown in the dashboard.")
	Attribute("project_id", String, "Project the key was bound to, if any.")
	Attribute("created_at", String, "When the key was created.", func() { Format(FormatDateTime) })
	Attribute("last_used_at", String, "When the key was last used. Absent for a key never used.", func() { Format(FormatDateTime) })
	Attribute("expires_at", String, "When the key would have expired, if it would.", func() { Format(FormatDateTime) })
})

var AdminIdleAPIKeyRevocationRun = Type("AdminIdleAPIKeyRevocationRun", func() {
	Description("What one idle API key revocation run did.")
	Required("revoked", "logged_only", "out_of_time", "stopped_on_error", "revoked_keys")

	Attribute("revoked", Int, "Keys revoked.")
	Attribute("logged_only", Int, "Idle keys counted, not revoked, in organizations whose kill switch was on or could not be read. Logging each of those keys is best effort and can stop early.")
	Attribute("out_of_time", Boolean, "Whether the run stopped at its time budget. Eligible idle keys may remain; run again or wait for the daily run.")
	Attribute("stopped_on_error", Boolean, "Whether the run stopped on an error after revoking the keys listed. Eligible idle keys may remain; run again or wait for the daily run.")
	Attribute("revoked_keys", ArrayOf(AdminRevokedIdleAPIKey), "Every key revoked, in the order it was revoked.")
})

func idleAPIKeyRevocationMethods() {
	Method("previewIdleAPIKeyRevocation", func() {
		Description("Dry run of the daily idle API key revocation. Lists idle keys and stored plans from one snapshot at as_of, then evaluates each organization's kill switch separately to show which keys a run would revoke or only log. Revokes nothing.")

		Payload(func() {
			security.AdminAuthPayload()
		})

		Result(AdminIdleAPIKeyRevocationPreview)

		declareUnavailable()

		HTTP(func() {
			GET("/admin/apiKeys.idleRevocationPreview")
			Response(StatusOK)
			declareUnavailableResponse()
		})

		Meta("openapi:operationId", "adminPreviewIdleAPIKeyRevocation")
		Meta("openapi:extension:x-speakeasy-name-override", "previewIdleAPIKeyRevocation")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminPreviewIdleAPIKeyRevocation"}`)
	})

	Method("runIdleAPIKeyRevocation", func() {
		Description("Runs the daily idle API key revocation now, in this request, and returns every key it revoked. It applies the same rules as the daily run: the kill switch and an audit log entry for each key. It stops at a time budget (out_of_time) or on an error after revoking some keys (stopped_on_error); either way eligible keys may remain, and the keys it did revoke are still returned. The daily schedule is unchanged. Refuses while another run started here is in progress.")

		Payload(func() {
			Meta("openapi:typename", "RunIdleAPIKeyRevocationRequestBody")
			security.AdminAuthPayload()
		})

		Result(AdminIdleAPIKeyRevocationRun)

		declareUnavailable()

		HTTP(func() {
			POST("/admin/apiKeys.idleRevocationRun")
			Response(StatusOK)
			declareUnavailableResponse()
		})

		Meta("openapi:operationId", "adminRunIdleAPIKeyRevocation")
		Meta("openapi:extension:x-speakeasy-name-override", "runIdleAPIKeyRevocation")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminRunIdleAPIKeyRevocation"}`)
	})
}
