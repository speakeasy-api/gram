package skills

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
)

const (
	skillCreateFilesDescription              = "Supporting files stored with SKILL.md, such as scripts/, references/ and assets/ entries. For a new skill, omit for a SKILL.md-only skill. " + skillFilesHistoryNote + " At most 100 files, 5 MiB per file and 10 MiB in total."
	skillChangeRequestFilesDescription       = "The complete set of supporting files the change proposes, such as scripts/, references/ and assets/ entries. Omit to keep the supporting files of the skill's current version, or send an empty list to remove them all. At most 100 files, 5 MiB per file and 10 MiB in total."
	skillChangeRequestUpdateFilesDescription = "The complete set of supporting files the change proposes, such as scripts/, references/ and assets/ entries. Omit to keep the supporting files the change request already proposes, or send an empty list to remove them all. At most 100 files, 5 MiB per file and 10 MiB in total."
	skillApprovalFilesDescription            = "Supporting files stored with the approved SKILL.md. Omit to keep the supporting files of the suggestion's base version with any taken changes to them applied, send an empty list to remove them all, or send the complete new set. Cannot be sent while taking a change that edits a supporting file: approve without files so the suggested edits apply, or leave those changes out of change_ids. At most 100 files, 5 MiB per file and 10 MiB in total."

	// skillFilesHistoryNote explains that a write matching an older version
	// returns that version rather than making it current.
	skillFilesHistoryNote = "A SKILL.md and file set identical to an existing version, including an older one, returns that version unchanged without making it current; call restoreVersion to make an older version current again."
)

// preserveEmptyFileList keeps an explicit empty files list on the wire. Omitted
// files and an empty list mean different things, so the generated JSON tag
// must not drop an empty slice.
func preserveEmptyFileList() {
	Meta("struct:tag:json", "files")
}

// preserveEmptyChangeIDs keeps an explicit empty change_ids list on the wire
// and omits an unset one, which the schema does not allow as null.
// With edited content, an empty list takes none of the supporting-file
// changes while an omitted one is refused, so an empty slice must not be
// dropped.
func preserveEmptyChangeIDs() {
	Meta("struct:tag:json", "change_ids,omitzero")
}

// expectedBaseVersionDescription documents the base-version precondition of
// an approval.
const expectedBaseVersionDescription = "Optional base version the reviewer saw the suggestion against. When set, the approval is refused as a conflict if the suggestion has since been rebased onto another version, for example after another reviewer approved part of it. Send it with edited content, which replaces SKILL.md as a whole."

var _ = Service("skills", func() {
	Description("Manage project skills and their immutable versions. Methods are gated by the skills product feature and skill read or write scopes.")
	Security(security.Session, security.ProjectSlug)
	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	shared.DeclareErrorResponses()

	Method("create", func() {
		Description("Record an uploaded SKILL.md. The implementation requires the skills product feature and skill write scope, and creates the skill the manifest names. A manifest that names an existing skill is a no-op when the skill already holds that content and a conflict otherwise: an existing skill changes only through a change request.")

		Payload(func() {
			Attribute("content", String, "The complete uploaded SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
			Attribute("files", ArrayOf(SkillFileInput), skillCreateFilesDescription, preserveEmptyFileList)
			Required("content")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RecordSkillResult)

		HTTP(func() {
			POST("/rpc/skills.create")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(CreateSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "create")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateSkill"}`)
	})

	Method("restoreVersion", func() {
		Description("Restore a historical valid version as the skill's current version without changing the immutable version record or explicit distribution pins.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("version_id", String, "The historical version to restore.", func() { Format(FormatUUID) })
			Required("id", "version_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(RecordSkillResult)

		HTTP(func() {
			POST("/rpc/skills.restoreVersion")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(RestoreSkillVersionRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "restoreSkillVersion")
		Meta("openapi:extension:x-speakeasy-name-override", "restoreVersion")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RestoreSkillVersion"}`)
	})

	Method("update", func() {
		Description("Rename an active skill or update its display name, summary, and tags. The implementation requires the skills product feature and skill write scope.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("name", String, "The canonical skill name.", func() { MaxLength(64) })
			Attribute("display_name", String, "The user-facing skill name.", func() { MaxLength(256) })
			Attribute("summary", String, "The optional skill summary.", func() { MaxLength(1024) })
			Attribute("tags", ArrayOf(String, func() { MaxLength(64) }), "Registry tags for categorizing the skill. At most 40 tags.", func() {
				MaxLength(40)
			})
			Attribute("expected_latest_version_id", String, "The version the caller believes is current. When set, the write is rejected as a conflict if the skill has moved on.", func() { Format(FormatUUID) })
			Required("id", "name", "display_name", "tags")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(Skill)

		HTTP(func() {
			POST("/rpc/skills.update")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(UpdateSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "update")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateSkill"}`)
	})

	Method("list", func() {
		Description("List active skills in the project. The implementation requires the skills product feature and skill read scope.")

		Payload(func() {
			Attribute("cursor", String, "Cursor for the next page of skills.")
			Attribute("limit", Int, "The number of skills to return per page.", func() {
				Default(50)
				Minimum(1)
				Maximum(200)
			})
			Attribute("search", String, "Search skill names, display names, and summaries.", func() { MaxLength(256) })
			Attribute("source_kinds", ArrayOf(String, func() { Enum("manual", "captured") }), "Only return skills from these sources.")
			Attribute("classifications", ArrayOf(String, func() { Enum("custom", "built_in") }), "Only return skills with these classifications.")
			Attribute("tags", ArrayOf(String, func() { MaxLength(64) }), "Only return skills that have any of these tags.")
			Attribute("accessible_by", ArrayOf(String), "Only return skills at least one of these Speakeasy users is authorized to reach, through a grant on them or on a role they hold, less any blocking grant withdrawing the same scope. Plugin membership is distribution and does not widen it.")
			Attribute("sort", String, "How to order skills.", func() {
				Enum("name", "updated")
				Default("name")
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillsResult)

		HTTP(func() {
			GET("/rpc/skills.list")
			Param("cursor")
			Param("limit")
			Param("search")
			Param("source_kinds")
			Param("classifications")
			Param("tags")
			Param("accessible_by")
			Param("sort")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkills")
		Meta("openapi:extension:x-speakeasy-name-override", "list")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Skills"}`)
	})

	Method("listTags", func() {
		Description("List distinct tags used by active skills in the project. The implementation requires the skills product feature and skill read scope.")

		Payload(func() {
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillTagsResult)

		HTTP(func() {
			GET("/rpc/skills.listTags")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listSkillTags")
		Meta("openapi:extension:x-speakeasy-name-override", "listTags")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillTags"}`)
	})

	Method("listSuggestions", func() {
		Description("List open skill edit suggestions in the project, newest first. The implementation requires the skills product feature and skill read scope.")

		Payload(func() {
			Attribute("skill_id", String, "Only return suggestions for this skill.", func() { Format(FormatUUID) })
			Attribute("cursor", String, "Cursor for the next page of suggestions.")
			Attribute("limit", Int, "The number of suggestions to return per page.", func() {
				Default(20)
				Minimum(1)
				Maximum(50)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillSuggestionsResult)

		HTTP(func() {
			GET("/rpc/skills.listSuggestions")
			Param("skill_id")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkillSuggestions")
		Meta("openapi:extension:x-speakeasy-name-override", "listSuggestions")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillSuggestions"}`)
	})

	Method("listFeedback", func() {
		Description("List outcome counts, collection metrics, volume, and recent resolved feedback for a skill. Name-only feedback is excluded.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("cursor", String, "Cursor for the next page of feedback.")
			Attribute("limit", Int, "The number of feedback rows to return per page.", func() {
				Default(20)
				Minimum(1)
				Maximum(50)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillFeedbackResult)

		HTTP(func() {
			GET("/rpc/skills.listFeedback")
			Param("id")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkillFeedback")
		Meta("openapi:extension:x-speakeasy-name-override", "listFeedback")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillFeedback"}`)
	})

	Method("triggerSuggestion", func() {
		Description("Manually run suggestion analysis for a skill, bypassing automatic feedback and efficacy thresholds while preserving the one-open-suggestion invariant.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(Empty)

		HTTP(func() {
			POST("/rpc/skills.triggerSuggestion")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(TriggerSkillSuggestionRequestBody)
			Response(StatusAccepted)
		})

		Meta("openapi:operationId", "triggerSkillSuggestion")
		Meta("openapi:extension:x-speakeasy-name-override", "triggerSuggestion")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "TriggerSkillSuggestion", "type": "mutation"}`)
	})

	Method("approveSuggestion", func() {
		Description("Approve an open skill edit suggestion, optionally replacing its proposed SKILL.md content or taking only a subset of its proposed changes. Stale suggestions are superseded instead.")

		Payload(func() {
			Attribute("id", String, "The suggestion ID.", func() { Format(FormatUUID) })
			Attribute("content", String, "Optional edited complete SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
			Attribute("change_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Optional IDs of the proposed changes to take together as one new version. The suggestion stays open carrying whatever is left. With edited content, names only the reviewed changes to supporting files to apply on top of it, and an empty list takes none; it must then be sent when the suggestion changes supporting files and files is not sent.", preserveEmptyChangeIDs)
			Attribute("files", ArrayOf(SkillFileInput), skillApprovalFilesDescription, preserveEmptyFileList)
			Attribute("expected_base_version_id", String, expectedBaseVersionDescription, func() { Format(FormatUUID) })
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ApproveSkillSuggestionResult)

		HTTP(func() {
			POST("/rpc/skills.approveSuggestion")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(ApproveSkillSuggestionRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "approveSkillSuggestion")
		Meta("openapi:extension:x-speakeasy-name-override", "approveSuggestion")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ApproveSkillSuggestion"}`)
	})

	Method("dismissSuggestion", func() {
		Description("Idempotently dismiss an open skill edit suggestion. Approved and superseded suggestions conflict.")

		Payload(func() {
			Attribute("id", String, "The suggestion ID.", func() { Format(FormatUUID) })
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillEditSuggestion)

		HTTP(func() {
			POST("/rpc/skills.dismissSuggestion")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(DismissSkillSuggestionRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "dismissSkillSuggestion")
		Meta("openapi:extension:x-speakeasy-name-override", "dismissSuggestion")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DismissSkillSuggestion"}`)
	})

	Method("listSuggestionFeedback", func() {
		Description("List the agent feedback cited as the reason for one proposed change, newest first.")

		Payload(func() {
			Attribute("id", String, "The proposed change ID.", func() { Format(FormatUUID) })
			Attribute("limit", Int, "The number of feedback records to return.", func() {
				Default(50)
				Minimum(1)
				Maximum(50)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillSuggestionFeedbackResult)

		HTTP(func() {
			GET("/rpc/skills.listSuggestionFeedback")
			Param("id")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listSkillSuggestionFeedback")
		Meta("openapi:extension:x-speakeasy-name-override", "listSuggestionFeedback")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillSuggestionFeedback"}`)
	})

	Method("approveAllSuggestions", func() {
		Description("Snapshot and independently process selected skill edit suggestions, or every open suggestion when no IDs are supplied. One conflict or failure does not stop the remaining approvals.")

		Payload(func() {
			Attribute("suggestion_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Optional suggestion IDs to approve. Omitted or empty approves every currently open suggestion.")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ApproveAllSkillSuggestionsResult)

		HTTP(func() {
			POST("/rpc/skills.approveAllSuggestions")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(ApproveAllSkillSuggestionsRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "approveAllSkillSuggestions")
		Meta("openapi:extension:x-speakeasy-name-override", "approveAllSuggestions")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ApproveAllSkillSuggestions"}`)
	})

	Method("get", func() {
		Description("Get an active skill and its latest version. The implementation requires the skills product feature and skill read scope.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(GetSkillResult)

		HTTP(func() {
			GET("/rpc/skills.get")
			Param("id")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Skill"}`)
	})

	Method("listUnknownActivations", func() {
		Description("List terminal skill activations that could not be attributed to a skill version.")

		Payload(func() {
			Attribute("cursor", String, "Cursor for the next page of unknown activations.")
			Attribute("limit", Int, "The number of unknown activations to return per page.", func() {
				Default(50)
				Minimum(1)
				Maximum(200)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListUnknownSkillActivationsResult)

		HTTP(func() {
			GET("/rpc/skills.listUnknownActivations")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listUnknownSkillActivations")
		Meta("openapi:extension:x-speakeasy-name-override", "listUnknownActivations")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UnknownSkillActivations"}`)
	})

	Method("listVersions", func() {
		Description("List immutable versions of an active skill, newest first. The implementation requires the skills product feature and skill read scope.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() {
				Format(FormatUUID)
			})
			Attribute("cursor", String, "Cursor for the next page of skill versions.")
			Attribute("limit", Int, "The number of skill versions to return per page.", func() {
				Default(20)
				Minimum(1)
				Maximum(50)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillVersionsResult)

		HTTP(func() {
			GET("/rpc/skills.listVersions")
			Param("id")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkillVersions")
		Meta("openapi:extension:x-speakeasy-name-override", "listVersions")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillVersions"}`)
	})

	Method("createChangeRequest", func() {
		Description("Propose an edit to a skill without changing it: the complete SKILL.md and supporting files the author wants as the next version. The skill keeps serving its current version until the change request is merged. Several change requests can be open on one skill. Requires the skill write scope. A proposal identical to the current version is refused.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("title", String, "A short summary of the change.", func() {
				MinLength(1)
				MaxLength(200)
			})
			Attribute("description", String, "Why the change is proposed.", func() { MaxLength(4000) })
			Attribute("content", String, "The complete proposed SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
			Attribute("files", ArrayOf(SkillFileInput), skillChangeRequestFilesDescription, preserveEmptyFileList)
			Attribute("base_version_id", String, "The version the change was written against. When set, the request is refused as a conflict unless it is still the skill's current version.", func() { Format(FormatUUID) })
			Required("id", "title", "content")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillChangeRequest)

		HTTP(func() {
			POST("/rpc/skills.createChangeRequest")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(CreateSkillChangeRequestRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createSkillChangeRequest")
		Meta("openapi:extension:x-speakeasy-name-override", "createChangeRequest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateSkillChangeRequest"}`)
	})

	Method("updateChangeRequest", func() {
		Description("Replace what an open change request proposes. The draft keeps the version it was written against unless base_version_id marks it as written against the skill's current version, which makes an out-of-date change request mergeable again. Refused as a conflict when revision is not the change request's latest. Requires the skill write scope.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
			Attribute("title", String, "A short summary of the change.", func() {
				MinLength(1)
				MaxLength(200)
			})
			Attribute("description", String, "Why the change is proposed.", func() { MaxLength(4000) })
			Attribute("content", String, "The complete proposed SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
			Attribute("files", ArrayOf(SkillFileInput), skillChangeRequestUpdateFilesDescription, preserveEmptyFileList)
			Attribute("revision", Int64, "The change request's revision the caller last read. Refused as a conflict when the change request has been edited since.")
			Attribute("base_version_id", String, "Marks the draft as written against this version, which makes an out-of-date change request mergeable again. Refused as a conflict unless it is the skill's current version. Without it the draft keeps its base.", func() { Format(FormatUUID) })
			Required("id", "change_request_id", "title", "content", "revision")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillChangeRequest)

		HTTP(func() {
			POST("/rpc/skills.updateChangeRequest")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(UpdateSkillChangeRequestRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateSkillChangeRequest")
		Meta("openapi:extension:x-speakeasy-name-override", "updateChangeRequest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateSkillChangeRequest"}`)
	})

	Method("mergeChangeRequest", func() {
		Description("Record an open change request as the skill's next version, which distribution then serves. Refused as a conflict when the skill has moved past the version the change was written against (update the change request first), or when revision is not the change request's latest, so a reviewer never merges a draft they have not seen. Requires the skill write scope. The author may merge their own change request.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
			Attribute("revision", Int64, "The change request's revision the caller last read. Refused as a conflict when the change request has been edited since.")
			Required("id", "change_request_id", "revision")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(MergeSkillChangeRequestResult)

		HTTP(func() {
			POST("/rpc/skills.mergeChangeRequest")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(MergeSkillChangeRequestRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "mergeSkillChangeRequest")
		Meta("openapi:extension:x-speakeasy-name-override", "mergeChangeRequest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "MergeSkillChangeRequest"}`)
	})

	Method("closeChangeRequest", func() {
		Description("Close an open change request without merging it. Requires the skill write scope.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
			Required("id", "change_request_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillChangeRequest)

		HTTP(func() {
			POST("/rpc/skills.closeChangeRequest")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(ResolveSkillChangeRequestRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "closeSkillChangeRequest")
		Meta("openapi:extension:x-speakeasy-name-override", "closeChangeRequest")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CloseSkillChangeRequest"}`)
	})

	Method("listChangeRequests", func() {
		Description("List a skill's change requests in one status, newest first. Requires the skill read scope.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("status", String, "The status to list.", func() {
				Enum("open", "merged", "closed")
				Default("open")
			})
			Attribute("cursor", String, "Cursor for the next page of change requests.")
			Attribute("limit", Int, "The number of change requests to return per page.", func() {
				Default(20)
				Minimum(1)
				Maximum(50)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillChangeRequestsResult)

		HTTP(func() {
			GET("/rpc/skills.listChangeRequests")
			Param("id")
			Param("status")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkillChangeRequests")
		Meta("openapi:extension:x-speakeasy-name-override", "listChangeRequests")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillChangeRequests"}`)
	})

	Method("getChangeRequestFile", func() {
		Description("Fetch the bytes of one supporting file an open or closed change request proposes. A merged change request keeps no files of its own: read them from the version it recorded. Requires the skill read scope.")

		Payload(func() {
			Attribute("skill_id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
			Attribute("path", String, "The file path relative to the skill root.", func() {
				MinLength(1)
				MaxLength(512)
			})
			Required("skill_id", "change_request_id", "path")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillVersionFileContent)

		HTTP(func() {
			GET("/rpc/skills.getChangeRequestFile")
			Param("skill_id")
			Param("change_request_id")
			Param("path")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getSkillChangeRequestFile")
		Meta("openapi:extension:x-speakeasy-name-override", "getChangeRequestFile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillChangeRequestFile"}`)
	})

	Method("getVersionFile", func() {
		Description("Get one supporting file of a skill version, including its bytes. The implementation requires the skills product feature and skill read scope.")

		Payload(func() {
			Attribute("skill_id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("version_id", String, "The skill version ID.", func() { Format(FormatUUID) })
			Attribute("path", String, "The supporting file path relative to the skill root.")
			Required("skill_id", "version_id", "path")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillVersionFileContent)

		HTTP(func() {
			GET("/rpc/skills.getVersionFile")
			Param("skill_id")
			Param("version_id")
			Param("path")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getSkillVersionFile")
		Meta("openapi:extension:x-speakeasy-name-override", "getVersionFile")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillVersionFile"}`)
	})

	Method("archive", func() {
		Description("Idempotently archive a skill. The implementation requires the skills product feature and skill write scope. Repeated requests for the same skill succeed without creating another state transition.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() {
				Format(FormatUUID)
			})
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			POST("/rpc/skills.archive")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(ArchiveSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "archiveSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "archive")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ArchiveSkill"}`)
	})

	Method("distribute", func() {
		Description("Create or update the active distribution of a skill to exactly one plugin or assistant. Repeating the request for the same target updates the version pin or is a no-op.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("plugin_id", String, "The plugin that carries the skill.", func() { Format(FormatUUID) })
			Attribute("assistant_id", String, "The assistant that carries the skill.", func() { Format(FormatUUID) })
			Attribute("pinned_version_id", String, "An optional valid version to pin instead of tracking the latest valid version.", func() { Format(FormatUUID) })
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillDistribution)

		HTTP(func() {
			POST("/rpc/skills.distribute")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(DistributeSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "distributeSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "distribute")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DistributeSkill"}`)
	})

	Method("undistribute", func() {
		Description("Revoke a skill's active distribution to exactly one plugin or assistant. Repeated requests are a no-op.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("plugin_id", String, "The plugin the skill was distributed to.", func() { Format(FormatUUID) })
			Attribute("assistant_id", String, "The assistant the skill was distributed to.", func() { Format(FormatUUID) })
			Required("id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			POST("/rpc/skills.undistribute")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(UndistributeSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "undistributeSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "undistribute")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UndistributeSkill"}`)
	})

	Method("share", func() {
		Description("Create a public share link for a skill. Repeated requests return the existing active link, so each skill has at most one active share token.")

		Payload(func() {
			Attribute("skill_id", String, "The skill ID.", func() { Format(FormatUUID) })
			Required("skill_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillShareLink)

		HTTP(func() {
			POST("/rpc/skills.share")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(ShareSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "shareSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "share")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ShareSkill"}`)
	})

	Method("unshare", func() {
		Description("Revoke a skill's active public share link. Repeated requests are a no-op.")

		Payload(func() {
			Attribute("skill_id", String, "The skill ID.", func() { Format(FormatUUID) })
			Required("skill_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			POST("/rpc/skills.unshare")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(UnshareSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "unshareSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "unshare")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UnshareSkill"}`)
	})

	Method("getShared", func() {
		Description("Fetch the publicly shared view of a skill by its share token. This endpoint is unauthenticated and only ever exposes the skill name, display name, summary, and latest content.")

		Payload(func() {
			Attribute("token", String, "The public share token.", func() {
				MinLength(32)
				MaxLength(128)
			})
			Required("token")
		})

		Result(SharedSkill)

		// Share tokens are unguessable capability URLs, so this endpoint is
		// public by design (same pattern as assets.serveImage).
		NoSecurity()

		HTTP(func() {
			GET("/rpc/skills.getShared")
			Param("token")

			Response(StatusOK, func() {
				Header("cache_control:Cache-Control")
				Header("x_robots_tag:X-Robots-Tag")
				Header("referrer_policy:Referrer-Policy")
			})
		})

		Meta("openapi:operationId", "getSharedSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "getShared")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SharedSkill"}`)
	})

	Method("listDistributions", func() {
		Description("List active plugin skill distributions for the current project.")

		Payload(func() {
			Attribute("skill_id", String, "Only return distributions of this skill.", func() { Format(FormatUUID) })
			Attribute("plugin_id", String, "Only return distributions carried by this plugin.", func() { Format(FormatUUID) })
			Attribute("cursor", String, "Cursor for the next page of skill distributions.")
			Attribute("limit", Int, "The number of skill distributions to return per page.", func() {
				Default(20)
				Minimum(1)
				Maximum(50)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillDistributionsResult)

		HTTP(func() {
			GET("/rpc/skills.listDistributions")
			Param("skill_id")
			Param("plugin_id")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkillDistributions")
		Meta("openapi:extension:x-speakeasy-name-override", "listDistributions")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillDistributions"}`)
	})

	Method("link", func() {
		Description("Link a skill to exactly one MCP surface that serves it over MCP. Repeating the request for the same skill and target updates the version pin or is a no-op. Requires the skills-over-mcp rollout for the organization.")

		Payload(func() {
			Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
			Attribute("target_kind", String, "The kind of MCP surface that serves the skill.", func() {
				Enum("mcp_server", "meta_mcp_server", "organization_gateway")
			})
			Attribute("mcp_server_id", String, "The MCP server that serves the skill. Required when target_kind is mcp_server.", func() { Format(FormatUUID) })
			Attribute("meta_mcp_server_id", String, "The gateway that serves the skill. Required when target_kind is meta_mcp_server.", func() { Format(FormatUUID) })
			Attribute("pinned_version_id", String, "An optional valid version to pin instead of serving the latest valid version.", func() { Format(FormatUUID) })
			Required("id", "target_kind")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(SkillLink)

		HTTP(func() {
			POST("/rpc/skills.link")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(LinkSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "linkSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "link")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "LinkSkill"}`)
	})

	Method("unlink", func() {
		Description("Remove a skill link so its MCP surface stops serving the skill through it. Removing a link that is already gone is a no-op. Requires the skills-over-mcp rollout for the organization.")

		Payload(func() {
			Attribute("link_id", String, "The skill link ID.", func() { Format(FormatUUID) })
			Required("link_id")
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		HTTP(func() {
			POST("/rpc/skills.unlink")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Body(UnlinkSkillRequestBody)
			Response(StatusOK)
		})

		Meta("openapi:operationId", "unlinkSkill")
		Meta("openapi:extension:x-speakeasy-name-override", "unlink")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UnlinkSkill"}`)
	})

	Method("listLinks", func() {
		Description("List the current project's live skill links, limited to MCP surfaces the caller can read. Requires the skills-over-mcp rollout for the organization.")

		Payload(func() {
			Attribute("skill_id", String, "Only return links of this skill.", func() { Format(FormatUUID) })
			Attribute("mcp_server_id", String, "Only return links to this MCP server.", func() { Format(FormatUUID) })
			Attribute("meta_mcp_server_id", String, "Only return links to this gateway.", func() { Format(FormatUUID) })
			Attribute("target_kind", String, "Only return links to this kind of MCP surface.", func() {
				Enum("mcp_server", "meta_mcp_server", "organization_gateway")
			})
			Attribute("cursor", String, "Cursor for the next page of skill links.")
			Attribute("limit", Int, "The number of skill links to return per page.", func() {
				Default(20)
				Minimum(1)
				Maximum(50)
			})
			security.SessionPayload()
			security.ByKeyPayload()
			security.ProjectPayload()
		})

		Result(ListSkillLinksResult)

		HTTP(func() {
			GET("/rpc/skills.listLinks")
			Param("skill_id")
			Param("mcp_server_id")
			Param("meta_mcp_server_id")
			Param("target_kind")
			Param("cursor")
			Param("limit")
			security.SessionHeader()
			security.ByKeyHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "listSkillLinks")
		Meta("openapi:extension:x-speakeasy-name-override", "listLinks")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SkillLinks"}`)
	})
})

var CreateSkillRequestBody = Type("CreateSkillRequestBody", func() {
	Meta("openapi:typename", "CreateSkillRequestBody")

	Attribute("content", String, "The complete uploaded SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
	Attribute("files", ArrayOf(SkillFileInput), skillCreateFilesDescription, preserveEmptyFileList)
	Required("content")
})

var CreateSkillChangeRequestRequestBody = Type("CreateSkillChangeRequestRequestBody", func() {
	Meta("openapi:typename", "CreateSkillChangeRequestRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("title", String, "A short summary of the change.", func() {
		MinLength(1)
		MaxLength(200)
	})
	Attribute("description", String, "Why the change is proposed.", func() { MaxLength(4000) })
	Attribute("content", String, "The complete proposed SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
	Attribute("files", ArrayOf(SkillFileInput), skillChangeRequestFilesDescription, preserveEmptyFileList)
	Attribute("base_version_id", String, "The version the change was written against. When set, the request is refused as a conflict unless it is still the skill's current version.", func() { Format(FormatUUID) })
	Required("id", "title", "content")
})

var UpdateSkillChangeRequestRequestBody = Type("UpdateSkillChangeRequestRequestBody", func() {
	Meta("openapi:typename", "UpdateSkillChangeRequestRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
	Attribute("title", String, "A short summary of the change.", func() {
		MinLength(1)
		MaxLength(200)
	})
	Attribute("description", String, "Why the change is proposed.", func() { MaxLength(4000) })
	Attribute("content", String, "The complete proposed SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
	Attribute("files", ArrayOf(SkillFileInput), skillChangeRequestUpdateFilesDescription, preserveEmptyFileList)
	Attribute("revision", Int64, "The change request's revision the caller last read. Refused as a conflict when the change request has been edited since.")
	Attribute("base_version_id", String, "Marks the draft as written against this version, which makes an out-of-date change request mergeable again. Refused as a conflict unless it is the skill's current version. Without it the draft keeps its base.", func() { Format(FormatUUID) })
	Required("id", "change_request_id", "title", "content", "revision")
})

var MergeSkillChangeRequestRequestBody = Type("MergeSkillChangeRequestRequestBody", func() {
	Meta("openapi:typename", "MergeSkillChangeRequestRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
	Attribute("revision", Int64, "The change request's revision the caller last read. Refused as a conflict when the change request has been edited since.")
	Required("id", "change_request_id", "revision")
})

var ResolveSkillChangeRequestRequestBody = Type("ResolveSkillChangeRequestRequestBody", func() {
	Meta("openapi:typename", "ResolveSkillChangeRequestRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("change_request_id", String, "The change request ID.", func() { Format(FormatUUID) })
	Required("id", "change_request_id")
})

var SkillChangeRequest = Type("SkillChangeRequest", func() {
	Meta("struct:pkg:path", "types")
	Description("A proposed edit to a skill. It holds the complete SKILL.md and supporting files its author wants as the skill's next version, and changes nothing until it is merged.")

	Attribute("id", String, "The change request ID.", func() { Format(FormatUUID) })
	Attribute("skill_id", String, "The skill the change is proposed for.", func() { Format(FormatUUID) })
	Attribute("base_version_id", String, "The version the change is written against: the skill's current version when it was proposed, or the version an update last marked it as written against.", func() { Format(FormatUUID) })
	Attribute("revision", Int64, "Starts at 1 and goes up with every edit. Pass it to updateChangeRequest and mergeChangeRequest to act on the draft you read.")
	Attribute("title", String, "A short summary of the change.")
	Attribute("description", String, "Why the change is proposed.")
	Attribute("content", String, "The complete proposed SKILL.md content.")
	Attribute("files", ArrayOf(SkillFile), "The complete set of supporting files the change proposes, sorted by path. Fetch a file's bytes with getChangeRequestFile. Empty once merged: the recorded version holds the files.")
	Attribute("status", String, "Whether the change request is open, was merged into a version, or was closed without merging.", func() {
		Enum("open", "merged", "closed")
	})
	Attribute("out_of_date", Boolean, "Whether the skill has moved past base_version_id. An open change request that is out of date cannot be merged until it is updated.")
	Attribute("created_by_user_id", String, "The user that proposed the change.")
	Attribute("created_at", String, "When the change was proposed.", func() { Format(FormatDateTime) })
	Attribute("updated_at", String, "When the change request last changed.", func() { Format(FormatDateTime) })
	Attribute("resolved_by_user_id", String, "The user that merged or closed the change request.")
	Attribute("resolved_at", String, "When the change request was merged or closed.", func() { Format(FormatDateTime) })
	Attribute("merged_version_id", String, "The skill version a merge recorded.", func() { Format(FormatUUID) })

	Required("id", "skill_id", "base_version_id", "revision", "title", "content", "files", "status", "out_of_date", "created_by_user_id", "created_at", "updated_at")
})

var MergeSkillChangeRequestResult = Type("MergeSkillChangeRequestResult", func() {
	Attribute("change_request", SkillChangeRequest, "The merged change request.")
	Attribute("skill", Skill, "The skill after the merge.")
	Attribute("version", SkillVersion, "The version the merge recorded.")

	Required("change_request", "skill", "version")
})

var ListSkillChangeRequestsResult = Type("ListSkillChangeRequestsResult", func() {
	Attribute("change_requests", ArrayOf(SkillChangeRequest), "The page of change requests.")
	Attribute("next_cursor", String, "Cursor for the next page of change requests.")

	Required("change_requests")
})

var RestoreSkillVersionRequestBody = Type("RestoreSkillVersionRequestBody", func() {
	Meta("openapi:typename", "RestoreSkillVersionRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("version_id", String, "The historical version to restore.", func() { Format(FormatUUID) })
	Required("id", "version_id")
})

var ApproveSkillSuggestionRequestBody = Type("ApproveSkillSuggestionRequestBody", func() {
	Meta("openapi:typename", "ApproveSkillSuggestionRequestBody")

	Attribute("id", String, "The suggestion ID.", func() { Format(FormatUUID) })
	Attribute("content", String, "Optional edited complete SKILL.md content. Handlers enforce a maximum size of 65,536 UTF-8 bytes.")
	Attribute("change_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Optional IDs of the proposed changes to take together as one new version. The suggestion stays open carrying whatever is left. With edited content, names only the reviewed changes to supporting files to apply on top of it, and an empty list takes none; it must then be sent when the suggestion changes supporting files and files is not sent.", preserveEmptyChangeIDs)
	Attribute("files", ArrayOf(SkillFileInput), skillApprovalFilesDescription, preserveEmptyFileList)
	Attribute("expected_base_version_id", String, expectedBaseVersionDescription, func() { Format(FormatUUID) })
	Required("id")
})

var DismissSkillSuggestionRequestBody = Type("DismissSkillSuggestionRequestBody", func() {
	Meta("openapi:typename", "DismissSkillSuggestionRequestBody")

	Attribute("id", String, "The suggestion ID.", func() { Format(FormatUUID) })
	Required("id")
})

var TriggerSkillSuggestionRequestBody = Type("TriggerSkillSuggestionRequestBody", func() {
	Meta("openapi:typename", "TriggerSkillSuggestionRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Required("id")
})

var ApproveAllSkillSuggestionsRequestBody = Type("ApproveAllSkillSuggestionsRequestBody", func() {
	Meta("openapi:typename", "ApproveAllSkillSuggestionsRequestBody")

	Attribute("suggestion_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Optional suggestion IDs to approve. Omitted or empty approves every currently open suggestion.")
})

var UpdateSkillRequestBody = Type("UpdateSkillRequestBody", func() {
	Meta("openapi:typename", "UpdateSkillRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("name", String, "The canonical skill name.", func() { MaxLength(64) })
	Attribute("display_name", String, "The user-facing skill name.", func() { MaxLength(256) })
	Attribute("summary", String, "The optional skill summary.", func() { MaxLength(1024) })
	Attribute("tags", ArrayOf(String, func() { MaxLength(64) }), "Registry tags for categorizing the skill. At most 40 tags.", func() {
		MaxLength(40)
	})
	Attribute("expected_latest_version_id", String, "The version the caller believes is current. When set, the write is rejected as a conflict if the skill has moved on.", func() { Format(FormatUUID) })
	Required("id", "name", "display_name", "tags")
})

var ListSkillTagsResult = Type("ListSkillTagsResult", func() {
	Attribute("tags", ArrayOf(String), "Distinct tags used by active skills in the project, sorted lexicographically.")
	Required("tags")
})

var ArchiveSkillRequestBody = Type("ArchiveSkillRequestBody", func() {
	Meta("openapi:typename", "ArchiveSkillRequestBody")

	Attribute("id", String, "The skill ID.", func() {
		Format(FormatUUID)
	})
	Required("id")
})

var DistributeSkillRequestBody = Type("DistributeSkillRequestBody", func() {
	Meta("openapi:typename", "DistributeSkillRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("plugin_id", String, "The plugin that carries the skill.", func() { Format(FormatUUID) })
	Attribute("assistant_id", String, "The assistant that carries the skill.", func() { Format(FormatUUID) })
	Attribute("pinned_version_id", String, "An optional valid version to pin instead of tracking the latest valid version.", func() { Format(FormatUUID) })
	Required("id")
	Example(Val{
		"id":        "550e8400-e29b-41d4-a716-446655440000",
		"plugin_id": "550e8400-e29b-41d4-a716-446655440001",
	})
})

var UndistributeSkillRequestBody = Type("UndistributeSkillRequestBody", func() {
	Meta("openapi:typename", "UndistributeSkillRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("plugin_id", String, "The plugin the skill was distributed to.", func() { Format(FormatUUID) })
	Attribute("assistant_id", String, "The assistant the skill was distributed to.", func() { Format(FormatUUID) })
	Required("id")
	Example(Val{
		"id":        "550e8400-e29b-41d4-a716-446655440000",
		"plugin_id": "550e8400-e29b-41d4-a716-446655440001",
	})
})

var LinkSkillRequestBody = Type("LinkSkillRequestBody", func() {
	Meta("openapi:typename", "LinkSkillRequestBody")

	Attribute("id", String, "The skill ID.", func() { Format(FormatUUID) })
	Attribute("target_kind", String, "The kind of MCP surface that serves the skill.", func() {
		Enum("mcp_server", "meta_mcp_server", "organization_gateway")
	})
	Attribute("mcp_server_id", String, "The MCP server that serves the skill. Required when target_kind is mcp_server.", func() { Format(FormatUUID) })
	Attribute("meta_mcp_server_id", String, "The gateway that serves the skill. Required when target_kind is meta_mcp_server.", func() { Format(FormatUUID) })
	Attribute("pinned_version_id", String, "An optional valid version to pin instead of serving the latest valid version.", func() { Format(FormatUUID) })
	Required("id", "target_kind")
	Example(Val{
		"id":            "550e8400-e29b-41d4-a716-446655440000",
		"target_kind":   "mcp_server",
		"mcp_server_id": "550e8400-e29b-41d4-a716-446655440001",
	})
})

var UnlinkSkillRequestBody = Type("UnlinkSkillRequestBody", func() {
	Meta("openapi:typename", "UnlinkSkillRequestBody")

	Attribute("link_id", String, "The skill link ID.", func() { Format(FormatUUID) })
	Required("link_id")
	Example(Val{
		"link_id": "550e8400-e29b-41d4-a716-446655440000",
	})
})

var ShareSkillRequestBody = Type("ShareSkillRequestBody", func() {
	Meta("openapi:typename", "ShareSkillRequestBody")

	Attribute("skill_id", String, "The skill ID.", func() { Format(FormatUUID) })
	Required("skill_id")
})

var UnshareSkillRequestBody = Type("UnshareSkillRequestBody", func() {
	Meta("openapi:typename", "UnshareSkillRequestBody")

	Attribute("skill_id", String, "The skill ID.", func() { Format(FormatUUID) })
	Required("skill_id")
})

var SkillShareLink = Type("SkillShareLink", func() {
	Meta("struct:pkg:path", "types")
	Description("An active public share link for a skill.")

	Attribute("token", String, "The public share token.")
	Attribute("created_at", String, "When the share link was created.", func() {
		Format(FormatDateTime)
	})
	Required("token", "created_at")
})

var SharedSkill = Type("SharedSkill", func() {
	Description("The public view of a shared skill. It deliberately carries no project, organization, or user identifiers.")

	Attribute("name", String, "The normalized skill name.")
	Attribute("display_name", String, "The user-facing skill name.")
	Attribute("summary", String, "The optional skill summary.")
	Attribute("content", String, "The latest SKILL.md content.")
	Attribute("updated_at", String, "When the shared content was last updated.", func() {
		Format(FormatDateTime)
	})
	Attribute("cache_control", String, "The Cache-Control response header.")
	Attribute("x_robots_tag", String, "The X-Robots-Tag response header.")
	Attribute("referrer_policy", String, "The Referrer-Policy response header.")
	Required("name", "display_name", "content", "updated_at")
})

var SkillValidationError = Type("SkillValidationError", func() {
	Meta("struct:pkg:path", "types")
	Description("A validation problem found in an uploaded skill manifest.")

	Attribute("code", String, "A stable validation error code.")
	Attribute("field", String, "The manifest field associated with the problem.")
	Attribute("message", String, "A human-readable explanation of the problem.")
	Required("code", "field", "message")
})

var Skill = Type("Skill", func() {
	Meta("struct:pkg:path", "types")
	Description("An active project skill. All API reads return active skills, and archive returns an empty response.")

	Attribute("id", String, "The skill ID.", func() {
		Format(FormatUUID)
	})
	Attribute("project_id", String, "The project that owns the skill.", func() {
		Format(FormatUUID)
	})
	Attribute("name", String, "The normalized project-unique skill name.")
	Attribute("display_name", String, "The user-facing registry name.")
	Attribute("summary", String, "The optional registry summary.")
	Attribute("source_kind", String, "How the skill entered the registry.")
	Attribute("classification", String, "The skill classification.")
	Attribute("tags", ArrayOf(String), "Registry tags for categorizing the skill.")
	Attribute("latest_version_id", String, "The current version ID. Authored versions rank above captured ones, then by effective promotion time. Use it as expected_latest_version_id on writes.", func() {
		Format(FormatUUID)
	})
	Attribute("version_count", Int64, "The number of immutable versions recorded for the skill.")
	Attribute("has_valid_version", Boolean, "Whether the skill has a valid version an unpinned distribution can resolve to. A skill with an authored version resolves only to authored versions; a skill with only captured versions resolves to its newest valid captured version.")
	Attribute("first_seen_at", String, "When this skill was first activated.", func() { Format(FormatDateTime) })
	Attribute("last_seen_at", String, "When this skill was most recently activated.", func() { Format(FormatDateTime) })
	Attribute("seen_count", Int64, "The number of reconciled activations observed for this skill.")
	Attribute("last_loaded_over_mcp_at", String, "When an agent last loaded the skill over MCP from a Speakeasy-hosted server, absent when it never has. Returned by list and get only.", func() { Format(FormatDateTime) })
	Attribute("share_token", String, "The active public share token, absent when the skill is not shared.")
	Attribute("created_at", String, "When the skill was created.", func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, "When the skill was last updated.", func() {
		Format(FormatDateTime)
	})

	Required("id", "project_id", "name", "display_name", "source_kind", "classification", "tags", "version_count", "has_valid_version", "seen_count", "created_at", "updated_at")
})

var SkillVersion = Type("SkillVersion", func() {
	Meta("struct:pkg:path", "types")
	Description("An immutable version of a skill manifest.")

	Attribute("id", String, "The skill version ID.", func() {
		Format(FormatUUID)
	})
	Attribute("skill_id", String, "The skill that owns this version.", func() {
		Format(FormatUUID)
	})
	Attribute("content", String, "The exact uploaded SKILL.md content.")
	Attribute("canonical_sha256", String, "The SHA-256 digest that identifies the version: it covers the canonicalized SKILL.md plus the path and bytes of each supporting file. For a version without supporting files it equals the digest of the canonicalized SKILL.md alone.")
	Attribute("raw_sha256", String, "The SHA-256 digest of the exact uploaded SKILL.md content.")
	Attribute("description", String, "The optional description from this manifest version.")
	Attribute("metadata", MapOf(String, Any), "Metadata parsed from this manifest version.")
	Attribute("frontmatter", MapOf(String, Any), "All top-level frontmatter fields parsed from this manifest version.")
	Attribute("spec_valid", Boolean, "Whether this manifest version conforms to the Agent Skills specification.")
	Attribute("validation_errors", ArrayOf(SkillValidationError), "Specification validation problems recorded for this manifest version.")
	Attribute("derived_from_version_id", String, "The source version this version was derived from.", func() { Format(FormatUUID) })
	Attribute("created_at", String, "When this immutable version was recorded.", func() {
		Format(FormatDateTime)
	})
	Attribute("created_by_user_id", String, "The user that recorded this version.")
	Attribute("first_seen_at", String, "When this exact version was first activated.", func() { Format(FormatDateTime) })
	Attribute("last_seen_at", String, "When this exact version was most recently activated.", func() { Format(FormatDateTime) })
	Attribute("seen_count", Int64, "The number of activations attributed to this exact version.")
	Attribute("files", ArrayOf(SkillFile), "The supporting files stored with this version besides SKILL.md, sorted by path. Fetch a file's bytes with getVersionFile.")

	Required("id", "skill_id", "content", "canonical_sha256", "raw_sha256", "metadata", "frontmatter", "spec_valid", "validation_errors", "created_at", "created_by_user_id", "seen_count", "files")
})

var SkillFileInput = Type("SkillFileInput", func() {
	Meta("struct:pkg:path", "types")
	Description("A supporting file of a skill directory, such as a script, reference document, or asset.")

	Attribute("path", String, "The slash-separated path relative to the skill root, for example references/REFERENCE.md. Must be a clean relative path of at most 512 bytes and must not be SKILL.md.", func() {
		MinLength(1)
		MaxLength(512)
	})
	Attribute("content", Bytes, "The exact file bytes, base64-encoded in JSON. At most 5 MiB per file.", func() {
		MaxLength(5 * 1024 * 1024)
	})
	Attribute("content_type", String, "The media type of the file, at most 255 bytes. Inferred from the path extension and content when omitted. It is not part of the version's identity, so changing only a file's media type does not record a new version.", func() {
		MaxLength(255)
	})
	Required("path", "content")
})

var SkillFile = Type("SkillFile", func() {
	Meta("struct:pkg:path", "types")
	Description("Metadata of a supporting file stored with a skill version.")

	Attribute("path", String, "The slash-separated path relative to the skill root.")
	Attribute("sha256", String, "The lowercase hex SHA-256 of the file bytes.")
	Attribute("size_bytes", Int64, "The file size in bytes.")
	Attribute("content_type", String, "The media type of the file.")
	Required("path", "sha256", "size_bytes", "content_type")
})

var SkillVersionFileContent = Type("SkillVersionFileContent", func() {
	Meta("struct:pkg:path", "types")
	Description("A supporting file of a skill version, including its bytes.")

	Attribute("path", String, "The slash-separated path relative to the skill root.")
	Attribute("content_type", String, "The media type of the file.")
	Attribute("sha256", String, "The lowercase hex SHA-256 of the file bytes.")
	Attribute("size_bytes", Int64, "The file size in bytes.")
	Attribute("content", Bytes, "The exact file bytes, base64-encoded in JSON.")
	Required("path", "content_type", "sha256", "size_bytes", "content")
})

var SkillEditSuggestion = Type("SkillEditSuggestion", func() {
	Meta("struct:pkg:path", "types")
	Description("A proposed edit to an existing project skill.")

	Attribute("id", String, "The suggestion ID.", func() { Format(FormatUUID) })
	Attribute("skill_id", String, "The skill targeted by the suggestion.", func() { Format(FormatUUID) })
	Attribute("skill_name", String, "The canonical skill name.")
	Attribute("skill_display_name", String, "The user-facing skill name.")
	Attribute("base_version_id", String, "The version the suggestion was generated from.", func() { Format(FormatUUID) })
	Attribute("changes", ArrayOf(SkillEditSuggestionChange), "The separate changes proposed, each reviewable on its own.")
	Attribute("proposed_content", String, "The complete SKILL.md content produced by taking every proposed change.")
	Attribute("applies_cleanly", Boolean, "Whether every proposed change still applies to the base version.")
	Attribute("rationale", String, "Why the edit was proposed, covering the suggestion as a whole.")
	Attribute("status", String, "The suggestion state.", func() { Enum("open", "approved", "dismissed", "superseded") })
	Attribute("feedback_count", Int64, "Feedback records the suggestion was generated from.")
	Attribute("feedback_session_count", Int64, "Distinct sessions that reported the feedback behind the suggestion.")
	Attribute("scored_session_count", Int64, "Scored sessions considered by the suggestion.")
	Attribute("approved_by_user_id", String, "The user that approved the suggestion, when present.")
	Attribute("approved_at", String, "When the suggestion was approved, when present.", func() { Format(FormatDateTime) })
	Attribute("created_at", String, "When the suggestion was created.", func() { Format(FormatDateTime) })
	Attribute("updated_at", String, "When the suggestion was last updated.", func() { Format(FormatDateTime) })

	Required("id", "skill_id", "skill_name", "skill_display_name", "base_version_id", "changes", "proposed_content", "applies_cleanly", "rationale", "status", "feedback_count", "feedback_session_count", "scored_session_count", "created_at", "updated_at")
})

var SkillEditSuggestionChange = Type("SkillEditSuggestionChange", func() {
	Meta("struct:pkg:path", "types")
	Description("One self-contained edit proposed by a suggestion, applied and reviewed on its own.")

	Attribute("id", String, "The change ID.", func() { Format(FormatUUID) })
	Attribute("suggestion_id", String, "The suggestion the change belongs to.", func() { Format(FormatUUID) })
	Attribute("proposed_diff", String, "The change as a unified diff against the content the changes before it produce.")
	Attribute("rationale", String, "Why this change alone was proposed.")
	Attribute("applies_cleanly", Boolean, "Whether the change still applies.")
	Attribute("feedback_count", Int64, "Feedback records cited as the reason for this change.")
	Attribute("feedback_session_count", Int64, "Distinct sessions that reported the feedback behind this change.")
	Attribute("created_at", String, "When the change was recorded.", func() { Format(FormatDateTime) })
	Attribute("path", String, "The file the change edits, relative to the skill root: SKILL.md or a supporting file such as references/REFERENCE.md.")

	Required("id", "suggestion_id", "proposed_diff", "rationale", "applies_cleanly", "feedback_count", "feedback_session_count", "created_at", "path")
})

var SkillFeedbackSource = Type("SkillFeedbackSource", String, func() {
	Description("Where skill feedback was recorded.")
	Meta("openapi:typename", "SkillFeedbackSource")
})

var SkillFeedbackOutcome = Type("SkillFeedbackOutcome", String, func() {
	Description("The reported skill feedback outcome.")
	Enum("helped", "partially_helped", "did_not_help", "misleading", "harmful")
	Meta("openapi:typename", "SkillFeedbackOutcome")
})

var SkillFeedback = Type("SkillFeedback", func() {
	Description("A privacy-minimized feedback row for a skill.")
	Attribute("id", String, "The feedback ID.", func() { Format(FormatUUID) })
	Attribute("source", SkillFeedbackSource, "Where the feedback was recorded.")
	Attribute("outcome", SkillFeedbackOutcome, "The reported outcome.")
	Attribute("note", String, "An optional feedback note.")
	Attribute("skill_version_id", String, "The attributed skill version, when known.", func() { Format(FormatUUID) })
	Attribute("reviewed_at", String, "When automated suggestion analysis reviewed this feedback.", func() { Format(FormatDateTime) })
	Attribute("created_at", String, "When the feedback was recorded.", func() { Format(FormatDateTime) })
	Required("id", "source", "outcome", "created_at")
})

var SkillFeedbackCounts = Type("SkillFeedbackCounts", func() {
	Description("All-time outcome counts for resolved feedback on a skill.")
	Attribute("total", Int64)
	Attribute("helped", Int64)
	Attribute("partially_helped", Int64)
	Attribute("did_not_help", Int64)
	Attribute("misleading", Int64)
	Attribute("harmful", Int64)
	Required("total", "helped", "partially_helped", "did_not_help", "misleading", "harmful")
})

var SkillFeedbackMetrics = Type("SkillFeedbackMetrics", func() {
	Description("Feedback collection and suggestion conversion metrics for a skill.")
	Attribute("window_start", String, "The start of the rolling collection window.", func() { Format(FormatDateTime) })
	Attribute("window_end", String, "The end of the rolling collection window.", func() { Format(FormatDateTime) })
	Attribute("feedback_in_window", Int64, "Feedback recorded during the collection window.")
	Attribute("activations_in_window", Int64, "Resolved skill activations during the collection window.")
	Attribute("feedback_activations_in_window", Int64, "Resolved activations paired to feedback during the collection window.")
	Attribute("unreviewed", Int64, "Feedback not yet reviewed by suggestion analysis.")
	Attribute("converted", Int64, "All-time feedback linked to a generated suggestion.")
	Required("window_start", "window_end", "feedback_in_window", "activations_in_window", "feedback_activations_in_window", "unreviewed", "converted")
})

var SkillFeedbackTimelinePoint = Type("SkillFeedbackTimelinePoint", func() {
	Description("Feedback volume for one UTC day.")
	Attribute("bucket_start", String, "The start of the UTC day.", func() { Format(FormatDateTime) })
	Attribute("feedback_count", Int64)
	Required("bucket_start", "feedback_count")
})

var ListSkillFeedbackResult = Type("ListSkillFeedbackResult", func() {
	Description("Outcome counts, collection metrics, a 30-day timeline, and a newest-first page of feedback for a skill.")
	Attribute("counts", SkillFeedbackCounts)
	Attribute("metrics", SkillFeedbackMetrics)
	Attribute("timeline", ArrayOf(SkillFeedbackTimelinePoint))
	Attribute("feedback", ArrayOf(SkillFeedback))
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("counts", "metrics", "timeline", "feedback")
})

var ListSkillSuggestionFeedbackResult = Type("ListSkillSuggestionFeedbackResult", func() {
	Description("The agent feedback a suggestion was generated from, newest first.")
	Attribute("feedback", ArrayOf(SkillFeedback), "The feedback records linked to the suggestion.")
	Required("feedback")
})

var ListSkillSuggestionsResult = Type("ListSkillSuggestionsResult", func() {
	Description("A page of open skill edit suggestions.")
	Attribute("suggestions", ArrayOf(SkillEditSuggestion), "The open suggestions in this page.")
	Attribute("total_open_count", Int64, "The total number of matching open suggestions, independent of pagination.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("suggestions", "total_open_count")
})

var ApproveSkillSuggestionResult = Type("ApproveSkillSuggestionResult", func() {
	Description("The result of approving one suggestion.")
	Attribute("suggestion", SkillEditSuggestion, "The resulting suggestion state.")
	Attribute("outcome", String, "Whether the suggestion created a version, created one and stayed open carrying its remaining changes, or was stale.", func() { Enum("applied", "partially_applied", "superseded") })
	Attribute("version", SkillVersion, "The created version for an applied approval.")
	Required("suggestion", "outcome")
})

var SkillSuggestionApprovalItem = Type("SkillSuggestionApprovalItem", func() {
	Description("The result of one item in a bulk suggestion approval.")
	Attribute("suggestion_id", String, "The suggestion ID.", func() { Format(FormatUUID) })
	Attribute("skill_id", String, "The targeted skill ID.", func() { Format(FormatUUID) })
	Attribute("skill_name", String, "The canonical skill name.")
	Attribute("skill_display_name", String, "The user-facing skill name.")
	Attribute("outcome", String, "The item's processing outcome.", func() { Enum("applied", "superseded", "conflict", "failed") })
	Attribute("resulting_version_id", String, "The created version for an applied item.", func() { Format(FormatUUID) })
	Attribute("message", String, "A safe explanation for a conflict or failure.")
	Required("suggestion_id", "skill_id", "skill_name", "skill_display_name", "outcome")
})

var ApproveAllSkillSuggestionsResult = Type("ApproveAllSkillSuggestionsResult", func() {
	Description("Per-item outcomes for the snapshotted open suggestions.")
	Attribute("items", ArrayOf(SkillSuggestionApprovalItem), "The outcomes in snapshot order.")
	Required("items")
})

var SkillAdoption = Type("SkillAdoption", func() {
	Description("Activation adoption metrics for a skill.")
	Attribute("window_start", String, "Start of the rolling adoption window.", func() { Format(FormatDateTime) })
	Attribute("window_end", String, "End of the rolling adoption window.", func() { Format(FormatDateTime) })
	Attribute("distinct_hostnames", Int64, "Distinct non-empty hostnames that activated the skill during the rolling window.")
	Attribute("activations_in_window", Int64, "Activations observed during the rolling window.")
	Required("window_start", "window_end", "distinct_hostnames", "activations_in_window")
})

var SkillSightingTimelinePoint = Type("SkillSightingTimelinePoint", func() {
	Description("A UTC-day activation bucket for one attributed skill version.")
	Attribute("bucket_start", String, "Start of the UTC day.", func() { Format(FormatDateTime) })
	Attribute("skill_version_id", String, "The attributed skill version, absent when the observation could not be resolved to a version.", func() { Format(FormatUUID) })
	Attribute("activation_count", Int64, "Activations observed during the day.")
	Required("bucket_start", "activation_count")
})

var SkillDrift = Type("SkillDrift", func() {
	Description("Active-machine convergence against the skill's plugin distribution target.")
	Attribute("window_start", String, "Start of the active-machine window.", func() { Format(FormatDateTime) })
	Attribute("window_end", String, "End of the active-machine window.", func() { Format(FormatDateTime) })
	Attribute("target_state", String, "Whether the skill has no distribution target, one target, or conflicting targets.", func() {
		Enum("not_distributed", "single", "ambiguous")
	})
	Attribute("target_version_ids", ArrayOf(String, func() { Format(FormatUUID) }), "Distinct versions targeted by active plugin distributions.")
	Attribute("active_machines", Int64, "Machines that activated the skill during the window.")
	Attribute("on_target_machines", Int64, "Active machines whose latest activation used the target version.")
	Attribute("drifted_machines", Int64, "Active machines whose latest attributed activation used another version.")
	Attribute("indeterminate_machines", Int64, "Active machines without a version or without one unambiguous target.")
	Required("window_start", "window_end", "target_state", "target_version_ids", "active_machines", "on_target_machines", "drifted_machines", "indeterminate_machines")
})

var UnknownSkillActivation = Type("UnknownSkillActivation", func() {
	Description("A completed activation that could not be attributed to a skill version.")
	Attribute("id", String, "The activation observation ID.", func() { Format(FormatUUID) })
	Attribute("skill_name", String, "The skill name reported by the agent.")
	Attribute("provider", String, "The agent provider that reported the activation.")
	Attribute("source", String, "The optional provider-specific source.")
	Attribute("source_level", String, "The optional source precedence level.")
	Attribute("seen_at", String, "When the activation occurred.", func() { Format(FormatDateTime) })
	Attribute("reason", String, "Why exact version attribution failed.", func() {
		Enum("invalid_name", "unresolved_hash", "ambiguous_hash")
	})
	Required("id", "skill_name", "provider", "seen_at", "reason")
})

var SkillDistribution = Type("SkillDistribution", func() {
	Meta("struct:pkg:path", "types")
	Description("An active plugin or assistant distribution of a project skill.")

	Attribute("id", String, "The distribution ID.", func() { Format(FormatUUID) })
	Attribute("project_id", String, "The project that owns the distribution.", func() { Format(FormatUUID) })
	Attribute("skill_id", String, "The distributed skill ID.", func() { Format(FormatUUID) })
	Attribute("skill_name", String, "The canonical name of the distributed skill.")
	Attribute("skill_display_name", String, "The display name of the distributed skill.")
	Attribute("plugin_id", String, "The plugin that carries the skill.", func() { Format(FormatUUID) })
	Attribute("plugin_name", String, "The name of the plugin that carries the skill.")
	Attribute("assistant_id", String, "The assistant that carries the skill.", func() { Format(FormatUUID) })
	Attribute("assistant_name", String, "The name of the assistant that carries the skill.")
	Attribute("pinned_version_id", String, "The pinned version, absent when tracking the latest valid version.", func() { Format(FormatUUID) })
	Attribute("resolved_version_id", String, "The version currently targeted by this distribution.", func() { Format(FormatUUID) })
	Attribute("channel", String, "The distribution channel.", func() { Enum("plugin", "assistant") })
	Attribute("created_by_user_id", String, "The user that created the distribution.")
	Attribute("created_at", String, "When the distribution was created.", func() { Format(FormatDateTime) })
	Attribute("updated_at", String, "When the distribution configuration last changed.", func() { Format(FormatDateTime) })
	Attribute("last_loaded_over_mcp_at", String, "When an agent last loaded the skill over MCP from a Speakeasy-hosted server, absent when it never has. Loads are counted per skill, not per distribution.", func() { Format(FormatDateTime) })

	Required("id", "project_id", "skill_id", "skill_name", "skill_display_name", "resolved_version_id", "channel", "created_by_user_id", "created_at", "updated_at")
})

var PluginSkillDistribution = Type("PluginSkillDistribution", func() {
	Meta("struct:pkg:path", "types")
	Description("An active plugin distribution of a project skill.")

	Attribute("id", String, "The distribution ID.", func() { Format(FormatUUID) })
	Attribute("project_id", String, "The project that owns the distribution.", func() { Format(FormatUUID) })
	Attribute("skill_id", String, "The distributed skill ID.", func() { Format(FormatUUID) })
	Attribute("skill_name", String, "The canonical name of the distributed skill.")
	Attribute("skill_display_name", String, "The display name of the distributed skill.")
	Attribute("plugin_id", String, "The plugin that carries the skill.", func() { Format(FormatUUID) })
	Attribute("plugin_name", String, "The name of the plugin that carries the skill.")
	Attribute("pinned_version_id", String, "The pinned version, absent when tracking the latest valid version.", func() { Format(FormatUUID) })
	Attribute("resolved_version_id", String, "The version currently targeted by this distribution. Absent when the distribution has no version it can serve: a skill with an authored version never resolves an unpinned distribution to a captured version.", func() { Format(FormatUUID) })
	Attribute("channel", String, "The distribution channel.", func() { Enum("plugin") })
	Attribute("created_by_user_id", String, "The user that created the distribution.")
	Attribute("created_at", String, "When the distribution was created.", func() { Format(FormatDateTime) })
	Attribute("updated_at", String, "When the distribution configuration last changed.", func() { Format(FormatDateTime) })
	Attribute("last_loaded_over_mcp_at", String, "When an agent last loaded the skill over MCP from a Speakeasy-hosted server, absent when it never has. Loads are counted per skill, not per distribution.", func() { Format(FormatDateTime) })

	Required("id", "project_id", "skill_id", "skill_name", "skill_display_name", "plugin_id", "plugin_name", "channel", "created_by_user_id", "created_at", "updated_at")
})

var ListSkillDistributionsResult = Type("ListSkillDistributionsResult", func() {
	Description("A page of active plugin skill distributions for the current project.")

	Attribute("distributions", ArrayOf(PluginSkillDistribution), "The active plugin skill distributions in this page.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("distributions")
})

var SkillLink = Type("SkillLink", func() {
	Meta("struct:pkg:path", "types")
	Description("A live link from a project skill to the MCP surface that serves it over MCP.")

	Attribute("id", String, "The link ID.", func() { Format(FormatUUID) })
	Attribute("skill_id", String, "The linked skill ID.", func() { Format(FormatUUID) })
	Attribute("skill_name", String, "The canonical name of the linked skill.")
	Attribute("skill_display_name", String, "The display name of the linked skill.")
	Attribute("target_kind", String, "The kind of MCP surface that serves the skill.", func() {
		Enum("mcp_server", "meta_mcp_server", "organization_gateway")
	})
	Attribute("mcp_server_id", String, "The MCP server that serves the skill, for an mcp_server link.", func() { Format(FormatUUID) })
	Attribute("meta_mcp_server_id", String, "The gateway that serves the skill, for a meta_mcp_server link.", func() { Format(FormatUUID) })
	Attribute("target_name", String, "The name of the MCP server or gateway, absent for the organization gateway.")
	Attribute("pinned_version_id", String, "The pinned version, absent when serving the latest valid version.", func() { Format(FormatUUID) })
	Attribute("has_valid_version", Boolean, "Whether the link has a version it can serve. False when it follows the latest version and the skill has authored versions but none of them is valid: the link serves nothing, so unless another link serves the skill on the same surface, loading it there fails until a valid version is recorded or one is pinned.")
	Attribute("created_at", String, "When the link was created.", func() { Format(FormatDateTime) })

	Required("id", "skill_id", "skill_name", "skill_display_name", "target_kind", "has_valid_version", "created_at")
})

var ListSkillLinksResult = Type("ListSkillLinksResult", func() {
	Description("A page of live skill links for the current project.")

	Attribute("links", ArrayOf(SkillLink), "The live skill links in this page.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("links")
})

var RecordSkillResult = Type("RecordSkillResult", func() {
	Description("The result of recording an uploaded skill manifest, including whether the operation created either resource.")

	Attribute("skill", Skill, "The recorded skill.")
	Attribute("version", SkillVersion, "The resulting immutable skill version.")
	Attribute("created_skill", Boolean, "Whether this request created the skill.")
	Attribute("created_version", Boolean, "Whether this request created a new immutable version rather than resolving to an existing canonical version.")
	Required("skill", "version", "created_skill", "created_version")
})

var SkillPromptInjectionFinding = Type("SkillPromptInjectionFinding", func() {
	Description("A prompt-injection finding for the current skill version. Raw matched content is intentionally omitted.")

	Attribute("rule_id", String, "The rule that produced the finding.")
	Attribute("description", String, "Why the current skill version was flagged.")
	Attribute("confidence", Float64, "The classifier confidence from 0 to 1.", func() {
		Minimum(0)
		Maximum(1)
	})
	Required("rule_id", "description", "confidence")
})

var GetSkillResult = Type("GetSkillResult", func() {
	Description("An active skill and its current version.")

	Attribute("skill", Skill, "The skill.")
	Attribute("latest_version", SkillVersion, "The current immutable version. Authored versions rank above captured ones, then by effective promotion time.")
	Attribute("adoption", SkillAdoption, "Activation adoption metrics.")
	Attribute("sighting_timeline", ArrayOf(SkillSightingTimelinePoint), "Daily activations by attributed version in the adoption window.")
	Attribute("drift", SkillDrift, "Active-machine version convergence.")
	Attribute("assistant_count", Int64, "The number of active, non-deleted assistants using the skill.")
	Attribute("prompt_injection_findings", ArrayOf(SkillPromptInjectionFinding), "Open prompt-injection findings for the current skill version.")
	Required("skill", "adoption", "sighting_timeline", "drift", "assistant_count", "prompt_injection_findings")
})

var ListSkillsResult = Type("ListSkillsResult", func() {
	Description("A page of active project skills.")

	Attribute("skills", ArrayOf(Skill), "The active skills in this page.")
	Attribute("total_count", Int64, "The total number of active skills matching the filters.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("skills", "total_count")
})

var ListSkillVersionsResult = Type("ListSkillVersionsResult", func() {
	Description("A page of immutable skill versions.")

	Attribute("versions", ArrayOf(SkillVersion), "The skill versions in this page.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("versions")
})

var ListUnknownSkillActivationsResult = Type("ListUnknownSkillActivationsResult", func() {
	Description("A page of terminal skill activations without exact version attribution.")
	Attribute("activations", ArrayOf(UnknownSkillActivation), "Unknown activations in this page.")
	Attribute("next_cursor", String, "Cursor for the next page; absent when exhausted.")
	Required("activations")
})
