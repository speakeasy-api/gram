package mcpconnectionhealth

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

var Outcome = Type("ConnectionOutcome", String, func() {
	Description("How an attempt ended. didnt_finish has no final step past the live window; in_progress is still inside it.")
	Enum("connected", "failed", "blocked", "declined", "didnt_finish", "in_progress")
	Meta("openapi:extension:x-speakeasy-name-override", "ConnectionOutcome")
})

var StepGroup = Type("ConnectionStepGroup", String, func() {
	Description("The plain step an attempt ended or stopped at.")
	Enum("connect", "sign_in", "service_sign_in", "sign_in_renewal", "service_renewal", "listing_tools", "request", "other")
	Meta("openapi:extension:x-speakeasy-name-override", "ConnectionStepGroup")
})

var FailureSource = Type("ConnectionFailureSource", String, func() {
	Description("The party that returned a failure.")
	Enum("service", "server", "app", "identity_provider", "speakeasy_setting", "speakeasy")
	Meta("openapi:extension:x-speakeasy-name-override", "ConnectionFailureSource")
})

var ViewerScope = Type("ConnectionViewerScope", String, func() {
	Description("all when the caller reads every member's attempts within the request's scope (the project, or the server the request names), own when only their own.")
	Enum("all", "own")
	Meta("openapi:extension:x-speakeasy-name-override", "ConnectionViewerScope")
})

var _ = Service("mcpConnectionHealth", func() {
	Description("Read MCP connection attempts, sign-in activity, sessions and suspected problems for one MCP sign-in in a project, and a project's suspected problems across its MCP sign-ins.")
	Security(security.Session, security.ProjectSlug)
	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()

	Method("listAttempts", func() {
		Description("List connection attempts for a provider, newest first. Repeats of the same failure fold into one row.")
		Payload(func() {
			Extend(AttemptQuery)
			Attribute("cursor", String, "Opaque cursor from next_cursor.")
			Attribute("limit", Int, "Page size, default 50, at most 100.", func() {
				Minimum(1)
				Maximum(100)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(ListAttemptsResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.listAttempts")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "listMcpConnectionAttempts")
		Meta("openapi:extension:x-speakeasy-name-override", "listAttempts")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpConnectionAttempts"}`)
	})

	Method("getAttemptCounts", func() {
		Description("Count connection attempts for a provider: the total and the count for each filter value.")
		Payload(func() {
			Extend(AttemptQuery)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(AttemptCountsResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.getAttemptCounts")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "getMcpConnectionAttemptCounts")
		Meta("openapi:extension:x-speakeasy-name-override", "getAttemptCounts")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpConnectionAttemptCounts"}`)
	})

	Method("getAttempt", func() {
		Description("Get one connection attempt by its reference.")
		Payload(func() {
			Attribute("reference", String, "The attempt reference a person was shown, or a row id from listAttempts. Any string; one that matches nothing is not found.")
			Required("reference")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(GetAttemptResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.getAttempt")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "getMcpConnectionAttempt")
		Meta("openapi:extension:x-speakeasy-name-override", "getAttempt")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpConnectionAttempt"}`)
	})

	Method("getSignInSummary", func() {
		Description("Count sign-ins and renewals through a provider per time bucket, split by whether they succeeded.")
		Payload(func() {
			Extend(RangeQuery)
			Attribute("bucket", String, "Bucket size. Defaults to hour for ranges up to 48 hours, otherwise day.", func() {
				Enum("hour", "six_hours", "day")
			})
			Attribute("steps", ArrayOf(StepGroup), "Count only attempts that ended at these steps, as the Connection Logs step filter does. Absent: sign_in, service_sign_in, sign_in_renewal and service_renewal. Steps outside these four count nothing. In-progress attempts are never counted.", func() { MaxLength(50) })
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(SignInSummaryResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.getSignInSummary")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "getMcpSignInSummary")
		Meta("openapi:extension:x-speakeasy-name-override", "getSignInSummary")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpSignInSummary"}`)
	})

	Method("getSessionActivity", func() {
		Description("Count a provider's active sessions per day and report the average session length.")
		Payload(func() {
			Attribute("user_session_issuer_id", String, "The MCP authentication provider.", func() {
				Format(FormatUUID)
			})
			Attribute("from", String, "Inclusive start.", func() { Format(FormatDateTime) })
			Attribute("to", String, "Exclusive end.", func() { Format(FormatDateTime) })
			Required("user_session_issuer_id", "from", "to")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(SessionActivityResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.getSessionActivity")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "getMcpSessionActivity")
		Meta("openapi:extension:x-speakeasy-name-override", "getSessionActivity")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpSessionActivity"}`)
	})

	Method("listDeniedClients", func() {
		Description("List apps refused at sign-in through a provider, with the reason and the last time.")
		Payload(func() {
			Extend(RangeQuery)
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(DeniedClientsResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.listDeniedClients")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "listMcpDeniedClients")
		Meta("openapi:extension:x-speakeasy-name-override", "listDeniedClients")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpDeniedClients"}`)
	})

	Method("listSuspectedProblems", func() {
		Description("List suspected problems for a provider: 2 or more people who cannot connect now and failed the same way on one MCP server, one service or one app version, or one person failing for 24 hours. A missing or unusable account connection to a server counts only for 2 or more people on one server whose calls there worked in the 7 days before. Only failures on the provider's servers, gateways and authorization server count. Empty without mcp:write on every server of the project or log:read.")
		// The suspected problem reads answer 503 when a read runs out of time or is over its limits.
		Error(string(oops.CodeUnavailable), func() {
			Description(oops.CodeUnavailable.UserMessage())
			Fault()
		})
		Payload(func() {
			Attribute("user_session_issuer_id", String, "The MCP authentication provider.", func() {
				Format(FormatUUID)
			})
			Attribute("server_id", String, "Keep problems with people on this server, gateway or toolset.", func() {
				Format(FormatUUID)
			})
			Attribute("part", ProblemPart, "Keep problems with this part of the connection.")
			Required("user_session_issuer_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(ListSuspectedProblemsResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.listSuspectedProblems")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeUnavailable), StatusServiceUnavailable, func() {
				ContentType("application/json")
			})
		})
		Meta("openapi:operationId", "listMcpSuspectedProblems")
		Meta("openapi:extension:x-speakeasy-name-override", "listSuspectedProblems")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpSuspectedProblems"}`)
	})

	Method("getSuspectedProblem", func() {
		Description("Get one suspected problem of a provider by id. Not found once it has cleared, or without mcp:write on every server of the project or log:read.")
		// The suspected problem reads answer 503 when a read runs out of time or is over its limits.
		Error(string(oops.CodeUnavailable), func() {
			Description(oops.CodeUnavailable.UserMessage())
			Fault()
		})
		Payload(func() {
			Attribute("user_session_issuer_id", String, "The MCP authentication provider.", func() {
				Format(FormatUUID)
			})
			Attribute("id", String, "The problem id from listSuspectedProblems.")
			Attribute("server_id", String, "Read the problem as listed for this server, gateway or toolset.", func() {
				Format(FormatUUID)
			})
			Required("user_session_issuer_id", "id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(GetSuspectedProblemResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.getSuspectedProblem")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeUnavailable), StatusServiceUnavailable, func() {
				ContentType("application/json")
			})
		})
		Meta("openapi:operationId", "getMcpSuspectedProblem")
		Meta("openapi:extension:x-speakeasy-name-override", "getSuspectedProblem")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpSuspectedProblem"}`)
	})

	Method("listProjectSuspectedProblems", func() {
		Description("List the project's suspected problems across all its MCP sign-ins, grouped and counted from this project's failures only, in the same order as one MCP sign-in's list. A problem names an MCP sign-in, and an MCP server, only when that page lists the same problem. A member without mcp:write on every server of the project or log:read gets an empty list. API keys and impersonation sessions outside the demo organization get 403.")
		// The suspected problem reads answer 503 when a read runs out of time or is over its limits.
		Error(string(oops.CodeUnavailable), func() {
			Description(oops.CodeUnavailable.UserMessage())
			Fault()
		})
		Payload(func() {
			Attribute("limit", Int, "Return at most this many problems, default 100.", func() {
				Minimum(1)
				Maximum(100)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})
		Result(ListProjectSuspectedProblemsResult)
		HTTP(func() {
			POST("/rpc/mcpConnectionHealth.listProjectSuspectedProblems")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
			Response(string(oops.CodeUnavailable), StatusServiceUnavailable, func() {
				ContentType("application/json")
			})
		})
		Meta("openapi:operationId", "listMcpProjectSuspectedProblems")
		Meta("openapi:extension:x-speakeasy-name-override", "listProjectSuspectedProblems")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "McpProjectSuspectedProblems"}`)
	})
})

var RangeQuery = Type("ConnectionHealthRangeQuery", func() {
	Attribute("user_session_issuer_id", String, "The MCP authentication provider.", func() {
		Format(FormatUUID)
	})
	Attribute("server_id", String, "Limit to one server, gateway or toolset.", func() {
		Format(FormatUUID)
	})
	Attribute("from", String, "Inclusive start of attempt start times, at most 30 days ago.", func() { Format(FormatDateTime) })
	Attribute("to", String, "Exclusive end of attempt start times.", func() { Format(FormatDateTime) })
	Required("user_session_issuer_id", "from", "to")
})

var AttemptQuery = Type("ConnectionAttemptQuery", func() {
	Extend(RangeQuery)
	Attribute("filters", AttemptFilters)
})

var AttemptFilters = Type("ConnectionAttemptFilters", func() {
	Description("Values within one filter are alternatives. Filters combine.")
	Attribute("outcomes", ArrayOf(Outcome), func() { MaxLength(50) })
	Attribute("steps", ArrayOf(StepGroup), func() { MaxLength(50) })
	Attribute("server_ids", ArrayOf(String), "Server, gateway or toolset ids.", func() { MaxLength(50) })
	Attribute("member_ids", ArrayOf(String), "Gateway member ids on the step that ended the attempt.", func() { MaxLength(50) })
	Attribute("people", ArrayOf(String), "Subject URNs.", func() { MaxLength(50) })
	Attribute("networks", ArrayOf(String), "Network keys.", func() { MaxLength(50) })
	Attribute("apps", ArrayOf(String), "App families. An empty string selects apps that are not on the list.", func() { MaxLength(50) })
	Attribute("app_versions", ArrayOf(String), "App family and version as family@version.", func() { MaxLength(50) })
	Attribute("reasons", ArrayOf(String), "Reason codes.", func() { MaxLength(50) })
	Attribute("services", ArrayOf(String), "Service hosts.", func() { MaxLength(50) })
})

var Person = Type("ConnectionPerson", func() {
	Attribute("subject_urn", String)
	Attribute("kind", String, func() { Enum("user", "agent", "apikey", "workload", "anonymous", "other") })
	Attribute("user_id", String)
	Attribute("name", String)
	Attribute("email", String, "Only on getAttempt.")
	Required("subject_urn", "kind")
})

var App = Type("ConnectionApp", func() {
	Attribute("family", String, "Client family, empty when the app is not on the list.")
	Attribute("name", String, "Display name, Unlisted app when the family is unknown.")
	Attribute("version", String)
	Attribute("app_key", String, "Catalog host or kind of app.")
	Required("family", "name")
})

var ServerRef = Type("ConnectionServer", func() {
	Attribute("id", String)
	Attribute("kind", String, func() { Enum("mcp", "gateway", "toolset", "authorization_server", "none") })
	Attribute("name", String)
	Required("id", "kind")
})

var Network = Type("ConnectionNetwork", func() {
	Attribute("key", String, "Opaque per-organization network key, the filter value.")
	Attribute("label", String, "Short label for display.")
	Required("key", "label")
})

var AttemptRow = Type("ConnectionAttemptRow", func() {
	Attribute("id", String, "Reference of the newest attempt in the row.")
	Attribute("time", String, "When the newest attempt ended or last moved.", func() { Format(FormatDateTime) })
	Attribute("first_started_at", String, "Earliest attempt start in the row.", func() { Format(FormatDateTime) })
	Attribute("count", Int64, "Attempts this row stands for.")
	Attribute("outcome", Outcome)
	Attribute("step", StepGroup)
	Attribute("reason", String)
	Attribute("message", String, "What happened, in one sentence for an administrator.")
	Attribute("technical_message", String, "A precise technical fact about the reason, when every cause of it shares one.")
	Attribute("source", FailureSource)
	Attribute("person", Person)
	Attribute("network", Network)
	Attribute("app", App)
	Attribute("server", ServerRef)
	Attribute("member", ServerRef)
	Attribute("service", String)
	Required("id", "time", "first_started_at", "count", "outcome", "step", "app")
})

var AttemptStep = Type("ConnectionAttemptStep", func() {
	Attribute("at", String, func() { Format(FormatDateTime) })
	Attribute("step", StepGroup)
	Attribute("stored_step", String)
	Attribute("result", String)
	Attribute("final", Boolean)
	Attribute("reason", String)
	Attribute("message", String, "What happened, in one sentence for an administrator.")
	Attribute("technical_message", String, "A precise technical fact about the reason, when every cause of it shares one.")
	Attribute("member", ServerRef)
	Attribute("service", String)
	Required("at", "step", "stored_step", "result", "final")
})

var AttemptContext = Type("ConnectionAttemptContext", func() {
	Attribute("grant_type", String)
	Attribute("sub_reason", String)
	Attribute("retries", Int64)
	Required("retries")
})

var SignInProvider = Type("ConnectionSignInProvider", func() {
	Attribute("id", String)
	Attribute("name", String, "Display name, else the issuer URL without its scheme.")
	Required("id", "name")
})

var AttemptDetail = Type("ConnectionAttemptDetail", func() {
	Extend(AttemptRow)
	Attribute("started_at", String, func() { Format(FormatDateTime) })
	Attribute("user_session_issuer_id", String)
	Attribute("sign_in_provider", SignInProvider, "The Authorization Server on the step that ended the attempt. Absent when that step names none, or the Authorization Server was removed.")
	Attribute("trace_id", String)
	Attribute("steps", ArrayOf(AttemptStep))
	Attribute("context", AttemptContext)
	Required("started_at", "steps", "context")
})

var loggingEnabled = func() {
	Attribute("logging_enabled", Boolean, "False when the organization has logging off. Nothing else is returned then.")
	Attribute("viewer_scope", ViewerScope)
	Attribute("people_hidden", Boolean, "True during support access: people are shown as numbered labels without names, ids or emails, networks are left out, and people and network filters are refused.")
}

var ListAttemptsResult = Type("ListConnectionAttemptsResult", func() {
	loggingEnabled()
	Attribute("attempts", ArrayOf(AttemptRow))
	Attribute("next_cursor", String)
	Required("logging_enabled", "viewer_scope")
})

var FacetValue = Type("ConnectionFacetValue", func() {
	Attribute("value", String)
	Attribute("label", String)
	Attribute("attempts", Int64)
	Required("value", "attempts")
})

var Facets = Type("ConnectionAttemptFacets", func() {
	Attribute("outcomes", ArrayOf(FacetValue))
	Attribute("steps", ArrayOf(FacetValue))
	Attribute("servers", ArrayOf(FacetValue))
	Attribute("members", ArrayOf(FacetValue))
	Attribute("people", ArrayOf(FacetValue))
	Attribute("networks", ArrayOf(FacetValue))
	Attribute("apps", ArrayOf(FacetValue))
	Attribute("app_versions", ArrayOf(FacetValue))
	Attribute("reasons", ArrayOf(FacetValue))
	Attribute("services", ArrayOf(FacetValue))
	Required("outcomes", "steps", "servers", "members", "people", "networks", "apps", "app_versions", "reasons", "services")
})

var AttemptCountsResult = Type("ConnectionAttemptCountsResult", func() {
	loggingEnabled()
	Attribute("total_attempts", Int64)
	Attribute("facets", Facets)
	Attribute("truncated", Boolean, "True when counts were cut at the server's cap.")
	Required("logging_enabled", "viewer_scope")
})

var GetAttemptResult = Type("GetConnectionAttemptResult", func() {
	loggingEnabled()
	Attribute("found", Boolean)
	Attribute("attempt", AttemptDetail)
	Required("logging_enabled", "viewer_scope")
})

var SignInCounts = Type("ConnectionSignInCounts", func() {
	Attribute("succeeded", Int64)
	Attribute("did_not", Int64)
	Required("succeeded", "did_not")
})

var SignInBucket = Type("ConnectionSignInBucket", func() {
	Attribute("start", String, func() { Format(FormatDateTime) })
	Attribute("sign_ins", SignInCounts)
	Attribute("renewals", SignInCounts)
	Required("start", "sign_ins", "renewals")
})

var SignInSummaryResult = Type("ConnectionSignInSummaryResult", func() {
	loggingEnabled()
	Attribute("bucket", String, func() { Enum("hour", "six_hours", "day") })
	Attribute("buckets", ArrayOf(SignInBucket))
	Required("logging_enabled", "viewer_scope")
})

var SessionDay = Type("ConnectionSessionDay", func() {
	Attribute("day", String, "UTC day, YYYY-MM-DD.")
	Attribute("active_sessions", Int64)
	Required("day", "active_sessions")
})

var SessionActivityResult = Type("ConnectionSessionActivityResult", func() {
	Attribute("days", ArrayOf(SessionDay))
	Attribute("active_now", Int64)
	Attribute("average_session_seconds", Int64, "Mean length of sessions that ended in the average window.")
	Attribute("average_window_from", String, "Start of the window the average covers: 30 days before now.", func() { Format(FormatDateTime) })
	Attribute("average_window_to", String, "End of the window the average covers: now.", func() { Format(FormatDateTime) })
	Attribute("configured_session_seconds", Int64)
	Required("days", "active_now", "configured_session_seconds", "average_window_from", "average_window_to")
})

var DeniedClient = Type("ConnectionDeniedClient", func() {
	Attribute("app", App)
	Attribute("reason", String)
	Attribute("message", String, "What happened, in one sentence for an administrator.")
	Attribute("technical_message", String, "A precise technical fact about the reason, when every cause of it shares one.")
	Attribute("attempts", Int64)
	Attribute("people", Int64)
	Attribute("networks", Int64)
	Attribute("last_at", String, func() { Format(FormatDateTime) })
	Required("app", "reason", "message", "attempts", "people", "networks", "last_at")
})

var DeniedClientsResult = Type("ConnectionDeniedClientsResult", func() {
	loggingEnabled()
	Attribute("clients", ArrayOf(DeniedClient))
	Required("logging_enabled", "viewer_scope")
})

var ProblemPart = Type("SuspectedProblemPart", String, func() {
	Description("speakeasy when the app's sign-in to Speakeasy fails; service when signing in to the service or the server answering fails.")
	Enum("speakeasy", "service")
	Meta("openapi:extension:x-speakeasy-name-override", "SuspectedProblemPart")
})

var ProblemRule = Type("SuspectedProblemRule", String, func() {
	Description("The rule a problem was listed by.")
	Enum("same_server", "same_service", "same_app_version", "one_person")
	Meta("openapi:extension:x-speakeasy-name-override", "SuspectedProblemRule")
})

var ProblemWhoFixes = Type("SuspectedProblemWhoFixes", String, func() {
	Description("Who has to fix it, unknown when that is not known.")
	Enum("person", "admin", "provider", "app", "speakeasy", "unknown")
	Meta("openapi:extension:x-speakeasy-name-override", "SuspectedProblemWhoFixes")
})

var ProblemStart = Type("SuspectedProblemStart", String, func() {
	Description("What a since time is. first_failure: when the failing started; the part was seen working just before it. earliest_seen: the earliest failure recorded; the failing may have started earlier, so it has lasted at least since then.")
	Enum("first_failure", "earliest_seen")
})

var ProblemScope = Type("SuspectedProblemScope", func() {
	Attribute("kind", String, func() { Enum("server", "service", "app_version", "person") })
	Attribute("id", String, "The server id, service host, family@version or subject URN.")
	Attribute("name", String, "The server's name, the service's host, the app's name and version, or the person's name.")
	Required("kind", "id", "name")
})

var ProblemFilters = Type("SuspectedProblemFilters", func() {
	Description("Connection Logs filters that show the problem's failed attempts.")
	Extend(AttemptFilters)
	Attribute("from", String, "Inclusive start of attempt start times.", func() { Format(FormatDateTime) })
	Required("from")
})

var Problem = Type("SuspectedProblem", func() {
	Attribute("id", String, "Stable for the same kind of failure on the same scope. It can change when the problem is regrouped.")
	Attribute("rule", ProblemRule)
	Attribute("part", ProblemPart)
	Attribute("who_fixes", ProblemWhoFixes)
	Attribute("scope", ProblemScope)
	Attribute("since", String, "When its earliest failure ended.", func() { Format(FormatDateTime) })
	Attribute("since_start", ProblemStart, "Whether since is when it started, or only the earliest time it is known to have been failing.")
	Attribute("last_failed_at", String, func() { Format(FormatDateTime) })
	Attribute("people_count", Int64)
	Attribute("people_on_server_count", Int64, "People failing on the server asked for. Only with server_id.")
	Attribute("headline", String, "Who cannot do what, in plain words.")
	Attribute("fact", String, "What the data establishes about it, in plain words.")
	Attribute("filters", ProblemFilters)
	Required("id", "rule", "part", "scope", "since", "last_failed_at", "people_count", "headline", "fact", "filters")
})

var ProblemBucket = Type("SuspectedProblemBucket", func() {
	Attribute("start", String, func() { Format(FormatDateTime) })
	Attribute("attempts", Int64)
	Required("start", "attempts")
})

var ProblemMessage = Type("SuspectedProblemMessage", func() {
	Attribute("reason", String)
	Attribute("message", String, "What happened, in one sentence for the person.")
	Attribute("admin_message", String, "What happened, in one sentence for an administrator.")
	Attribute("attempts", Int64)
	Required("reason", "message", "attempts")
})

var ProblemPlace = Type("SuspectedProblemPlace", func() {
	Attribute("server", ServerRef)
	Attribute("member", ServerRef)
	Required("server")
})

var ProblemPerson = Type("SuspectedProblemPerson", func() {
	Description("One person in the problem, with up to 5 of the apps and servers they fail on.")
	Attribute("person", Person)
	Attribute("apps", ArrayOf(App), "At most 5.")
	Attribute("apps_total", Int64, "Apps before the cap.")
	Attribute("servers", ArrayOf(ProblemPlace), "At most 5.")
	Attribute("servers_total", Int64, "Servers before the cap.")
	Attribute("attempts", Int64)
	Attribute("first_failed_at", String, func() { Format(FormatDateTime) })
	Attribute("first_failed_start", ProblemStart, "Whether first_failed_at is when the person started failing, or only the earliest time it is known.")
	Required("person", "apps", "apps_total", "servers", "servers_total", "attempts", "first_failed_at")
})

var ProblemServer = Type("SuspectedProblemServer", func() {
	Attribute("server", ServerRef)
	Attribute("member", ServerRef)
	Attribute("attempts", Int64)
	Required("server", "attempts")
})

var ProblemDetail = Type("SuspectedProblemDetail", func() {
	Extend(Problem)
	Attribute("source", FailureSource, "Who returned the failures, when all agree.")
	Attribute("failed_per_10_minutes", ArrayOf(ProblemBucket), "Failed attempts per 10 minutes over at most the last 24 hours.")
	Attribute("last_connected_at", String, "The latest time any of its people last had the broken part working, when known.", func() { Format(FormatDateTime) })
	Attribute("other_failures_on_service", Int64, "People failing on the same scope who are not in this problem.")
	Attribute("messages", ArrayOf(ProblemMessage))
	Attribute("people", ArrayOf(ProblemPerson), "At most 50 people, earliest failure first.")
	Attribute("people_total", Int64, "Distinct people in the problem.")
	Attribute("servers", ArrayOf(ProblemServer), "At most 50, most attempts first.")
	Attribute("servers_total", Int64, "Servers before the cap.")
	Attribute("as_of", String, "When the problem was read: the end of the chart, the message counts and the Connection Logs links.", func() { Format(FormatDateTime) })
	Attribute("counts_widened", Boolean, "True when a filter list was too long to send and was left out, so the chart, messages and filters may include unrelated failures.")
	Attribute("stopped_connections", Boolean, "True when the problem is people's own account connections to one server that had worked in the 7 days before and stopped: the fact, not a single message, says what was found.")
	Attribute("server_count", Int64, "Distinct MCP servers, gateways and toolsets its failures reached, a gateway member counted as its MCP server. Missing when some failure reached none.")
	Attribute("server_link", ProblemServerPage, "The one MCP server every failure reached, directly or through a gateway: set only when server_count is 1, it is a live MCP server and the caller may open its page.")
	Required("failed_per_10_minutes", "other_failures_on_service", "messages", "people", "people_total", "servers", "servers_total", "as_of", "counts_widened", "stopped_connections")
})

var ListSuspectedProblemsResult = Type("ListSuspectedProblemsResult", func() {
	loggingEnabled()
	Attribute("problems", ArrayOf(Problem), "At most 100. Problems each person fixes themselves come last; most people first within each group.")
	Attribute("problems_total", Int64, "Problems before the cap.")
	Required("logging_enabled", "viewer_scope", "problems", "problems_total")
})

var ProblemServerPage = Type("SuspectedProblemServerPage", func() {
	Description("An MCP server whose page the caller may open.")
	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("slug", String, "Missing when the MCP server has none.")
	Attribute("name", String, "Missing when the MCP server has no name or slug.")
	Required("id")
})

var ProblemServerLink = Type("SuspectedProblemServerLink", func() {
	Description("An MCP server whose Sessions tab lists the problem.")
	Attribute("id", String, func() { Format(FormatUUID) })
	Attribute("slug", String, "Missing when the MCP server has none.")
	Attribute("name", String, "Missing when the MCP server has no name or slug.")
	Required("id")
})

var ProjectProblem = Type("ProjectSuspectedProblem", func() {
	Extend(Problem)
	Attribute("user_session_issuer_id", String, "The MCP sign-in whose list has this problem: set only when every failure in it belongs to that one MCP sign-in, so its Overview or Connection Logs show the same problem.", func() {
		Format(FormatUUID)
	})
	Attribute("server", ProblemServerLink, "The MCP server whose Sessions tab lists this problem: set only when every failure in it was on that one MCP server, reached directly, and it is on the MCP sign-in above.")
})

var ListProjectSuspectedProblemsResult = Type("ListProjectSuspectedProblemsResult", func() {
	loggingEnabled()
	Attribute("problems", ArrayOf(ProjectProblem), "Problems each person fixes themselves come last; most people first within each group.")
	Attribute("problems_total", Int64, "Problems before the limit.")
	Required("logging_enabled", "viewer_scope", "problems", "problems_total")
})

var GetSuspectedProblemResult = Type("GetSuspectedProblemResult", func() {
	loggingEnabled()
	Attribute("found", Boolean)
	Attribute("problem", ProblemDetail)
	Required("logging_enabled", "viewer_scope", "found")
})
