package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminRiskResultsPlaintextCleanup = Type("AdminRiskResultsPlaintextCleanup", func() {
	Description("What the risk results plaintext cleanup has left to do across every organization. All three counts reach 0 once it is done.")
	Required("plaintext", "shadow_mcp_locations", "account_emails")

	Attribute("plaintext", Int64, "Findings that still have a match or spans value.")
	Attribute("shadow_mcp_locations", Int64, "Shadow MCP findings whose description still names a URL or command, or ends in a URL-valued server label.")
	Attribute("account_emails", Int64, "Personal account and unapproved domain findings whose description still names an email.")
})

var AdminRiskResultsPlaintextCleanupRun = Type("AdminRiskResultsPlaintextCleanupRun", func() {
	Description("How far one call of the risk results plaintext cleanup got. A call works through pages for a bounded time; call again with next_after_id until it is absent.")
	Required("scanned", "scrubbed")

	Attribute("scanned", Int64, "Findings this call read.")
	Attribute("scrubbed", Int64, "Findings this call updated.")
	Attribute("next_after_id", String, "The finding id to continue after. Absent once the walk reached the end of the table.", func() {
		Format(FormatUUID)
	})
})

// MCP parity: not exposed through Staff Admin MCP. This is a temporary cleanup
// run once per environment by a person from the admin dashboard, removed
// together with the match and spans columns. A staff tool would not outlive it.
func riskResultsPlaintextMethods() {
	Method("getRiskResultsPlaintextCleanup", func() {
		Description("Previews the risk results plaintext cleanup: counts what is left to clean across the whole table. Writes nothing.")

		Payload(func() {
			security.AdminAuthPayload()
		})

		Result(AdminRiskResultsPlaintextCleanup)

		HTTP(func() {
			GET("/admin/secretBackfills.getRiskResultsPlaintext")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetRiskResultsPlaintextCleanup")
		Meta("openapi:extension:x-speakeasy-name-override", "getRiskResultsPlaintextCleanup")
	})

	Method("runRiskResultsPlaintextCleanup", func() {
		Description("Applies the risk results plaintext cleanup to every organization for a bounded time: clears match and spans and rewrites affected descriptions, walking risk_results in id order one page per statement. Each page commits on its own. Call again with the returned next_after_id until it is absent. There is no undo. Safe to run again. Refused while another call of it is in progress.")

		Payload(func() {
			security.AdminAuthPayload()
			Attribute("after_id", String, "Continues the walk after this finding id. Omit it to start from the beginning of the table.", func() {
				Format(FormatUUID)
			})
		})

		Result(AdminRiskResultsPlaintextCleanupRun)

		HTTP(func() {
			POST("/admin/secretBackfills.runRiskResultsPlaintext")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminRunRiskResultsPlaintextCleanup")
		Meta("openapi:extension:x-speakeasy-name-override", "runRiskResultsPlaintextCleanup")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminRunRiskResultsPlaintextCleanup"}`)
	})
}
