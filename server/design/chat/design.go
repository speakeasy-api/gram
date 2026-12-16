package toolsets

import (
	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	. "goa.design/goa/v3/dsl"
)

var _ = Service("chat", func() {
	Description("Managed chats for gram AI consumers.")

	Security(security.Session, security.ProjectSlug)
	Security(security.ChatSessionsToken)

	shared.DeclareErrorResponses()

	Method("listChats", func() {
		Description("List all chats for a project")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			Attribute("search", String, "Search query (searches chat ID, user ID, user name, and title)")
			Attribute("external_user_id", String, "Filter by external user ID")
			Attribute("user_id", String, "Filter by Speakeasy user ID")
			Attribute("source", String, "Filter by agent source. Comma-separated list of exact source values (e.g. 'claude-code,Codex,playground') matched against each session's inferred source; empty for no filter. Use chat.listSources to discover the available values.")
			Attribute("assistant_id", String, "Filter to chats produced by this assistant", func() {
				Format(FormatUUID)
			})
			Attribute("agent_id", String, "Filter to chats produced by this agent (the agent principal recorded on the session at capture)", func() {
				Format(FormatUUID)
			})
			Attribute("source_kind", String, "When set with assistant_id, list only that assistant's threads whose source_kind matches this value (e.g. 'setup' for onboarding threads). Empty for no filter.")
			Attribute("exclude_source_kind", String, "When set with assistant_id, exclude that assistant's threads whose source_kind matches this value (e.g. 'setup' to hide onboarding threads from runtime views). Empty for no filter.")
			Attribute("has_risk", String, "Filter by whether chat has risk findings: 'true', 'false', or empty for no filter.", func() {
				Enum("", "true", "false")
			})
			Attribute("account_type", String, "Filter by AI account type: 'team', 'personal', or empty for no filter.", func() {
				Enum("", "team", "personal")
			})
			Attribute("pinned", String, "Filter by pinned state: 'true' for pinned chats, 'false' for unpinned, or empty for no filter.", func() {
				Enum("", "true", "false")
			})
			Attribute("min_risk_score", Int, "Filter to chats with at least this many active risk findings (inclusive). Omit or pass 0 for no threshold.", func() {
				Minimum(0)
			})
			Attribute("from", String, "Filter chats last active after this timestamp (ISO 8601)", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Filter chats last active before this timestamp (ISO 8601)", func() {
				Format(FormatDateTime)
			})
			Attribute("limit", Int, "Number of results per page", func() {
				Default(50)
				Minimum(1)
				Maximum(100)
			})
			Attribute("offset", Int, "Pagination offset", func() {
				Default(0)
				Minimum(0)
			})
			Attribute("sort_by", String, "Field to sort by", func() {
				Enum("last_message_timestamp", "num_messages")
				Default("last_message_timestamp")
			})
			Attribute("sort_order", String, "Sort order", func() {
				Enum("asc", "desc")
				Default("desc")
			})
			Attribute("pinned_first", Boolean, "List pinned chats before unpinned ones, then apply sort_by and sort_order within each group", func() {
				Default(false)
			})
		})

		Result(ListChatsResult)

		HTTP(func() {
			GET("/rpc/chat.list")
			Param("search")
			Param("external_user_id")
			Param("user_id")
			Param("source")
			Param("assistant_id")
			Param("agent_id")
			Param("source_kind")
			Param("exclude_source_kind")
			Param("has_risk")
			Param("account_type")
			Param("pinned")
			Param("min_risk_score")
			Param("from")
			Param("to")
			Param("limit")
			Param("offset")
			Param("sort_by")
			Param("sort_order")
			Param("pinned_first")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listChats")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListChats", "type": "query"}`)
	})

	Method("getAssistantSessionSummary", func() {
		Security(security.Session, security.ProjectSlug)
		Description("Get assistant session activity totals for a time range.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("assistant_id", String, "The assistant whose activity to summarize", func() {
				Format(FormatUUID)
			})
			Attribute("from", String, "Start of the activity range (ISO 8601)", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "End of the activity range (ISO 8601)", func() {
				Format(FormatDateTime)
			})
			Required("assistant_id", "from", "to")
		})

		Result(AssistantSessionSummary)

		HTTP(func() {
			GET("/rpc/chat.getAssistantSessionSummary")
			Param("assistant_id")
			Param("from")
			Param("to")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getAssistantSessionSummary")
		Meta("openapi:extension:x-speakeasy-name-override", "getAssistantSessionSummary")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "AssistantSessionSummary", "type": "query"}`)
	})

	Method("getWorkUnitsTrend", func() {
		Description("Aggregate work-units analysis results over time for the project: work done and cost/token efficiency per UTC day.")

		Security(security.Session, security.ProjectSlug)

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("from", String, "Start of the window (ISO 8601). Defaults to 30 days before `to`.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "End of the window (ISO 8601). Defaults to now.", func() {
				Format(FormatDateTime)
			})
		})

		Result(WorkUnitsTrendResult)

		HTTP(func() {
			GET("/rpc/chat.getWorkUnitsTrend")
			Param("from")
			Param("to")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getWorkUnitsTrend")
		Meta("openapi:extension:x-speakeasy-name-override", "getWorkUnitsTrend")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "WorkUnitsTrend", "type": "query"}`)
	})

	Method("loadChatOverview", func() {
		Security(security.Session, security.ProjectSlug)
		Security(security.ChatSessionsToken)
		Security(security.ByKey, security.ProjectSlug, func() { Scope("producer") })
		Description("Load authorized chat overview metadata by exact ID without reading messages or recording a transcript-open audit event.")
		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			security.ByKeyPayload()
			Attribute("id", String, "The ID of the chat")
			Required("id")
		})
		Result(ChatOverview)
		HTTP(func() {
			GET("/rpc/chat.loadOverview")
			Param("id")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})
		Meta("openapi:operationId", "loadChatOverview")
		Meta("openapi:extension:x-speakeasy-name-override", "loadOverview")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "LoadChatOverview", "type": "query"}`)
	})

	Method("loadChat", func() {
		// Reachable with a producer-scoped API key (in addition to a dashboard
		// session or chat-session token) so backend integrations can pull chat
		// transcripts programmatically without a browser session.
		Security(security.Session, security.ProjectSlug)
		Security(security.ChatSessionsToken)
		Security(security.ByKey, security.ProjectSlug, func() {
			Scope("producer")
		})

		Description("Load a chat by its ID. Messages within a generation are paginated by `seq` keyset: omit cursors to receive the newest page, pass `before_seq` to load older messages (scroll up) or `after_seq` to load newer ones (scroll down). Set `from_start` to receive the oldest page (the start of the thread) instead of the newest. Omit `generation` to receive the latest generation. Set `risk_only` to return only messages with risk findings plus a few messages of surrounding context per finding. Set `query` to instead return only messages whose text matches a search query plus surrounding context (mutually exclusive with `risk_only`); while `scan_has_more` is true, call again with `scan_cursor` for the next chunk of matches.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			security.ByKeyPayload()
			Attribute("id", String, "The ID of the chat")
			Attribute("generation", Int, "Generation to load. A generation is an immutable snapshot of the chat transcript: a new one is opened whenever the conversation is compacted or an earlier message is edited, while normal turns append to the current generation. Generations are numbered from 0 (oldest) up to `max_generation` (latest). Omit this attribute to receive the latest generation, or page through history by walking from `max_generation` down to 0.", func() {
				Minimum(0)
			})
			Attribute("limit", Int, "Maximum number of messages to return for this page.", func() {
				Default(50)
				Minimum(1)
				Maximum(200)
			})
			Attribute("before_seq", Int64, "Keyset cursor: return the page of messages with `seq` strictly less than this value (older messages). The returned `messages` are always ordered oldest to newest by `seq`, like every other response. Use the `seq` of the oldest message you currently hold to load the previous page. Ignored when `risk_only` is set. Mutually exclusive with `after_seq`; if both are supplied, `after_seq` takes precedence.", func() {
				Minimum(1)
			})
			Attribute("after_seq", Int64, "Keyset cursor: return the page of messages with `seq` strictly greater than this value (newer messages). The returned `messages` are always ordered oldest to newest by `seq`. Use the `seq` of the newest message you currently hold to load the next page. Ignored when `risk_only` is set. Mutually exclusive with `before_seq`; if both are supplied, `after_seq` takes precedence.", func() {
				Minimum(1)
			})
			Attribute("from_start", Boolean, "When true, return the oldest page of the generation (the start of the thread), ordered oldest to newest, with `has_more_before=false`. Page forward from there with `after_seq`. Ignored when `before_seq`, `after_seq`, or `risk_only` is set.", func() {
				Default(false)
			})
			Attribute("risk_only", Boolean, "When true, return only messages that have active risk findings, each padded with a fixed window of surrounding messages, grouped into contiguous segments (see `risk_segments`). The flagged messages themselves are marked with `is_risk` on each `ChatMessage` (surrounding context is `is_risk: false`). Cursors are ignored in this mode; expand a segment with a follow-up `before_seq`/`after_seq` request. Mutually exclusive with `query`.", func() {
				Default(false)
			})
			Attribute("query", String, "When set (and `risk_only` is false), return only messages whose text matches this query (case-insensitive substring over message text, tool names/arguments, and structured content), each padded with a fixed window of surrounding messages, grouped into contiguous segments (see `match_segments`). Cursors are ignored on the initial request; expand a segment with a follow-up `before_seq`/`after_seq` request. Mutually exclusive with `risk_only`.", func() {
				MinLength(1)
				MaxLength(200)
			})
			Attribute("scan_cursor", String, "Continues a chunked `query` search: pass the previous response's `next_scan_cursor` with the same `query` and `generation`. Ignored without `query`.", func() {
				MinLength(1)
				MaxLength(1024)
			})
			Required("id")
		})

		Result(Chat)

		HTTP(func() {
			GET("/rpc/chat.load")
			Param("id")
			Param("generation")
			Param("limit")
			Param("before_seq")
			Param("after_seq")
			Param("from_start")
			Param("risk_only")
			Param("query")
			Param("scan_cursor")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			security.ByKeyHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "loadChat")
		Meta("openapi:extension:x-speakeasy-name-override", "load")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "LoadChat"}`)
	})

	Method("generateTitle", func() {
		Description("Read or set a chat's title. Omit `title` to return the current/auto-generated title (titles are generated asynchronously after a completion). Provide `title` to set a manual title that auto-generation will never overwrite; provide an empty `title` to clear the manual title and re-enable auto-generation.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			Attribute("id", String, "The ID of the chat")
			Attribute("title", String, "When present, sets the chat's title manually (empty string resets to auto-generated). When omitted, the current title is returned without changes.", func() {
				MaxLength(200)
			})
			Required("id")
		})

		Result(func() {
			Attribute("title", String, "The current title after the operation (empty when reset to auto-generated)")
			Required("title")
		})

		HTTP(func() {
			POST("/rpc/chat.generateTitle")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "generateTitle")
		Meta("openapi:extension:x-speakeasy-name-override", "generateTitle")
	})

	Method("creditUsage", func() {
		// credit usage is counted at the organization level, no project slug is required.
		Security(security.Session)

		Description("Get the total number of chat credits and usage for the current billing period")

		Payload(func() {
			security.SessionPayload()
		})

		Result(func() {
			Attribute("credits_used", Float64, "The number of credits remaining")
			Attribute("monthly_credits", Int, "The number of monthly credits")
			Required("credits_used", "monthly_credits")
		})

		HTTP(func() {
			GET("/rpc/chat.creditUsage")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "creditUsage")
		Meta("openapi:extension:x-speakeasy-name-override", "creditUsage")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GetCreditUsage"}`)
	})

	Method("deleteChat", func() {
		Description("Soft-delete a chat by its ID")
		Security(security.Session, security.ProjectSlug)

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The ID of the chat to delete")
			Required("id")
		})

		HTTP(func() {
			DELETE("/rpc/chat.delete")
			Param("id")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "deleteChat")
		Meta("openapi:extension:x-speakeasy-name-override", "delete")
	})

	Method("setPinned", func() {
		Description("Pin or unpin a chat. Pinned chats surface in a dedicated section above recents on the chat page.")

		Security(security.Session, security.ProjectSlug)

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The ID of the chat to pin or unpin")
			Attribute("pinned", Boolean, "True to pin the chat, false to unpin it")
			Required("id", "pinned")
		})

		HTTP(func() {
			POST("/rpc/chat.setPinned")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "setChatPinned")
		Meta("openapi:extension:x-speakeasy-name-override", "setPinned")
	})

	Method("summarize", func() {
		Description("Generate or return a persisted LLM summary of a chat session transcript. When a summary already exists and regenerate is false, returns the cached summary without calling the model.")

		Security(security.Session, security.ProjectSlug)

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The ID of the chat to summarize", func() {
				Format(FormatUUID)
			})
			Attribute("regenerate", Boolean, "When true, regenerate and overwrite any existing summary. Defaults to false.", func() {
				Default(false)
			})
			Required("id")
		})

		Result(SummarizeChatResult)

		HTTP(func() {
			POST("/rpc/chat.summarize")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "summarizeChat")
		Meta("openapi:extension:x-speakeasy-name-override", "summarize")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SummarizeChat"}`)
	})

	Method("summarizeToolCall", func() {
		Description("Generate or return a persisted two-sentence summary of one tool call. Concurrent requests share the same cached result.")

		Security(security.Session, security.ProjectSlug)

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			Attribute("id", String, "The ID of the chat containing the tool call", func() { Format(FormatUUID) })
			Attribute("message_id", String, "The ID of the assistant message containing the tool call", func() { Format(FormatUUID) })
			Attribute("tool_call_id", String, "The provider-assigned ID of the tool call")
			Required("id", "message_id", "tool_call_id")
		})

		Result(SummarizeToolCallResult)

		HTTP(func() {
			POST("/rpc/chat.summarizeToolCall")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "summarizeToolCall")
		Meta("openapi:extension:x-speakeasy-name-override", "summarizeToolCall")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SummarizeToolCall"}`)
	})

	Method("submitFeedback", func() {
		Description("Submit user feedback for a chat (success/failure)")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			Attribute("id", String, "The ID of the chat")
			Attribute("feedback", String, "User feedback: success or failure", func() {
				Enum("success", "failure")
			})
			Required("id", "feedback")
		})

		Result(func() {
			Attribute("success", Boolean, "Whether the feedback was submitted successfully")
			Required("success")
		})

		HTTP(func() {
			POST("/rpc/chat.submitFeedback")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "submitFeedback")
		Meta("openapi:extension:x-speakeasy-name-override", "submitFeedback")
	})

	Method("listSources", func() {
		Description("List the distinct agent sources present in this project's chats, for populating the agent-type filter on the Agent Sessions page.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
		})

		Result(ListSourcesResult)

		HTTP(func() {
			GET("/rpc/chat.listSources")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listChatSources")
		Meta("openapi:extension:x-speakeasy-name-override", "listSources")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListChatSources", "type": "query"}`)
	})

	Method("countByUser", func() {
		Description("Count agent sessions per user for a time range. Uses the same population and visibility scoping as listChats, so each user's count matches listChats filtered to that user and the total matches the unfiltered listChats total.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			Attribute("from", String, "Count chats last active after this timestamp (ISO 8601)", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Count chats created before this timestamp (ISO 8601)", func() {
				Format(FormatDateTime)
			})
			Attribute("limit", Int, "Maximum number of users to return", func() {
				Default(10)
				Minimum(1)
				Maximum(100)
			})
		})

		Result(CountChatsByUserResult)

		HTTP(func() {
			GET("/rpc/chat.countByUser")
			Param("from")
			Param("to")
			Param("limit")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "countChatsByUser")
		Meta("openapi:extension:x-speakeasy-name-override", "countByUser")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CountChatsByUser", "type": "query"}`)
	})

	Method("listSessionLinks", func() {
		Description("List session-lineage links touching the given chats (session portability). A link records that a session was moved to another harness; the child side is present when the continuation's session id was known at move time. Returns every link where a requested chat is either the parent or the child, honoring the same visibility scoping as listChats.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ChatSessionsTokenPayload()
			Attribute("chat_ids", ArrayOf(String, func() {
				Format(FormatUUID)
			}), "Chat ids to resolve links for.", func() {
				MinLength(1)
				MaxLength(100)
			})
			Required("chat_ids")
		})

		Result(ListSessionLinksResult)

		HTTP(func() {
			GET("/rpc/chat.listSessionLinks")
			Param("chat_ids")
			security.SessionHeader()
			security.ProjectHeader()
			security.ChatSessionsTokenHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listChatSessionLinks")
		Meta("openapi:extension:x-speakeasy-name-override", "listSessionLinks")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListChatSessionLinks", "type": "query"}`)
	})
})

var WorkUnitsTrendBucket = Type("WorkUnitsTrendBucket", func() {
	Attribute("timestamp", String, func() {
		Description("Start of the UTC day this bucket covers.")
		Format(FormatDateTime)
	})
	Attribute("scored_sessions", Int, "Number of chat sessions scored by the work-units analysis in this bucket.")
	Attribute("work_units", Float64, "Total work units delivered across the bucket's scored sessions.")
	Attribute("total_cost", Float64, "Total cost in USD across the bucket's scored sessions.")
	Attribute("total_tokens", Int64, "Total tokens across the bucket's scored sessions.")
	Attribute("cost_per_unit", Float64, "Cost per unit of work. Absent when the bucket has no positive work or no cost telemetry.")
	Attribute("tokens_per_unit", Float64, "Tokens per unit of work. Absent when the bucket has no positive work or no token telemetry.")

	Required("timestamp", "scored_sessions", "work_units", "total_cost", "total_tokens")
})

var WorkUnitsTrendResult = Type("WorkUnitsTrendResult", func() {
	Attribute("scores_available", Boolean, "Whether any work-units scores exist in the window. False for organizations without work-units analysis.")
	Attribute("buckets", ArrayOf(WorkUnitsTrendBucket), "One bucket per UTC day in the window, oldest first, zero-filled for days without scores.")

	Required("scores_available", "buckets")
})

var ChatSessionLink = Type("ChatSessionLink", func() {
	Attribute("parent_chat_id", String, "Chat id of the parent session in this relationship. Absent when the caller's visibility scope cannot read the parent — a masked end exposes no identity, matching parent_captured.", func() {
		Format(FormatUUID)
	})
	Attribute("child_chat_id", String, "Chat id of the child session in this relationship. Absent when its session id was unknowable when the relationship was recorded (e.g. Cursor mints ids server-side) — or when the caller's visibility scope cannot read the child, which is deliberately indistinguishable.", func() {
		Format(FormatUUID)
	})
	Attribute("parent_title", String, "Title of the parent chat, when it has been captured and titled and the caller's visibility scope can read it.")
	Attribute("child_title", String, "Title of the child chat, when it has been captured and titled and the caller's visibility scope can read it.")
	Attribute("parent_captured", Boolean, "Whether the parent exists as a captured chat the caller can read, i.e. whether the parent side is navigable.")
	Attribute("child_captured", Boolean, "Whether the continuation exists as a captured chat the caller can read, i.e. whether the child side is navigable.")
	Attribute("kind", String, "Link kind: move for continuations, recall for recalled context, or subagent for a helper session.")
	Attribute("target_harness", String, "Harness the session was moved to (e.g. cursor, codex, claude-code).")
	Attribute("source_surface", String, "Harness the session originated in, when known.")
	Attribute("actor_email", String, "Email of the person who initiated the move, when known.")
	Attribute("device_hostname", String, "Hostname of the machine the move happened on, when known.")
	Attribute("created_at", String, func() {
		Description("When the move was recorded.")
		Format(FormatDateTime)
	})
	Required("parent_captured", "child_captured", "kind", "target_harness", "created_at")
})

var ListSessionLinksResult = Type("ListSessionLinksResult", func() {
	Attribute("links", ArrayOf(ChatSessionLink), "Links touching the requested chats, newest first.")
	Required("links")
})

var ListSourcesResult = Type("ListSourcesResult", func() {
	Attribute("sources", ArrayOf(String), "The distinct agent sources present in this project's chats (raw source strings such as 'claude-code', 'Codex', 'playground').")
	Required("sources")
})

var ChatUserSessionCount = Type("ChatUserSessionCount", func() {
	Attribute("user_id", String, "Speakeasy user ID. Empty for sessions with no Speakeasy user (external users, agent actors).")
	Attribute("email", String, "The user's email, empty when unknown")
	Attribute("display_name", String, "The user's display name, empty when unknown")
	Attribute("count", Int, "Number of sessions; equals the chat.list total when filtered to this user")
	Required("user_id", "email", "display_name", "count")
})

var CountChatsByUserResult = Type("CountChatsByUserResult", func() {
	Attribute("users", ArrayOf(ChatUserSessionCount), "Users ranked by session count, highest first, truncated to the requested limit")
	Attribute("total", Int, "Total sessions across all users; equals the unfiltered chat.list total for the same range")
	Required("users", "total")
})

var ListChatsResult = Type("ListChatsResult", func() {
	Attribute("chats", ArrayOf(ChatOverview), "The list of chats")
	Attribute("total", Int, "Total number of chats (before pagination)")
	Required("chats", "total")
})

var AssistantSessionSummary = Type("AssistantSessionSummary", func() {
	Attribute("sessions", Int64, "Number of sessions with activity in the range")
	Attribute("messages", Int64, "Number of messages created in the range")
	Attribute("total_tokens", Int64, "Tokens consumed in the range")
	Attribute("total_cost", Float64, "Cost in USD incurred in the range")
	Required("sessions", "messages", "total_tokens", "total_cost")
})

var SummarizeChatResult = Type("SummarizeChatResult", func() {
	Attribute("summary", String, "The session summary text")
	Attribute("summary_generated_at", String, func() {
		Description("When the summary was last generated.")
		Format(FormatDateTime)
	})
	Attribute("cached", Boolean, "True when an existing summary was returned without regenerating")
	Required("summary", "summary_generated_at", "cached")
})

var SummarizeToolCallResult = Type("SummarizeToolCallResult", func() {
	Attribute("summary", String, "A concise two-sentence description of the tool call and its effect")
	Attribute("impact", String, "Whether the tool call only read data or could change state", func() {
		Enum("read_only", "destructive")
	})
	Attribute("cached", Boolean, "True when a stored summary was returned without calling the model")
	Required("summary", "impact", "cached")
})

var ChatOverview = Type("ChatOverview", func() {
	Attribute("slack_team_id", String, "Observed Slack workspace associated with this session.")
	Attribute("slack_channel_id", String, "Observed Slack channel associated with this session.")
	Attribute("slack_channel_name", String, "Observed Slack channel name as reported by the captured envelope.")
	Attribute("participants", ArrayOf(ChatParticipant), "Distinct observed conversation participants across the session.")
	Attribute("id", String, "The ID of the chat")
	Attribute("title", String, "The title of the chat")
	Attribute("user_id", String, "The ID of the user who created the chat")
	Attribute("external_user_id", String, "The ID of the external user who created the chat")
	Attribute("assistant_id", String, "The ID of the assistant that produced this chat, if any")
	Attribute("assistant_name", String, "The name of the assistant that produced this chat, if any")
	Attribute("assistant_agent_id", String, "The ID of the agent the assistant acts as, when the assistant has a dedicated agent identity")
	Attribute("agent_id", String, "The ID of the agent that produced this session, recorded from the authenticated actor at capture. Set for sessions an agent drove directly, such as a channel session, which has no assistant record.")
	Attribute("agent_name", String, "The current name of the agent that produced this session. Absent when the agent has since been deleted, in which case agent_id is still reported.")
	Attribute("num_messages", Int, "The number of messages in the chat")
	Attribute("source", String, "The source of the chat: Elements, Playground, ClaudeCode (inferred from messages)")
	Attribute("originating_client", String, "The supported client that originated a chat routed through the source, when known")
	Attribute("litellm_proxied", Boolean, "True when the session's traffic was observed by the LiteLLM proxy, including sessions whose transcript is owned by the agent's own hook stream")
	Attribute("created_at", String, func() {
		Description("When the chat was created.")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("When the chat was last updated.")
		Format(FormatDateTime)
	})
	Attribute("total_input_tokens", Int64, "Total input tokens used in this chat")
	Attribute("total_output_tokens", Int64, "Total output tokens used in this chat")
	Attribute("total_tokens", Int64, "Total tokens (input + output) used in this chat")
	Attribute("total_cost", Float64, "Total cost in USD for this chat")
	Attribute("last_message_timestamp", String, func() {
		Description("When the last message in the chat was created.")
		Format(FormatDateTime)
	})
	Attribute("risk_findings_count", Int, "Number of risk findings recorded against messages in this chat (project-scoped, found=true). Only populated by endpoints that join risk data; absent elsewhere.")
	Attribute("work_units", Float64, "Work units of value delivered in this chat as judged by the work-units analysis. Absent unless the organization has work-units analysis enabled and this chat has been scored.")
	Attribute("account_type", String, "Account type that produced the chat ('team', 'personal', or empty), resolved from the linked AI account.")
	Attribute("account_email", String, "Email of the AI account that produced the chat, resolved from the linked AI account. May differ from the employee's work email (e.g. a personal account).")
	Attribute("pinned", Boolean, "True when the chat is pinned")
	Attribute("summary", String, "Persisted LLM summary of the session transcript, if one has been generated")
	Attribute("summary_generated_at", String, func() {
		Description("When the session summary was last generated.")
		Format(FormatDateTime)
	})

	Required("id", "title", "num_messages", "created_at", "updated_at", "last_message_timestamp")
})

var ChatParticipant = Type("ChatParticipant", func() {
	Attribute("provider", String, "Directory provider that identifies this conversation participant.")
	Attribute("provider_user_id", String, "Provider identity observed in the message envelope.")
	Attribute("provider_team_id", String, "Workspace resolved from the organization directory, when unambiguous.")
	Attribute("user_id", String, "Explicitly mapped Speakeasy person at capture time; this attribution grants no permissions.")
	Attribute("display_name", String, "Directory display name at capture time.")
	Required("provider", "provider_user_id")
})

var ChatSkillFinding = Type("ChatSkillFinding", func() {
	Attribute("skill_id", String, "The observed skill ID.")
	Attribute("skill_name", String, "Registry name of the observed skill.")
	Attribute("skill_version_id", String, "The observed skill version ID.")
	Attribute("rule_id", String, "The prompt injection rule that matched.")
	Attribute("description", String, "The scan finding for the observed version.")
	Attribute("confidence", Float64, "The detector's confidence in the finding.")
	Required("skill_id", "skill_name", "skill_version_id", "rule_id", "description", "confidence")
})

var Chat = Type("Chat", func() {
	Extend(ChatOverview)
	Attribute("skill_findings", ArrayOf(ChatSkillFinding), "Active prompt injection findings on observed skill versions on the initial dashboard page, when the viewer can read skills.")
	Attribute("skill_findings_unavailable", Boolean, "True when the session's skill findings could not be loaded.")
	Attribute("messages", ArrayOf(ChatMessage), "The list of messages in the chat for the returned generation, ordered oldest to newest by `seq`.")
	Attribute("content_parts", ArrayOf(ChatContentPart), "Non-turn content attached to this chat, such as prompt attachments.")
	Attribute("generation", Int, "The generation that this response's messages belong to. A generation is an immutable snapshot of the transcript; a new one is opened on compaction or message edits, while normal turns append to the current one.")
	Attribute("max_generation", Int, "The highest generation number present for this chat. To load the full history, walk from `max_generation` down to 0, requesting each generation in turn.")
	Attribute("has_more_before", Boolean, "Whether older messages exist before the first message in this page (within the returned generation). Load them with a `before_seq` cursor.")
	Attribute("has_more_after", Boolean, "Whether newer messages exist after the last message in this page (within the returned generation). Load them with an `after_seq` cursor.")
	Attribute("risk_segments", ArrayOf(RiskSegment), "Present only when `risk_only` was requested: contiguous runs of returned messages, each spanning a risk finding and its surrounding context. Use each segment's cursors to expand it.")
	Attribute("match_segments", ArrayOf(RiskSegment), "Present only when `query` was requested: contiguous runs of returned messages, each spanning one or more query matches and their surrounding context. Use each segment's cursors to expand it.")
	Attribute("scan_has_more", Boolean, "Present only when `query` was requested. In projects that keep encrypted transcripts a search scans the generation in chunks, one per request, and returns the matches of that chunk; true means part of the generation is still unscanned, so call again with `scan_cursor` set to `next_scan_cursor` and merge the results. False when the search is complete.")
	Attribute("next_scan_cursor", String, "Present when `scan_has_more` is true: pass it as `scan_cursor` to scan the next chunk.")
	Attribute("scanned_messages", Int64, "Present only when `query` was requested: how many messages of the generation the search has scanned so far, for progress against `totals.total`.")
	Attribute("agent_usage", AgentUsage, "Agent-specific usage enrichment for the chat, when available.")
	Attribute("totals", ChatTotals, "Whole-generation trace-entry totals for the returned generation. Because messages are paginated, callers must use these (not the length of `messages`) to render filter-bar counts.")
	Attribute("work_units_report", String, "Full work-units analysis verdict as JSON (per-task breakdown, rationales, and flags). Present only when `work_units` is present.")

	Required("messages", "content_parts", "generation", "max_generation", "has_more_before", "has_more_after")
})

var ChatContentPart = Type("ChatContentPart", func() {
	Attribute("id", String, "The ID of the content part.")
	Attribute("kind", String, "The content kind, such as prompt_attachment.")
	Attribute("content", String, "The text content.")
	Attribute("parent_chat_message_id", String, "The chat message this content hangs off, when resolved.")
	Attribute("metadata", Any, "Sparse metadata for the content kind.", func() {
		Meta("struct:field:type", "json.RawMessage", "encoding/json")
	})
	Attribute("is_risk", Boolean, "Whether this content part has an active risk finding.")
	Attribute("created_at", String, func() {
		Description("When the content part was created.")
		Format(FormatDateTime)
	})

	Required("id", "kind", "content", "is_risk", "created_at")
})

var ChatTotals = Type("ChatTotals", func() {
	Description("Trace-entry counts across the entire returned generation, independent of pagination. Each message maps to exactly one entry: a message carrying tool calls counts as a tool call regardless of role, otherwise the role decides.")
	Attribute("total", Int64, "Total trace entries in the generation (sum of the four entry-type counts; the `of N entries` denominator).")
	Attribute("user_messages", Int64, "Number of user messages in the generation.")
	Attribute("assistant_messages", Int64, "Number of assistant messages (without tool calls) in the generation.")
	Attribute("tool_calls", Int64, "Number of messages carrying tool calls in the generation.")
	Attribute("tool_results", Int64, "Number of tool-result messages in the generation.")
	Attribute("risk_only", Int64, "Number of messages with an active (found, non-suppressed) risk finding in the generation.")

	Required("total", "user_messages", "assistant_messages", "tool_calls", "tool_results", "risk_only")
})

var RiskSegment = Type("RiskSegment", func() {
	Description("A contiguous run of messages in a windowed view (`risk_only` via `risk_segments`, or `query` via `match_segments`), covering one or more matches plus their surrounding context. Messages for a segment are the entries of `Chat.messages` whose `seq` falls within `[first_seq, last_seq]`.")
	Attribute("first_seq", Int64, "The `seq` of the first (oldest) message in this segment.")
	Attribute("last_seq", Int64, "The `seq` of the last (newest) message in this segment.")
	Attribute("has_more_before", Boolean, "Whether messages exist before this segment within the generation. Expand with a `before_seq` request using `first_seq`.")
	Attribute("has_more_after", Boolean, "Whether messages exist after this segment within the generation. Expand with an `after_seq` request using `last_seq`.")

	Required("first_seq", "last_seq", "has_more_before", "has_more_after")
})

var ChatMessage = Type("ChatMessage", func() {
	Attribute("id", String, "The ID of the message")
	Attribute("seq", Int64, "Monotonic sequence number of the message. Strictly increasing within a chat; use it as the keyset cursor for `before_seq`/`after_seq` pagination. Not contiguous (the sequence is shared across chats), so do not infer gaps from arithmetic differences.")
	Attribute("is_risk", Boolean, "Present only in `risk_only` mode: true when this message has an active risk finding, false for the surrounding-context messages padded around it.")
	Attribute("role", String, "The role of the message")
	Attribute("content", Any, "The content of the message — string for plain text, array for multimodal/tool-call content parts, null for assistant messages that only carry tool_calls", func() {
		Meta("struct:field:type", "json.RawMessage", "encoding/json")
	})
	Attribute("model", String, "The model that generated the message")
	Attribute("tool_call_id", String, "The tool call ID of the message")
	Attribute("tool_calls", String, "The tool calls in the message as a JSON blob")
	Attribute("finish_reason", String, "The finish reason of the message")
	Attribute("prompt_id", String, "The agent prompt/turn ID associated with this message, when available.")
	Attribute("user_id", String, "The ID of the user who created the message")
	Attribute("external_user_id", String, "The ID of the external user who created the message")
	Attribute("participants", ArrayOf(ChatParticipant), "Observed per-message conversation participants, independent of message ownership.")
	Attribute("created_at", String, func() {
		Description("When the message was created.")
		Format(FormatDateTime)
	})
	Attribute("generation", Int, "Conversation generation — bumps on compaction or edit divergence")

	Required("id", "seq", "role", "model", "created_at", "generation")
})

var AgentUsage = Type("AgentUsage", func() {
	Attribute("type", String, "The agent usage payload discriminator.", func() {
		Enum("claude")
	})
	Attribute("claude", ClaudeAgentUsage, "Claude Code usage details.")

	Required("type")
})

var ClaudeAgentUsage = Type("ClaudeAgentUsage", func() {
	Attribute("turns", ArrayOf(ClaudeTurnUsage), "Per-prompt Claude usage turns ordered by start time.")
	Attribute("tools", ArrayOf(ClaudeToolUsage), "Per-tool Claude usage keyed by tool_use_id.")

	Required("turns", "tools")
})

var ClaudeTurnUsage = Type("ClaudeTurnUsage", func() {
	Attribute("prompt_id", String, "Claude prompt.id that correlates events for one user turn.")
	Attribute("start_time_unix_nano", String, "Earliest OTEL log timestamp in this turn, as Unix nanoseconds.")
	Attribute("end_time_unix_nano", String, "Latest OTEL log timestamp in this turn, as Unix nanoseconds.")
	Attribute("request_count", Int64, "Number of Claude API request events in this turn.")
	Attribute("input_tokens", Int64, "Input tokens used by this turn.")
	Attribute("output_tokens", Int64, "Output tokens used by this turn.")
	Attribute("cache_read_tokens", Int64, "Cache read tokens used by this turn.")
	Attribute("cache_creation_tokens", Int64, "Cache creation tokens used by this turn.")
	Attribute("total_tokens", Int64, "Total tokens used by this turn.")
	Attribute("cost_usd", Float64, "Total USD cost for this turn.")
	Attribute("cost_micros", Int64, "Total cost for this turn in micros of a USD.")
	Attribute("models", ArrayOf(String), "Distinct model names used by this turn.")
	Attribute("query_sources", ArrayOf(String), "Distinct Claude query sources used by this turn.")

	Required("prompt_id", "start_time_unix_nano", "end_time_unix_nano", "request_count", "input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "total_tokens", "cost_usd", "cost_micros", "models", "query_sources")
})

var ClaudeToolUsage = Type("ClaudeToolUsage", func() {
	Attribute("tool_use_id", String, "Claude tool_use_id that correlates the tool call and result.")
	Attribute("prompt_id", String, "Claude prompt.id for the turn that used this tool.")
	Attribute("tool_name", String, "Tool name reported by Claude Code.")
	Attribute("input_size_bytes", Int64, "Serialized tool input size in bytes.")
	Attribute("result_size_bytes", Int64, "Serialized tool result size in bytes.")

	Required("tool_use_id", "prompt_id", "tool_name", "input_size_bytes", "result_size_bytes")
})
