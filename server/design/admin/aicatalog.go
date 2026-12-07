package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminAIProductSummary = Type("AdminAIProductSummary", func() {
	Description("One product in the AI client catalog, as the catalog list shows it.")
	Required("id", "display_name", "vendor_key", "document_count", "deleted", "updated_at")

	Attribute("id", String, "Stable product identifier, e.g. claude-code.")
	Attribute("display_name", String)
	Attribute("category", String, "harness, assistant or local_model. Absent for a product known only as an OAuth client.")
	Attribute("vendor_key", String, "Groups the products a vendor ships.")
	Attribute("document_count", Int, "Documents not deleted, enabled or not.")
	Attribute("deleted", Boolean)
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
})

var AdminAIProductDocument = Type("AdminAIProductDocument", func() {
	Description("One Client ID Metadata Document a catalog product publishes.")
	Required("id", "url", "display_name", "enabled", "is_pattern", "deleted", "created_at", "updated_at")

	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("url", String, "The client_id, or a pattern where * stands for one path segment.")
	Attribute("display_name", String)
	Attribute("enabled", Boolean)
	Attribute("is_pattern", Boolean)
	Attribute("verified_at", String, "When the live document was last checked. Absent if never.", func() { Format(FormatDateTime) })
	Attribute("verification_error", String, "Reason code from the last check. Absent when it passed or never ran.")
	Attribute("created_by", String, "Staff subject who created the row. Absent for seeded rows.")
	Attribute("updated_by", String, "Staff subject who last changed the row. Absent for seeded rows.")
	Attribute("deleted", Boolean)
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
})

var AdminAIProduct = Type("AdminAIProduct", func() {
	Description("One product in the AI client catalog with its signatures and documents.")
	Required(
		"id", "display_name", "vendor_key", "bundle_ids", "binaries", "config_dirs", "process_names",
		"client_info_names", "deleted", "created_at", "updated_at", "blocked_organization_count", "documents",
	)

	Attribute("id", String)
	Attribute("display_name", String)
	Attribute("category", String)
	Attribute("vendor_key", String)
	Attribute("bundle_ids", ArrayOf(String), "macOS bundle identifiers.")
	Attribute("binaries", ArrayOf(String), "Command names resolved on the device PATH.")
	Attribute("config_dirs", ArrayOf(String), "Directories whose existence marks the product installed.")
	Attribute("process_names", ArrayOf(String), "Process names checked for the running signal.")
	Attribute("version_plist_key", String, "Info.plist key read for the version. Absent means CFBundleShortVersionString.")
	Attribute("client_info_names", ArrayOf(String), "Names the product reports at MCP initialize. Self-reported, attribution only.")
	Attribute("created_by", String)
	Attribute("updated_by", String)
	Attribute("deleted", Boolean)
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
	Attribute("blocked_organization_count", Int, "How many organizations block the product. A count only, never which ones.")
	Attribute("documents", ArrayOf(AdminAIProductDocument), "Every document, deleted ones included.")
})

// MCP parity: Staff Admin MCP tools for the AI client catalog are tracked
// separately (AIM-454). Not a Platform MCP tool: the catalog is global.
func aiCatalogMethods() {
	Method("listAIProducts", func() {
		Meta("openapi:operationId", "adminListAIProducts")
		Meta("openapi:extension:x-speakeasy-name-override", "listAIProducts")
		Description("Staff-only: list products in the AI client catalog.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("query", String, "Matches part of the product id or name, ignoring case.", func() { MaxLength(256) })
			Attribute("include_deleted", Boolean, "Include deleted products.", func() { Default(false) })
		})
		Result(func() {
			Attribute("products", ArrayOf(AdminAIProductSummary), "Live products first, then by name.")
			Attribute("truncated", Boolean, "Whether more products matched than the list returns.")
			Required("products", "truncated")
		})
		HTTP(func() {
			GET("/admin/aiProducts.list")
			Param("query")
			Param("include_deleted")
			Response(StatusOK)
		})
	})

	Method("getAIProduct", func() {
		Meta("openapi:operationId", "adminGetAIProduct")
		Meta("openapi:extension:x-speakeasy-name-override", "getAIProduct")
		Description("Staff-only: get one product in the AI client catalog, deleted or not.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, "Stored product ids have no length limit, so none is imposed here.", func() { MinLength(1) })
			Required("id")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			GET("/admin/aiProducts.get")
			Param("id")
			Response(StatusOK)
		})
	})
}

func cimdClientCandidateStatusEnum() {
	Enum("pending", "approved", "dismissed", "customer_specific")
}

// Only the list's query parameter uses the named type: on an object property
// the SDK name override would also rename the property.
var AdminCIMDClientCandidateStatus = Type("AdminCIMDClientCandidateStatus", String, func() {
	Description("A candidate's review state.")
	cimdClientCandidateStatusEnum()
	Meta("openapi:extension:x-speakeasy-name-override", "AdminCIMDClientCandidateStatus")
})

var AdminCIMDClientCandidateDecision = Type("AdminCIMDClientCandidateDecision", String, func() {
	Description("A decision staff can record from the review queue.")
	Enum("dismissed", "customer_specific")
	Meta("openapi:extension:x-speakeasy-name-override", "AdminCIMDClientCandidateDecision")
})

var AdminCIMDClientCandidate = Type("AdminCIMDClientCandidate", func() {
	Description("A CIMD client that sign-in admitted although no catalog document covers it, as the review queue lists it.")
	Required("id", "url", "status", "first_seen_at", "last_seen_at", "issuer_count", "organization_count", "platform_wide")

	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("url", String, "The client_id the client presented.")
	Attribute("client_name", String, "client_name from the fetched document. Absent when the document had none.")
	Attribute("status", String, "A candidate's review state.", cimdClientCandidateStatusEnum)
	Attribute("first_seen_at", String, func() { Format(FormatDateTime) })
	Attribute("last_seen_at", String, func() { Format(FormatDateTime) })
	Attribute("reviewed_at", String, "When staff decided. Absent while pending.", func() { Format(FormatDateTime) })
	Attribute("issuer_count", Int, "Distinct issuers that saw the client and still exist.")
	Attribute("organization_count", Int, "Distinct organizations whose issuers saw the client and still exist.")
	Attribute("platform_wide", Boolean, "Whether a platform-wide issuer, one with no organization, saw the client and still exists.")
})

var AdminCIMDClientCandidateSighting = Type("AdminCIMDClientCandidateSighting", func() {
	Description("One issuer that saw a candidate.")
	Required("user_session_issuer_id", "issuer_slug", "issuer_deleted", "last_seen_at")

	Attribute("user_session_issuer_id", String, func() { Format(FormatUUID) })
	Attribute("issuer_slug", String)
	Attribute("issuer_deleted", Boolean)
	Attribute("organization_id", String, "Absent for a platform-wide issuer.")
	Attribute("organization_name", String)
	Attribute("organization_slug", String)
	Attribute("last_seen_at", String, func() { Format(FormatDateTime) })
})

var AdminCIMDClientCandidateDetail = Type("AdminCIMDClientCandidateDetail", func() {
	Description("One candidate with its decision and the issuers that saw it.")
	Required("candidate", "sightings", "sightings_truncated")

	Attribute("candidate", AdminCIMDClientCandidate)
	Attribute("reason", String, "Staff note recorded with the decision.")
	Attribute("reviewed_by", String, "Staff subject who decided. Absent while pending.")
	Attribute("document_id", String, "Catalog document created on approval.", func() { Format(FormatUUID) })
	Attribute("sightings", ArrayOf(AdminCIMDClientCandidateSighting), "Most recent first.")
	Attribute("sightings_truncated", Boolean, "Whether more issuers saw the client than the list returns.")
})

// MCP parity: Staff Admin MCP read tools for the candidate queue land with
// AIM-454. Not a Platform MCP tool: the queue is global.
func cimdClientCandidateMethods() {
	Method("listCIMDClientCandidates", func() {
		Meta("openapi:operationId", "adminListCIMDClientCandidates")
		Meta("openapi:extension:x-speakeasy-name-override", "listCIMDClientCandidates")
		Description("Staff-only: list CIMD clients no catalog document covers. Pending clients come widest reach first; decided ones most recently decided first.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("status", AdminCIMDClientCandidateStatus, "Review state to list. Absent means pending.")
			Attribute("query", String, "Matches part of the URL or client name, ignoring case.", func() { MaxLength(256) })
		})
		Result(func() {
			Attribute("candidates", ArrayOf(AdminCIMDClientCandidate))
			Attribute("truncated", Boolean, "Whether more candidates matched than the list returns.")
			Required("candidates", "truncated")
		})
		HTTP(func() {
			GET("/admin/cimdClientCandidates.list")
			Param("status")
			Param("query:q")
			Response(StatusOK)
		})
	})

	Method("getCIMDClientCandidate", func() {
		Meta("openapi:operationId", "adminGetCIMDClientCandidate")
		Meta("openapi:extension:x-speakeasy-name-override", "getCIMDClientCandidate")
		Description("Staff-only: get one CIMD client candidate with the issuers that saw it.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Required("id")
		})
		Result(AdminCIMDClientCandidateDetail)
		HTTP(func() {
			GET("/admin/cimdClientCandidates.get")
			Param("id")
			Response(StatusOK)
		})
	})

	Method("decideCIMDClientCandidate", func() {
		Meta("openapi:operationId", "adminDecideCIMDClientCandidate")
		Meta("openapi:extension:x-speakeasy-name-override", "decideCIMDClientCandidate")
		Description("Staff-only: dismiss a pending candidate or mark it customer-specific. A decision is final; a different or second staff decision is a conflict, while the same staff member repeating their own decision gets it back.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Attribute("decision", AdminCIMDClientCandidateDecision)
			Attribute("reason", String, "Why. Required to dismiss.", func() { MaxLength(1000) })
			Required("id", "decision")
		})
		Result(AdminCIMDClientCandidateDetail)
		HTTP(func() {
			POST("/admin/cimdClientCandidates.decide")
			Response(StatusOK)
		})
	})
}
