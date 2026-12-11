package auditlogs

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

var _ = Service("auditlogs", func() {
	Description("Manages audit logs in Speakeasy.")

	Security(security.ByKey, func() {
		Scope("producer")
	})
	Security(security.Session)
	shared.DeclareErrorResponses()

	Method("list", func() {
		Description("List audit logs across organization and projects. A credential bound to one project sees only that project's entries.")

		Payload(func() {
			Extend(ListAuditLogsForm)
			security.ByKeyPayload()
			security.SessionPayload()
		})
		Result(ListAuditLogsResult)

		HTTP(func() {
			GET("/rpc/auditlogs.list")
			security.ByKeyHeader()
			security.SessionHeader()
			Param("cursor")
			Param("project_slug")
			Param("actor_id")
			Param("action")
			Param("subject_type")
			Param("subject_id")
			Param("subject_ids")
			Param("acting_surface")
			Param("from")
			Param("to")
			Param("category")
			Param("origin")
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listAuditLogs")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AuditLogs"}`)
	})

	Method("listFacets", func() {
		Description("List available audit log facet values across organization and projects. A credential bound to one project sees only values from that project's entries.")

		Payload(func() {
			Extend(ListAuditLogFacetsForm)
			security.ByKeyPayload()
			security.SessionPayload()
		})
		Result(ListAuditLogFacetsResult)

		HTTP(func() {
			GET("/rpc/auditlogs.listFacets")
			security.ByKeyHeader()
			security.SessionHeader()
			Param("project_slug")
			Param("category")
			Param("origin")
		})

		Meta("openapi:operationId", "listAuditLogFacets")
		Meta("openapi:extension:x-speakeasy-name-override", "listFacets")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AuditLogFacets"}`)
	})
})

var AuditLog = Type("AuditLog", func() {
	Required("id", "actor_id", "actor_type", "action", "subject_id", "subject_type", "acting_surface", "created_at")

	Attribute("id", String)
	Attribute("project_id", String)
	Attribute("project_slug", String)

	Attribute("actor_id", String)
	Attribute("actor_type", String)
	Attribute("actor_display_name", String)
	Attribute("actor_slug", String)

	Attribute("action", String)

	Attribute("acting_surface", String, func() {
		Description("How the change was made: 'dashboard', 'api_key', 'platform_mcp', 'project_assistant', or 'unknown' when no surface was identifiable. Always present.")
	})
	Attribute("acting_client_id", String, func() {
		Description("The registered OAuth client the call authenticated as, when it had one. Absent for calls that carried no OAuth client.")
	})
	Attribute("category", String, func() {
		Description("What kind of event the entry records: 'configuration' for a change to the platform's configuration, 'security' for machine access and other security-relevant activity that is not a configuration decision. Always present in responses; optional in the schema so clients built against it still read responses from servers that predate it.")
		Enum("configuration", "security")
	})

	Attribute("subject_id", String)
	Attribute("subject_type", String)
	Attribute("subject_display_name", String)
	Attribute("subject_slug", String)

	Attribute("before_snapshot", Any, func() {
		Meta("struct:field:type", "json.RawMessage", "encoding/json")
	})
	Attribute("after_snapshot", Any, func() {
		Meta("struct:field:type", "json.RawMessage", "encoding/json")
	})

	Attribute("metadata", MapOf(String, Any))

	Attribute("created_at", String, func() {
		Description("The creation date of the audit log.")
		Format(FormatDateTime)
	})
})

var ListAuditLogsForm = Type("ListAuditLogsForm", func() {
	Attribute("cursor", String, func() {
		Description("The cursor for paginating through audit logs.")
	})
	Attribute("project_slug", String, func() {
		Description("Project slug to filter audit logs to a specific project. A credential bound to one project defaults to it and cannot name another.")
	})
	Attribute("actor_id", String, func() {
		Description("Actor ID to filter audit logs to a specific actor.")
	})
	Attribute("action", String, func() {
		Description("Action to filter audit logs to a specific action.")
	})
	Attribute("subject_type", String, func() {
		Description("Subject type to filter audit logs to a specific kind of subject. When omitted, assistant activity events are excluded; pass 'assistant' to list them.")
	})
	Attribute("subject_id", String, func() {
		Description("Subject ID to filter audit logs to a specific subject (e.g. a single assistant).")
	})
	Attribute("subject_ids", ArrayOf(String), func() {
		Description("Subject IDs to filter audit logs to a set of subjects at once, e.g. a resource together with the child resources whose events name the child as the subject. Matches any listed subject of any subject type, except that assistant activity events stay excluded unless subject_type is 'assistant'; combine with subject_type to pin the kind. Blank entries are ignored.")
		MaxLength(200)
	})
	Attribute("acting_surface", String, func() {
		Description("Acting surface to filter audit logs to changes made through one surface, e.g. 'platform_mcp' to review agent-driven activity alone.")
	})
	Attribute("from", String, func() {
		Description("Inclusive start of the window to list changes from. Omit for the whole history.")
		Format(FormatDateTime)
	})
	Attribute("to", String, func() {
		Description("Exclusive end of the window to list changes from. Omit for the whole history.")
		Format(FormatDateTime)
	})
	Attribute("category", String, func() {
		Description("Category of entries to list: 'configuration' (the default) for changes to the platform's configuration, or 'security' for machine access and other security-relevant activity such as workloads admitting themselves.")
		Enum("configuration", "security")
		Default("configuration")
	})
	Attribute("origin", String, func() {
		Description("Who initiated the entries to list: 'user' for changes initiated by a person, API key, agent or assistant, or 'system' for changes Speakeasy made on its own, such as background jobs. Omit for both.")
		Enum("user", "system")
	})
})

var ListAuditLogsResult = Type("ListAuditLogsResult", func() {
	Required("logs")
	Attribute("logs", ArrayOf(AuditLog), "List of audit logs")
	Attribute("next_cursor", String, func() {
		Description("The cursor to be used for the next page of results.")
	})
})

var AuditLogFacetOption = Type("AuditLogFacetOption", func() {
	Attribute("value", String, "The facet value used for filtering")
	Attribute("display_name", String, "The display label shown for the facet value")
	Attribute("count", Int64, "The number of audit logs for this facet value")

	Required("value", "display_name", "count")
})

var ListAuditLogFacetsForm = Type("ListAuditLogFacetsForm", func() {
	Attribute("project_slug", String, func() {
		Description("Project slug to filter facet values to a specific project. A credential bound to one project defaults to it and cannot name another.")
	})
	Attribute("category", String, func() {
		Description("Category of entries to compute facet values from, matching the list being filtered. Defaults to 'configuration'.")
		Enum("configuration", "security")
		Default("configuration")
	})
	Attribute("origin", String, func() {
		Description("Who initiated the entries to compute facet values from, matching the list being filtered: 'user' for changes initiated by a person, API key, agent or assistant, or 'system' for changes Speakeasy made on its own, such as background jobs. Omit for both.")
		Enum("user", "system")
	})
})

var ListAuditLogFacetsResult = Type("ListAuditLogFacetsResult", func() {
	Required("actors", "actions", "surfaces")
	Attribute("actors", ArrayOf(AuditLogFacetOption), "Available actor facets")
	Attribute("actions", ArrayOf(AuditLogFacetOption), "Available action facets")
	Attribute("surfaces", ArrayOf(AuditLogFacetOption), "Available acting surface facets")
})
