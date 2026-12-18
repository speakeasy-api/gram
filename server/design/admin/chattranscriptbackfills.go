package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminChatTranscriptBackfill = Type("AdminChatTranscriptBackfill", func() {
	Description("The latest chat transcript backfill: a background run that seals the existing chat messages of its organizations into encrypted transcripts, a fixed number of chunks at once, in the projects in shadow mode.")
	Required("backfill_status", "chunk_size", "concurrency", "total_messages", "processed_messages", "sealed_messages", "unsealable_messages", "chunks_completed", "chunks_left", "unplanned_organizations", "organizations", "requested_by", "started_at")

	Attribute("backfill_status", String, "Where the run is. pausing and stopping wait for the chunks in progress; a paused run can be resumed. stopped ended before it completed, and unreachable means no worker answered for the run's progress.", func() {
		Enum("running", "pausing", "paused", "stopping", "completed", "stopped", "unreachable")
	})
	Attribute("chunk_size", Int, "Messages per chunk. Each chunk is one transaction.")
	Attribute("concurrency", Int, "Chunks the run seals at once.")
	Attribute("total_messages", Int64, "Messages the run covers. Grows while unplanned_organizations is not zero.")
	Attribute("processed_messages", Int64, "Messages the run has passed.")
	Attribute("sealed_messages", Int64, "Messages the run sealed.")
	Attribute("unsealable_messages", Int64, "Messages the run could not seal, because their chat belongs to another project. They need an ownership repair first.")
	Attribute("chunks_completed", Int64, "Chunks the run has passed.")
	Attribute("chunks_left", Int64, "Chunks the run still needs.")
	Attribute("unplanned_organizations", Int, "Organizations the run has not counted yet. It seals nothing before it has counted them all.")
	Attribute("organizations", ArrayOf(AdminChatTranscriptBackfillOrganization), "The organizations the run has counted.")
	Attribute("messages_per_second", Float64, "Rate over the time spent sealing. Absent before the first chunk.")
	Attribute("eta_seconds", Int64, "Estimated seconds left, from the chunks left and the pace so far. Absent before the first chunk and once the run ended.")
	Attribute("last_error", String, "Why the last failing step failed, until the run is resumed.")
	Attribute("requested_by", String, "Email of the staff member who started the run. Empty when the run is unreachable.")
	Attribute("started_at", String, "When the run started.", func() { Format(FormatDateTime) })
	Attribute("paused_at", String, "When the run paused. Absent while it is not paused.", func() { Format(FormatDateTime) })
	Attribute("paused_by", String, "Email of the staff member who paused the run. Absent when failing steps paused it.")
	Attribute("finished_at", String, "When the run completed or was stopped.", func() { Format(FormatDateTime) })
})

var AdminChatTranscriptBackfillOrganization = Type("AdminChatTranscriptBackfillOrganization", func() {
	Description("One organization of a chat transcript backfill.")
	Required("organization_id", "organization_status", "total_messages", "processed_messages", "unsealable_messages", "skipped_projects")

	Attribute("organization_id", String, "The organization.")
	Attribute("organization_status", String, "Where the run is with it. skipped means none of its projects is in shadow mode.", func() {
		Enum("waiting", "sealing", "failed", "done", "skipped")
	})
	Attribute("total_messages", Int64, "Messages the run covers in it.")
	Attribute("processed_messages", Int64, "Messages the run has passed in it.")
	Attribute("unsealable_messages", Int64, "Messages the run could not seal in it.")
	Attribute("skipped_projects", Int, "Projects left out because they are not in shadow mode.")
})

var AdminChatTranscriptOrganization = Type("AdminChatTranscriptOrganization", func() {
	Description("An organization a chat transcript backfill can cover.")
	Required("id", "name", "slug")
	Attribute("id", String, "The organization.")
	Attribute("name", String, "Its name.")
	Attribute("slug", String, "Its slug.")
})

var AdminChatTranscriptCompletion = Type("AdminChatTranscriptCompletion", func() {
	Description("How much of an organization's chat history has an encrypted transcript.")
	Required("organization_id", "total_messages", "sealed_messages")
	Attribute("organization_id", String, "The organization.")
	Attribute("total_messages", Int64, "Chat messages in its projects.")
	Attribute("sealed_messages", Int64, "Messages that have a current transcript.")
})

var AdminChatTranscriptProject = Type("AdminChatTranscriptProject", func() {
	Description("How one project keeps its chat messages.")
	Required("id", "name", "slug", "transcript_mode", "total_messages", "sealed_messages")
	Attribute("id", String, "The project.", func() { Format(FormatUUID) })
	Attribute("name", String, "Its name.")
	Attribute("slug", String, "Its slug.")
	Attribute("transcript_mode", String, "plaintext keeps no transcripts. shadow seals a transcript beside the plaintext of every new message. encrypted keeps new messages only in their transcript.", func() {
		Enum("plaintext", "shadow", "encrypted")
	})
	Attribute("mode_changed_at", String, "When it entered its mode. Absent in plaintext mode.", func() { Format(FormatDateTime) })
	Attribute("total_messages", Int64, "Chat messages it holds.")
	Attribute("sealed_messages", Int64, "Messages that have a current transcript.")
})

var AdminChatTranscriptModeChange = Type("AdminChatTranscriptModeChange", func() {
	Description("What became of one project in a mode change.")
	Required("project_id", "changed")
	Attribute("project_id", String, "The project.", func() { Format(FormatUUID) })
	Attribute("changed", Boolean, "Whether its mode changed. False when it already was in that mode or past it.")
	Attribute("reason", String, "Why it is not ready for the mode. Absent when it changed or needed no change.")
})

// The admin app calls these methods with its own client, so they are left out
// of the OpenAPI document and the SDK generated from it.
//
// MCP parity: not exposed through Staff Admin MCP. The backfill is an
// operational rollout tool run a few times per environment by a person who
// watches its load and pauses it from the dashboard; a staff tool that
// starts long-running sealing without that view adds risk, not reach. A mode
// change cannot be undone, so it stays there too, beside the counts that show
// how far each project is. The speed limit stays there for the same reason:
// raising it adds load to the production database, so it belongs beside the
// run's live rate and the pause button.
//
// The speed limit bounds match transcriptbackfill.SlowestMessagesPerSecond and
// transcriptbackfill.FastestMessagesPerSecond. The design does not import that
// package, which pulls in the database and Redis clients.
const (
	chatTranscriptBackfillSlowest = 50
	chatTranscriptBackfillFastest = 3000
)

func chatTranscriptBackfillMethods() {
	Method("getChatTranscriptBackfill", func() {
		Description("Returns the latest chat transcript backfill with its progress and estimate, or no run when there is none. A finished run is returned for as long as Temporal keeps it.")
		Payload(func() {
			security.AdminAuthPayload()
		})
		Result(func() {
			Attribute("run", AdminChatTranscriptBackfill)
			Attribute("max_messages_per_second", Int, "The speed limit: the most messages a run seals a second, all chunks at once together. A running backfill applies a change within seconds. Absent when it could not be read.")
		})
		HTTP(func() {
			GET("/admin/chatTranscriptBackfill.get")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("listChatTranscriptOrganizations", func() {
		Description("Lists every organization by name, for the operator to choose from.")
		Payload(func() {
			security.AdminAuthPayload()
		})
		Result(func() {
			Required("organizations")
			Attribute("organizations", ArrayOf(AdminChatTranscriptOrganization))
		})
		HTTP(func() {
			GET("/admin/chatTranscriptBackfill.organizations")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("listChatTranscriptCompletion", func() {
		Description("Returns how many chat messages of each organization have a transcript, for a page of organizations in ID order. It counts every message, so a page can take seconds.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("cursor", String, "next_cursor of the page before.")
		})
		Result(func() {
			Required("organizations")
			Attribute("organizations", ArrayOf(AdminChatTranscriptCompletion))
			Attribute("next_cursor", String, "Cursor of the next page. Absent on the last.")
		})
		HTTP(func() {
			GET("/admin/chatTranscriptBackfill.completion")
			Param("cursor")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("startChatTranscriptBackfill", func() {
		Description("Starts a chat transcript backfill over the organizations: one background run that seals their existing chat messages into encrypted transcripts in chunks, in the projects in shadow mode. It fails while another run is unfinished.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_ids", ArrayOf(String), "Organizations to cover.", func() {
				MinLength(1)
				MaxLength(10000)
			})
			Required("organization_ids")
		})
		Result(AdminChatTranscriptBackfill)
		HTTP(func() {
			POST("/admin/chatTranscriptBackfill.start")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("controlChatTranscriptBackfill", func() {
		Description("Pauses, resumes or stops the unfinished chat transcript backfill, after the chunks in progress. Sealed chunks stay sealed. A resume continues where the run paused and tries failed chunks again; a stop is final.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("action", String, "What to do with the run.", func() { Enum("pause", "resume", "stop") })
			Required("action")
		})
		Result(AdminChatTranscriptBackfill)
		HTTP(func() {
			POST("/admin/chatTranscriptBackfill.control")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("setChatTranscriptBackfillSpeed", func() {
		Description("Sets the speed limit of chat transcript backfills: the most messages a run seals a second, all chunks at once together. A running backfill applies it within seconds, with no restart.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("max_messages_per_second", Int, "The new speed limit.", func() {
				Minimum(chatTranscriptBackfillSlowest)
				Maximum(chatTranscriptBackfillFastest)
			})
			Required("max_messages_per_second")
		})
		Result(func() {
			Attribute("max_messages_per_second", Int, "The speed limit now stored.")
			Required("max_messages_per_second")
		})
		HTTP(func() {
			POST("/admin/chatTranscriptBackfill.speed")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("listChatTranscriptProjects", func() {
		Description("Lists the projects of one organization with their chat transcript mode and how many of their chat messages have a current transcript. It counts every message, so it can take seconds.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String, "The organization.")
			Required("organization_id")
		})
		Result(func() {
			Required("projects")
			Attribute("projects", ArrayOf(AdminChatTranscriptProject))
		})
		HTTP(func() {
			GET("/admin/chatTranscriptMode.projects")
			Param("organization_id")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})

	Method("setChatTranscriptMode", func() {
		Description("Moves projects of one organization from plaintext to shadow mode. A project already in shadow or encrypted mode stays as it is: no project moves back.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String, "The organization that owns the projects.")
			Attribute("project_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Projects to move.", func() {
				MinLength(1)
				MaxLength(1000)
			})
			Attribute("transcript_mode", String, "The mode to move them to. Only shadow can be set here.", func() { Enum("shadow") })
			Required("organization_id", "project_ids", "transcript_mode")
		})
		Result(func() {
			Required("changes")
			Attribute("changes", ArrayOf(AdminChatTranscriptModeChange))
		})
		HTTP(func() {
			POST("/admin/chatTranscriptMode.set")
			Response(StatusOK)
		})
		Meta("openapi:generate", "false")
	})
}
