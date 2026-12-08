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
	// Not required, so an admin app deployed ahead of the server still reads products.
	Attribute("revision", String, "Opaque version of the product's own fields. Pass it back when editing, so an edit made from an outdated page can't overwrite newer changes. Always sent by servers that accept edits.")
	Attribute("blocked_organization_count", Int, "How many organizations block the product. A count only, never which ones.")
	Attribute("documents", ArrayOf(AdminAIProductDocument), "Every document, deleted ones included.")
	Attribute("documents_turned_off", ArrayOf(String), "Set by a restore: the ids of the CIMDs it turned off because MCP sign-in always rejects their host.")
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
			Attribute("products", ArrayOf(AdminAIProductSummary), "Live products first, then an exact ID match, then by name.")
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

// aiProductDefinition is what staff set on a product. The id and vendor key
// are create-only: scan reports and decisions key on the id, and the vendor key
// is a stable handle organizations' matchers name.
func aiProductDefinition() {
	Attribute("display_name", String, func() {
		MinLength(1)
		MaxLength(128)
	})
	// Checked by the handler: an inline enum here would take the SDK's
	// Category name from the audit log model.
	Attribute("category", String, "harness, assistant or local_model. Required when any device signature is set. Absent for an AI product known only by its client ID metadata documents (CIMDs).")
	Attribute("bundle_ids", ArrayOf(String), "macOS bundle identifiers.", func() { MaxLength(16) })
	Attribute("binaries", ArrayOf(String), "Command names resolved on the device PATH.", func() { MaxLength(16) })
	Attribute("config_dirs", ArrayOf(String), "Directories whose existence marks the AI product installed.", func() { MaxLength(16) })
	Attribute("process_names", ArrayOf(String), "Process names checked for the running signal.", func() { MaxLength(16) })
	Attribute("version_plist_key", String, "Info.plist key read for the version. Absent means CFBundleShortVersionString.", func() { MaxLength(64) })
	Attribute("client_info_names", ArrayOf(String), "Values the AI product sends as clientInfo.name at MCP initialize.", func() { MaxLength(16) })
	Required("display_name", "bundle_ids", "binaries", "config_dirs", "process_names", "client_info_names")
}

// MCP parity: Staff Admin MCP write tools for the catalog land with AIM-454.
// Not a Platform MCP tool: the catalog is global.
func aiCatalogWriteMethods() {
	Method("createAIProduct", func() {
		Meta("openapi:operationId", "adminCreateAIProduct")
		Meta("openapi:extension:x-speakeasy-name-override", "createAIProduct")
		Description("Staff-only: add an AI product to the AI client catalog. Device signatures reach every organization's devices on their next check-in.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, "Stable AI product ID. Can't be changed later.", func() { MaxLength(64) })
			Attribute("vendor_key", String, "Vendor key shared by all of one company's AI products. Can't be changed later.", func() { MaxLength(64) })
			aiProductDefinition()
			Required("id", "vendor_key")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProducts.create")
			Response(StatusOK)
		})
	})

	Method("updateAIProduct", func() {
		Meta("openapi:operationId", "adminUpdateAIProduct")
		Meta("openapi:extension:x-speakeasy-name-override", "updateAIProduct")
		Description("Staff-only: replace a live AI product's name, category, device signatures and reported names. Refused when the AI product is deleted, or when it changed since revision and the request would change it. A definition that is already saved returns the current AI product without writing.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { MinLength(1) })
			Attribute("revision", String, "The revision the edit was made from.")
			aiProductDefinition()
			Required("id", "revision")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProducts.update")
			Response(StatusOK)
		})
	})

	Method("deleteAIProduct", func() {
		Meta("openapi:operationId", "adminDeleteAIProduct")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteAIProduct")
		Description("Staff-only: soft-delete an AI product. Servers stop recognizing it. Organizations' saved blocks on it are kept; a block stops applying to a client_id that another AI product's CIMD then matches.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { MinLength(1) })
			Required("id")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProducts.delete")
			Response(StatusOK)
		})
	})

	Method("restoreAIProduct", func() {
		Meta("openapi:operationId", "adminRestoreAIProduct")
		Meta("openapi:extension:x-speakeasy-name-override", "restoreAIProduct")
		Description("Staff-only: restore a deleted AI product with the CIMDs it had. A CIMD whose host MCP sign-in always rejects comes back turned off.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { MinLength(1) })
			Required("id")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProducts.restore")
			Response(StatusOK)
		})
	})

	Method("createAIProductDocument", func() {
		Meta("openapi:operationId", "adminCreateAIProductDocument")
		Meta("openapi:extension:x-speakeasy-name-override", "createAIProductDocument")
		Description("Staff-only: add a client ID metadata document (CIMD) to a live AI product. Speakeasy stores the CIMD URL without fetching or validating the CIMD.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("product_id", String, func() { MinLength(1) })
			Attribute("url", String, "The CIMD URL. An exact https client_id, or a URL pattern where each * matches one path segment.", func() { MaxLength(512) })
			Attribute("is_pattern", Boolean)
			Attribute("display_name", String, func() {
				MinLength(1)
				MaxLength(128)
			})
			Attribute("enabled", Boolean, "Whether the CIMD is on when created. Issuers that only admit catalog clients start admitting MCP clients through it after the catalog refreshes, within about a minute.")
			Required("product_id", "url", "is_pattern", "display_name", "enabled")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProductDocuments.create")
			Response(StatusOK)
		})
	})

	Method("setAIProductDocumentEnabled", func() {
		Meta("openapi:operationId", "adminSetAIProductDocumentEnabled")
		Meta("openapi:extension:x-speakeasy-name-override", "setAIProductDocumentEnabled")
		Description("Staff-only: turn a CIMD on or off. Repeating the current state changes nothing.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Attribute("enabled", Boolean)
			Required("id", "enabled")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProductDocuments.setEnabled")
			Response(StatusOK)
		})
	})

	Method("deleteAIProductDocument", func() {
		Meta("openapi:operationId", "adminDeleteAIProductDocument")
		Meta("openapi:extension:x-speakeasy-name-override", "deleteAIProductDocument")
		Description("Staff-only: soft-delete a CIMD. Issuers stop admitting MCP clients through it. Organizations' saved blocks are kept; a block stops applying to a client_id that another AI product's CIMD then matches.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Required("id")
		})
		Result(AdminAIProduct)
		HTTP(func() {
			POST("/admin/aiProductDocuments.delete")
			Response(StatusOK)
		})
	})

	Method("reverifyAIProductDocument", func() {
		Meta("openapi:operationId", "adminReverifyAIProductDocument")
		Meta("openapi:extension:x-speakeasy-name-override", "reverifyAIProductDocument")
		Description("Staff-only: fetch an exact-URL CIMD's CIMD URL again, validate the CIMD with the rules MCP sign-in applies, and record when it was checked and why it failed. Never turns the CIMD on or off.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Required("id")
		})
		Result(AdminAIProductDocumentCheck)
		HTTP(func() {
			POST("/admin/aiProductDocuments.reverify")
			Response(StatusOK)
		})
	})
}

var AdminAIProductDocumentCheck = Type("AdminAIProductDocumentCheck", func() {
	Description("The result of fetching a CIMD URL and validating the live CIMD.")
	Required("product", "passed", "detail")

	Attribute("product", AdminAIProduct, "The AI product with the CIMD as the check left it.")
	Attribute("passed", Boolean, "Whether the live CIMD passed validation.")
	Attribute("detail", String, "Plain explanation of the result, safe to show staff.")
})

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
	Attribute("product_id", String, "AI product the approval added the CIMD to.")
	Attribute("product_name", String, "Display name of that AI product.")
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

	Method("approveCIMDClientCandidate", func() {
		Meta("openapi:operationId", "adminApproveCIMDClientCandidate")
		Meta("openapi:extension:x-speakeasy-name-override", "approveCIMDClientCandidate")
		Description("Staff-only: fetch a pending candidate's CIMD URL, validate the CIMD with the rules MCP sign-in applies and, if it passes, approve it onto an AI product. When the AI product has no CIMD with that exact URL, an enabled exact-URL CIMD is added. When it already has one, the approval links to it, records the check, and leaves it on or off as it was. Give product_id and revision for an existing AI product, or new_product to create one in the same step. Refused when the live check fails, when the candidate was decided or returned to review during the check, or when a CIMD with this URL was added or deleted during the check. The same staff member repeating their approval gets it back.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, func() { Format(FormatUUID) })
			Attribute("product_id", String, "An existing live AI product.", func() { MinLength(1) })
			Attribute("revision", String, "The AI product revision the choice was made from. Required with product_id.")
			Attribute("new_product", AdminNewAIProductForApproval, "An AI product to create for this client.")
			Required("id")
		})
		Result(AdminCIMDClientCandidateDetail)
		HTTP(func() {
			POST("/admin/cimdClientCandidates.approve")
			Response(StatusOK)
		})
	})
}

var AdminNewAIProductForApproval = Type("AdminNewAIProductForApproval", func() {
	Description("An AI product created by an approval. It has no category or device signatures; add those on its page.")
	Required("id", "vendor_key", "display_name")

	Attribute("id", String, "Stable AI product ID. Can't be changed later.", func() { MaxLength(64) })
	Attribute("vendor_key", String, "Vendor key shared by all of one company's AI products. Can't be changed later.", func() { MaxLength(64) })
	Attribute("display_name", String, func() {
		MinLength(1)
		MaxLength(128)
	})
})
