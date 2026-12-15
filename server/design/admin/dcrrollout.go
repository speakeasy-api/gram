package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminDcrAdmissionMode = Type("AdminDcrAdmissionMode", String, func() {
	Description("Dynamic Client Registration admission mode.")
	Enum("enabled", "disabled")
})

var AdminCimdAdmissionMode = Type("AdminCimdAdmissionMode", String, func() {
	Description("Client ID metadata document admission mode.")
	Enum("disabled", "presets", "reporting", "open")
})

var AdminDcrIssuerOwner = Type("AdminDcrIssuerOwner", String, func() {
	Description("Whether a project or the organization owns an MCP sign-in.")
	Enum("project", "organization")
})

var AdminDcrWarning = Type("AdminDcrWarning", String, func() {
	Description("A reason disabling DCR would leave new clients no automatic way to register, or a stored mode outside its enum.")
	Enum("cimd_disabled", "presets_catalog_gap", "dcr_mode_unrecognized", "cimd_mode_unrecognized")
})

var AdminDcrClientKind = Type("AdminDcrClientKind", String, func() {
	Description("How an inbound session client came to exist.")
	Enum("dcr", "operator", "cimd", "first_party")
})

var AdminDcrCimdCoverage = Type("AdminDcrCimdCoverage", String, func() {
	Description("Whether a DCR client's product could sign in with a client ID metadata document instead.")
	Enum("not_applicable", "catalog", "custom_url", "not_in_catalog", "unidentified")
})

var AdminDcrClientCounts = Type("AdminDcrClientCounts", func() {
	Description("Inbound session clients counted by how they came to exist.")
	Required("dcr", "operator", "cimd", "first_party")

	Attribute("dcr", Int, "Clients registered through Dynamic Client Registration.")
	Attribute("operator", Int, "Clients an operator created through the management API. Operator clients created before 2026-11-20 are counted as DCR.")
	Attribute("cimd", Int, "Clients resolved from a client ID metadata document.")
	Attribute("first_party", Int, "Clients Speakeasy provisions for itself: the dashboard Inspect client and assistant workload clients.")
})

var AdminDcrClientGroup = Type("AdminDcrClientGroup", func() {
	Description("Live clients of one kind sharing one name on an MCP sign-in.")
	Required("kind", "name", "clients", "active_clients", "cimd_coverage")

	Attribute("kind", AdminDcrClientKind, "How these clients came to exist.")
	Attribute("name", String, "Self-asserted client name. Untrusted third-party text.")
	Attribute("clients", Int, "Live clients in the group.")
	Attribute("active_clients", Int, "Clients with a session created or used in the window.")
	Attribute("last_activity_at", String, "Most recent creation or use of a live session. Absent when no client in the group has a live session.", func() { Format(FormatDateTime) })
	Attribute("product_id", String, "AI client catalog product the name identifies. Absent when it identifies none or the group does not use DCR.")
	Attribute("cimd_coverage", AdminDcrCimdCoverage, "Whether this DCR client's product could sign in with a client ID metadata document instead: catalog (enabled catalog document), custom_url (one of the MCP sign-in's custom URLs), not_in_catalog, unidentified (check by hand), or not_applicable for clients that do not use DCR.")
})

var AdminDcrUsageIssuer = Type("AdminDcrUsageIssuer", func() {
	Description("One MCP sign-in's Dynamic Client Registration usage.")
	Required("id", "slug", "owner", "dcr_mode", "dcr_mode_unrecognized", "cimd_mode", "cimd_mode_unrecognized", "custom_cimd_client_count", "clients", "active_clients", "dcr_registrations_in_window", "client_groups", "client_groups_truncated", "warnings")

	Attribute("id", String, "MCP sign-in ID.", func() { Format(FormatUUID) })
	Attribute("slug", String, "MCP sign-in slug, unique only within its owner.")
	Attribute("owner", AdminDcrIssuerOwner, "Whether a project or the organization owns the MCP sign-in.")
	Attribute("project_id", String, "Owning project. Absent for organization MCP sign-ins.", func() { Format(FormatUUID) })
	Attribute("project_name", String, "Owning project's name.")
	Attribute("project_slug", String, "Owning project's slug.")
	Attribute("dcr_mode_stored", String, "Stored DCR admission mode. Absent when never set.")
	Attribute("dcr_mode", AdminDcrAdmissionMode, "DCR admission mode in force.")
	Attribute("dcr_mode_unrecognized", Boolean, "The stored DCR mode is outside the enum and resolves to enabled.")
	Attribute("cimd_mode_stored", String, "Stored CIMD admission mode. Absent when never set.")
	Attribute("cimd_mode", AdminCimdAdmissionMode, "CIMD admission mode in force.")
	Attribute("cimd_mode_unrecognized", Boolean, "The stored CIMD mode is outside the enum and resolves to disabled.")
	Attribute("custom_cimd_client_count", Int, "Custom client ID metadata document URLs the MCP sign-in admits.")
	Attribute("clients", AdminDcrClientCounts, "Live clients by kind.")
	Attribute("active_clients", AdminDcrClientCounts, "Live clients by kind with a session created or used in the window.")
	Attribute("last_activity_at", String, "Most recent creation or use of a live session by any client. Absent when no client has a live session.", func() { Format(FormatDateTime) })
	Attribute("dcr_registrations_in_window", Int, "Clients registered through DCR in the window, including ones deleted since.")
	Attribute("client_groups", ArrayOf(AdminDcrClientGroup), "Clients by kind and name, most active first.")
	Attribute("client_groups_truncated", Boolean, "More client groups exist than are listed. The counts still cover all of them.")
	Attribute("warnings", ArrayOf(AdminDcrWarning), "Reasons disabling DCR here would leave new clients no automatic way to register, and stored modes outside their enums. Existing clients keep working either way, and staff can still create clients manually.")
})

var AdminDcrUsageReport = Type("AdminDcrUsageReport", func() {
	Description("An organization's Dynamic Client Registration usage, for each MCP sign-in it owns directly or through its projects.")
	Required("organization_id", "generated_at", "window_start", "issuers", "issuers_truncated", "clients_truncated")

	Attribute("organization_id", String, "Organization reported on.")
	Attribute("generated_at", String, "When the report was read.", func() { Format(FormatDateTime) })
	Attribute("window_start", String, "Start of the 30-day activity and registration window.", func() { Format(FormatDateTime) })
	Attribute("issuers", ArrayOf(AdminDcrUsageIssuer), "The organization's live MCP sign-ins, ordered by ID.")
	Attribute("issuers_truncated", Boolean, "The organization has more MCP sign-ins than one report covers.")
	Attribute("clients_truncated", Boolean, "The client rows read reached their cap, so the last MCP sign-ins' client counts, activity and warnings may be incomplete.")
})

var AdminDcrAdmissionIssuerChange = Type("AdminDcrAdmissionIssuerChange", func() {
	Description("One MCP sign-in's DCR admission mode before and after a change.")
	Required("id", "slug", "owner", "before", "after", "changed", "warnings")

	Attribute("id", String, "MCP sign-in ID.", func() { Format(FormatUUID) })
	Attribute("slug", String, "MCP sign-in slug.")
	Attribute("owner", AdminDcrIssuerOwner, "Whether a project or the organization owns the MCP sign-in.")
	Attribute("project_id", String, "Owning project. Absent for organization MCP sign-ins.", func() { Format(FormatUUID) })
	Attribute("project_name", String, "Owning project's name.")
	Attribute("project_slug", String, "Owning project's slug, which unlike its name is unique in the organization.")
	Attribute("before_stored", String, "Stored mode before the change. Absent when never set.")
	Attribute("before", AdminDcrAdmissionMode, "Mode in force before the change.")
	Attribute("after", AdminDcrAdmissionMode, "Mode stored and in force after the change.")
	Attribute("changed", Boolean, "Whether the stored value changes. Enabling an MCP sign-in whose mode is unset changes nothing, since unset already resolves to enabled.")
	Attribute("warnings", ArrayOf(AdminDcrWarning), "Reasons the change would leave new clients no automatic way to register. Set only by a change that disables DCR.")
})

var AdminDcrAdmissionChange = Type("AdminDcrAdmissionChange", func() {
	Description("A DCR admission mode change's effect on every MCP sign-in it covers.")
	Required("organization_id", "dcr_mode", "issuers", "fingerprint")

	Attribute("organization_id", String, "Organization that owns the MCP sign-ins.")
	Attribute("dcr_mode", AdminDcrAdmissionMode, "DCR admission mode the change stores.")
	Attribute("issuers", ArrayOf(AdminDcrAdmissionIssuerChange), "Covered MCP sign-ins, ordered by ID.")
	Attribute("fingerprint", String, "Identifies the mode and the exact MCP sign-ins and stored modes the preview read. Send it back as expected_fingerprint.")
})

func dcrRolloutMethods() {
	Method("getOrganizationDcrUsage", func() {
		Description("Report an organization's Dynamic Client Registration usage: for each MCP sign-in it owns directly or through its projects, the stored and resolved DCR and CIMD admission modes, active clients by kind over the last 30 days, client names with counts, DCR registrations, and reasons disabling DCR would leave new clients no automatic way to register.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")

			Attribute("organization_id", String, "Exact organization ID.")
		})

		Result(AdminDcrUsageReport)

		HTTP(func() {
			GET("/admin/organization.dcrUsage")

			Param("organization_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetOrganizationDcrUsage")
		Meta("openapi:extension:x-speakeasy-name-override", "getOrganizationDcrUsage")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminGetOrganizationDcrUsage"}`)
	})

	Method("previewDcrAdmissionChange", func() {
		Description("Preview setting the DCR admission mode of one exact MCP sign-in, or of every MCP sign-in an organization owns. Changes nothing. Returns each MCP sign-in's before and after values and a fingerprint for setDcrAdmissionMode.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "dcr_mode")

			Attribute("organization_id", String, "Exact organization ID.")
			Attribute("issuer_id", String, "Exact MCP sign-in ID. Omit to cover every MCP sign-in the organization owns.", func() { Format(FormatUUID) })
			Attribute("dcr_mode", AdminDcrAdmissionMode, "DCR admission mode to store.")
		})

		Result(AdminDcrAdmissionChange)

		HTTP(func() {
			GET("/admin/organization.dcrAdmissionPreview")

			Param("organization_id")
			Param("issuer_id")
			Param("dcr_mode")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminPreviewDcrAdmissionChange")
		Meta("openapi:extension:x-speakeasy-name-override", "previewDcrAdmissionChange")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminPreviewDcrAdmissionChange"}`)
	})

	Method("setDcrAdmissionMode", func() {
		Description("Set the DCR admission mode of one exact MCP sign-in, or of every MCP sign-in an organization owns, as previewed. Refused when the MCP sign-ins or their stored modes changed since the preview. Each changed MCP sign-in records an update in the organization's audit log with the staff member as the actor. Disabling DCR refuses new registrations; clients already registered keep working. Reverse it by setting enabled.")

		Payload(func() {
			Meta("openapi:typename", "SetDcrAdmissionModeRequestBody")
			security.AdminAuthPayload()
			Required("organization_id", "dcr_mode", "expected_fingerprint")

			Attribute("organization_id", String, "Exact organization ID.")
			Attribute("issuer_id", String, "Exact MCP sign-in ID. Omit to cover every MCP sign-in the organization owns.", func() { Format(FormatUUID) })
			Attribute("dcr_mode", AdminDcrAdmissionMode, "DCR admission mode to store.")
			Attribute("expected_fingerprint", String, "fingerprint from previewDcrAdmissionChange.")
		})

		Result(AdminDcrAdmissionChange)

		HTTP(func() {
			POST("/admin/organization.setDcrAdmissionMode")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminSetDcrAdmissionMode")
		Meta("openapi:extension:x-speakeasy-name-override", "setDcrAdmissionMode")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminSetDcrAdmissionMode"}`)
	})
}
