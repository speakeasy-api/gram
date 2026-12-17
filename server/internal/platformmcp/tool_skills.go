//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/speakeasy-api/gram/server/internal/authz"
)

type ListSkillsToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	Search      string `json:"search,omitempty" jsonschema:"optional case-insensitive search over skill names and summaries"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"pagination cursor returned by a previous list_skills call"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum skills to return; defaults to 50 and is capped at 100"`
}

type GetSkillToolInput struct {
	ProjectSlug    string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID        string `json:"skill_id" jsonschema:"skill ID returned by list_skills"`
	IncludeContent bool   `json:"include_content,omitempty" jsonschema:"include the latest version's SKILL.md content; off by default because a manifest is up to 64 KiB"`
}

type GetSkillFileToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID     string `json:"skill_id" jsonschema:"skill ID returned by list_skills"`
	VersionID   string `json:"version_id" jsonschema:"skill version ID, from get_skill or list_skill_versions"`
	Path        string `json:"path" jsonschema:"the supporting file's path relative to the skill root, exactly as the version's files list reports it, for example references/REFERENCE.md"`
}

type ListSkillVersionsToolInput struct {
	ProjectSlug    string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID        string `json:"skill_id" jsonschema:"skill ID returned by list_skills"`
	IncludeContent bool   `json:"include_content,omitempty" jsonschema:"include each version's SKILL.md content; off by default because a manifest is up to 64 KiB"`
	Cursor         string `json:"cursor,omitempty" jsonschema:"pagination cursor returned by a previous list_skill_versions call"`
	Limit          int    `json:"limit,omitempty" jsonschema:"maximum versions to return; defaults to 50 and is capped at 100"`
}

type ListSkillFeedbackToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID     string `json:"skill_id" jsonschema:"skill ID returned by list_skills"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"pagination cursor returned by a previous list_skill_feedback call"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum feedback records to return; defaults to 20 and is capped at 50"`
}

type ListSkillSuggestionsToolInput struct {
	ProjectSlug            string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID                string `json:"skill_id,omitempty" jsonschema:"optional skill ID returned by list_skills; omit to review suggestions across the project"`
	IncludeProposedContent bool   `json:"include_proposed_content,omitempty" jsonschema:"include each complete proposed SKILL.md; off by default because a manifest is up to 64 KiB"`
	OmitDiffs              bool   `json:"omit_diffs,omitempty" jsonschema:"leave each change's proposed diff out; every other field, including its ID, rationale, whether it applies cleanly, and its feedback counts, is still returned. Use to triage a large queue, then read one skill's suggestions with diffs"`
	Cursor                 string `json:"cursor,omitempty" jsonschema:"pagination cursor returned by a previous list_skill_suggestions call"`
	Limit                  int    `json:"limit,omitempty" jsonschema:"maximum suggestions to return; defaults to 20 and is capped at 50"`
}

type ListSkillSuggestionFeedbackToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	ChangeID    string `json:"change_id" jsonschema:"change ID returned inside list_skill_suggestions"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum linked feedback records to return; defaults to 20 and is capped at 50"`
}

type ApproveSkillSuggestionToolInput struct {
	ProjectSlug           string               `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SuggestionID          string               `json:"suggestion_id" jsonschema:"suggestion ID returned by list_skill_suggestions"`
	ChangeIDs             []string             `json:"change_ids,omitempty" jsonschema:"IDs of the reviewed changes to take, from list_skill_suggestions; name every change to take the whole suggestion. With content, name only the reviewed changes to supporting files to apply on top of it. One of change_ids or content is required"`
	Content               string               `json:"content,omitempty" jsonschema:"complete edited SKILL.md to record instead of the proposed changes, at most 65536 UTF-8 bytes; use when the user corrected the suggestion. When the suggestion also changes supporting files, name the ones to take in change_ids. One of change_ids or content is required"`
	Files                 []SkillFileToolInput `json:"files,omitempty" jsonschema:"supporting files of the new version besides SKILL.md. Omit to keep the files of the version the suggestion was written against with any taken changes to them applied, pass an empty list to remove them all, or pass the complete new set; at most 100 files. Through this tool the whole call, SKILL.md included, must fit in 64 KiB, so send larger files or binary assets through the skills management API method skills.approveSuggestion or the dashboard. Refused when change_ids takes a change to a supporting file"`
	ExpectedBaseVersionID string               `json:"expected_base_version_id,omitempty" jsonschema:"the suggestion's base_version_id from the list_skill_suggestions result the user reviewed. If another approval has since rebased the suggestion onto a newer version, nothing is recorded and you must review it again"`
	Confirmed             bool                 `json:"confirmed" jsonschema:"set true only after the user explicitly confirms recording this new version of this exact skill"`
}

type DismissSkillSuggestionToolInput struct {
	ProjectSlug  string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SuggestionID string `json:"suggestion_id" jsonschema:"suggestion ID returned by list_skill_suggestions"`
	Confirmed    bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms discarding this suggestion"`
}

// SkillFileToolInput is one supporting file of a skill directory. Text files
// pass content; binary files pass content_base64.
type SkillFileToolInput struct {
	Path          string `json:"path" jsonschema:"slash-separated path relative to the skill root, for example references/REFERENCE.md or scripts/run.py; at most 512 bytes, no leading slash, no . or .. segments, and never SKILL.md"`
	Content       string `json:"content,omitempty" jsonschema:"the file's text, for text files such as Markdown, scripts, and YAML. Set exactly one of content or content_base64; an empty string is an empty file"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"the file's bytes, standard base64-encoded, for binary files such as images. Set exactly one of content or content_base64"`
	ContentType   string `json:"content_type,omitempty" jsonschema:"optional media type; inferred from the path extension when omitted"`

	// contentSet and contentBase64Set record which byte source the JSON
	// named, so an explicitly empty field (a zero-byte file) is told apart
	// from one that was left out.
	contentSet       bool
	contentBase64Set bool
}

// UnmarshalJSON decodes a supporting file and records which of content and
// content_base64 were present, even when empty.
func (f *SkillFileToolInput) UnmarshalJSON(data []byte) error {
	type plain SkillFileToolInput
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("decode skill file: %w", err)
	}
	var presence struct {
		Content       *string `json:"content"`
		ContentBase64 *string `json:"content_base64"`
	}
	if err := json.Unmarshal(data, &presence); err != nil {
		return fmt.Errorf("decode skill file content fields: %w", err)
	}
	*f = SkillFileToolInput(decoded)
	f.contentSet = presence.Content != nil
	f.contentBase64Set = presence.ContentBase64 != nil
	return nil
}

// hasContent and hasContentBase64 report whether a byte source was given:
// named in the JSON, or nonempty when the input was built in code.
func (f SkillFileToolInput) hasContent() bool { return f.contentSet || f.Content != "" }
func (f SkillFileToolInput) hasContentBase64() bool {
	return f.contentBase64Set || f.ContentBase64 != ""
}

type CreateSkillToolInput struct {
	ProjectSlug string               `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	Content     string               `json:"content" jsonschema:"the complete SKILL.md, including YAML frontmatter and instructions; at most 65536 UTF-8 bytes"`
	Files       []SkillFileToolInput `json:"files,omitempty" jsonschema:"optional supporting files stored with SKILL.md, such as scripts/, references/ and assets/ entries; at most 100 files. Through this tool the whole call, SKILL.md included, must fit in 64 KiB, so send larger files or binary assets through the skills management API method skills.create or the dashboard"`
}

type ProposeSkillChangeToolInput struct {
	ProjectSlug             string               `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID                 string               `json:"skill_id" jsonschema:"skill ID returned by list_skills"`
	Title                   string               `json:"title" jsonschema:"short summary of the change for the person who reviews it, at most 200 characters"`
	Description             string               `json:"description,omitempty" jsonschema:"why the change is proposed, at most 4000 characters"`
	Content                 string               `json:"content" jsonschema:"the complete replacement SKILL.md the change proposes, including YAML frontmatter; at most 65536 UTF-8 bytes"`
	Files                   []SkillFileToolInput `json:"files,omitempty" jsonschema:"the supporting files the change proposes besides SKILL.md. Omit to keep the current version's files, pass an empty list to remove them all, or pass the complete new set; at most 100 files. Through this tool the whole call, SKILL.md included, must fit in 64 KiB, so send larger files or binary assets through the skills management API or the dashboard"`
	ExpectedLatestVersionID string               `json:"expected_latest_version_id,omitempty" jsonschema:"the version the change was written against, from get_skill; the proposal is refused as a conflict if the skill has moved on"`
}

type UpdateSkillMetadataToolInput struct {
	ProjectSlug             string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID                 string `json:"skill_id" jsonschema:"skill ID returned by list_skills"`
	Name                    string `json:"name,omitempty" jsonschema:"new canonical skill name; omitted leaves it unchanged"`
	DisplayName             string `json:"display_name,omitempty" jsonschema:"new user-facing skill name; omitted leaves it unchanged"`
	Summary                 string `json:"summary,omitempty" jsonschema:"new registry summary; omitted leaves it unchanged"`
	ClearSummary            bool   `json:"clear_summary,omitempty" jsonschema:"remove the registry summary instead of replacing it"`
	ExpectedLatestVersionID string `json:"expected_latest_version_id" jsonschema:"the version the caller read before writing, from get_skill; the write is refused as a conflict if the skill has moved on"`
}

type DistributeSkillToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID     string `json:"skill_id" jsonschema:"skill ID returned by list_skills or create_skill"`
	Plugin      string `json:"plugin,omitempty" jsonschema:"exact existing plugin in the project, by ID, slug, or name; exactly one of plugin or assistant is required and there is no implicit default"`
	Assistant   string `json:"assistant,omitempty" jsonschema:"exact existing assistant in the project, by ID or name; exactly one of plugin or assistant is required"`
}

type ListSkillDistributionsToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID     string `json:"skill_id,omitempty" jsonschema:"optional skill ID returned by list_skills; omit to list every distributed skill in the project"`
	Plugin      string `json:"plugin,omitempty" jsonschema:"optional exact existing plugin in the project, by ID, slug, or name; a name matching more than one plugin is refused as ambiguous_target"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"pagination cursor returned by a previous list_skill_distributions call"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum distributions to return; defaults to 20 and is capped at 50"`
}

type UndistributeSkillToolInput struct {
	ProjectSlug    string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID        string `json:"skill_id" jsonschema:"skill ID returned by list_skills or list_skill_distributions"`
	Plugin         string `json:"plugin,omitempty" jsonschema:"exact existing plugin in the project, by ID, slug, or name; exactly one of plugin or assistant is required and there is no implicit default"`
	Assistant      string `json:"assistant,omitempty" jsonschema:"exact existing assistant in the project, by ID or name; exactly one of plugin or assistant is required"`
	Confirmed      bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms taking this skill away from this exact plugin or assistant"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-generated idempotency key, at most 128 characters; reuse only to retry this exact revocation"`
}

type LinkSkillToMCPToolInput struct {
	ProjectSlug     string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID         string `json:"skill_id" jsonschema:"skill ID returned by list_skills or create_skill"`
	TargetKind      string `json:"target_kind" jsonschema:"which kind of MCP surface serves the skill: mcp_server, meta_mcp_server (a gateway), or organization_gateway"`
	MCPServer       string `json:"mcp_server,omitempty" jsonschema:"exact existing MCP server in the project, by ID, slug, or name; required when target_kind is mcp_server and refused otherwise"`
	Gateway         string `json:"gateway,omitempty" jsonschema:"exact existing gateway in the project, by ID or name; required when target_kind is meta_mcp_server and refused otherwise"`
	PinnedVersionID string `json:"pinned_version_id,omitempty" jsonschema:"optional valid version ID from list_skill_versions to serve instead of the latest valid version; omit to follow the latest, which also clears an earlier pin"`
	Confirmed       bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms serving this skill from this exact MCP surface"`
	IdempotencyKey  string `json:"idempotency_key" jsonschema:"caller-generated idempotency key, at most 128 characters; reuse only to retry this exact link"`
}

type UnlinkSkillFromMCPToolInput struct {
	ProjectSlug    string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID        string `json:"skill_id" jsonschema:"skill ID returned by list_skills or list_skill_distributions"`
	TargetKind     string `json:"target_kind" jsonschema:"which kind of MCP surface stops serving the skill: mcp_server, meta_mcp_server (a gateway), or organization_gateway"`
	MCPServer      string `json:"mcp_server,omitempty" jsonschema:"exact existing MCP server in the project, by ID, slug, or name; required when target_kind is mcp_server and refused otherwise"`
	Gateway        string `json:"gateway,omitempty" jsonschema:"exact existing gateway in the project, by ID or name; required when target_kind is meta_mcp_server and refused otherwise"`
	Confirmed      bool   `json:"confirmed" jsonschema:"set true only after the user explicitly confirms that this exact MCP surface stops serving this skill"`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"caller-generated idempotency key, at most 128 characters; reuse only to retry this exact unlink"`
}

type ListSkillInsightsToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	Window      string `json:"window,omitempty" jsonschema:"how far back to look: 1h, 24h, 7d, or 30d (default and maximum)"`
	SortBy      string `json:"sort_by,omitempty" jsonschema:"order the skills by estimated_minutes_saved (default), efficacy, activations, or session_cost"`
	Limit       int    `json:"limit,omitempty" jsonschema:"how many skills to return; defaults to 10 and is capped at 20"`
}

type CompareSkillVersionsToolInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	SkillID     string `json:"skill_id" jsonschema:"the skill whose versions to compare, by ID as returned by list_skills"`
	Window      string `json:"window,omitempty" jsonschema:"how far back to look: 1h, 24h, 7d, or 30d (default and maximum)"`
}

// approveSkillSuggestionAnnotations and dismissSkillSuggestionAnnotations are
// shared by the live and unavailable registrations, so a client sees the same
// safety and retry semantics before and after skills are switched on.
// Approving adds a version rather than removing anything, and a repeat is
// refused once the suggestion is closed; dismissing discards the suggestion
// and settles on the same state when repeated.
func approveSkillSuggestionAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(false), IdempotentHint: false, OpenWorldHint: new(false)}
}

func dismissSkillSuggestionAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)}
}

// skillWriteAnnotations are for create_skill and the unavailable skill write
// tools. create_skill adds a skill and does not remove one. A repeat with
// identical content returns the existing version.
func skillWriteAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(false, true, false)
}

// distributeSkillAnnotations is for distribute_skill. A call on a distribution
// pinned to a version clears the pin, so agents switch to the latest version.
// A repeat settles on the same distribution.
func distributeSkillAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(true, true, false)
}

// updateSkillMetadataAnnotations is for update_skill_metadata. clear_summary
// removes the existing summary. A repeat with the same arguments settles on
// the same metadata.
func updateSkillMetadataAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(true, true, false)
}

// undistributeSkillAnnotations is for undistribute_skill, which stops agents
// loading a skill.
func undistributeSkillAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(true, true, false)
}

// linkSkillToMCPAnnotations and unlinkSkillFromMCPAnnotations are shared by
// the live and unavailable registrations. A repeated link settles on the same
// link, and a repeated unlink finds nothing left to remove. Both are
// destructive: re-linking an existing target replaces its pin, which can
// change or clear the version that target serves.
func linkSkillToMCPAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(true, true, false)
}

func unlinkSkillFromMCPAnnotations() *mcp.ToolAnnotations {
	return writeAnnotations(true, true, false)
}

type skillsRefusalResult struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// skillInsightsToolMeta is shared by the live insight tools and their stubs, so
// a tool keeps one audience and authority whichever one a deployment serves.
// Session cost is organization spend, so like query_skill_usage these are
// administrator reads even though the skills they name are member-readable.
var skillInsightsToolMeta = ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}

// Ranking a project's skills and comparing one skill's versions are two
// questions with two answers, so they are two tools with fixed shapes rather
// than one tool whose result changes with its arguments.
func registerSkillInsightsTools(reg *Registrar, skills *SkillsService) {
	if !skills.insightsValid() {
		for _, tool := range []struct {
			name        string
			title       string
			description string
		}{
			{"list_skill_insights", "Skill Insights", "See which of a project's skills are paying off. This is not switched on for your organization yet."},
			{"compare_skill_versions", "Compare Skill Versions", "See whether a newer version of a skill is doing better than the ones before it. This is not switched on for your organization yet."},
		} {
			addTool(reg, &mcp.Tool{
				Name:        tool.name,
				Title:       tool.title,
				Description: tool.description,
				Annotations: readOnlyAnnotations(),
			}, skillInsightsToolMeta, unavailableTool("skill_insights"))
		}
		return
	}

	addTool(reg, &mcp.Tool{
		Name:        "list_skill_insights",
		Title:       "Skill Insights",
		Description: "See which of a project's skills are paying off. For each skill: how often it was used, how many sessions used it, what those sessions cost, and, for sessions that were scored, how well it did and how much time it saved. Covers the last 30 days unless you ask for a shorter window, and orders by time saved unless you ask for another order. Two things to know when reading the numbers: a session's whole cost counts against every skill used in that session, so costs do not add up across skills; and scores come from a sample of sessions, so a skill with no scores is unmeasured rather than bad. To see how one skill's versions compare with each other, use compare_skill_versions.",
		Annotations: readOnlyAnnotations(),
	}, skillInsightsToolMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillInsightsToolInput) (*mcp.CallToolResult, ListSkillInsightsOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillInsightsOutput, error) {
			return skills.ListSkillInsights(ctx, principal, ListSkillInsightsInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "compare_skill_versions",
		Title:       "Compare Skill Versions",
		Description: "See whether a newer version of one skill is doing better than the versions before it. Name the skill and get the same numbers list_skill_insights gives — uses, sessions, cost, score, time saved — broken down per version, newest first, including versions nobody used. Covers the last 30 days unless you ask for a shorter window. A session's whole cost counts against every version used in that session, so costs do not add up across versions, and scores come from a sample of sessions, so a version with no scores is unmeasured rather than bad.",
		Annotations: readOnlyAnnotations(),
	}, skillInsightsToolMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input CompareSkillVersionsToolInput) (*mcp.CallToolResult, CompareSkillVersionsOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (CompareSkillVersionsOutput, error) {
			return skills.CompareSkillVersions(ctx, principal, CompareSkillVersionsInput(input))
		})
	})
}

func registerSkillsTools(reg *Registrar, skills *SkillsService) {
	addTool(reg, &mcp.Tool{
		Name:        "list_skills",
		Title:       "List Skills",
		Description: "List the skills in a named project, newest change first. A skill is a written set of instructions an agent loads when it applies. Returns names and how many versions each has; the instructions themselves are read separately with get_skill.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillsToolInput) (*mcp.CallToolResult, ListSkillsOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillsOutput, error) {
			return skills.ListSkills(ctx, principal, ListSkillsInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "get_skill",
		Title:       "Get a Skill",
		Description: "Read one skill in a named project. Constraints: set include_content to read the instructions themselves; it is off by default because they run to 64 KiB.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetSkillToolInput) (*mcp.CallToolResult, GetSkillOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (GetSkillOutput, error) {
			return skills.GetSkill(ctx, principal, GetSkillInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "get_skill_file",
		Title:       "Read a Skill's Supporting File",
		Description: "Read one supporting file of a skill version, such as a scripts/, references/ or assets/ entry listed in the files of get_skill or list_skill_versions. Read the same version's SKILL.md with list_skill_versions and include_content; get_skill returns only the latest version's. Text files come back as content and binary files as content_base64. Constraints: a file larger than 256 KiB comes back as metadata only, with content_omitted set; read it in full through the skills management API method skills.getVersionFile.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input GetSkillFileToolInput) (*mcp.CallToolResult, GetSkillFileOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (GetSkillFileOutput, error) {
			return skills.GetSkillFile(ctx, principal, GetSkillFileInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "list_skill_versions",
		Title:       "List Skill Versions",
		Description: "List a skill's versions, newest first. A version is a fixed snapshot of the instructions: it is never edited in place, so a correction is a new version, which propose_skill_change proposes and a merge records.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillVersionsToolInput) (*mcp.CallToolResult, ListSkillVersionsOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillVersionsOutput, error) {
			return skills.ListSkillVersions(ctx, principal, ListSkillVersionsInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "list_skill_feedback",
		Title:       "List Skill Feedback",
		Description: "Review privacy-minimized feedback and outcome trends for one skill in a named project. Returns aggregate counts, a bounded timeline, and feedback rows without user, email, or session identifiers.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillFeedbackToolInput) (*mcp.CallToolResult, ListSkillFeedbackOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillFeedbackOutput, error) {
			return skills.ListSkillFeedback(ctx, principal, ListSkillFeedbackInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "list_skill_suggestions",
		Title:       "List Skill Suggestions",
		Description: "Review open proposed improvements for skills in a named project. Each suggestion includes the base version, separate reviewable changes, rationale, and whether it still applies cleanly. Complete proposed SKILL.md content is opt-in because each manifest can be 64 KiB. Each change's diff is included by default; set omit_diffs to triage a large queue first, then read one skill's suggestions with skill_id. This tool never applies a suggestion. On the Platform MCP, take one with approve_skill_suggestion or discard it with dismiss_skill_suggestion; where those tools are not offered, the user reviews it in the AI Control Plane dashboard.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillSuggestionsToolInput) (*mcp.CallToolResult, ListSkillSuggestionsOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillSuggestionsOutput, error) {
			return skills.ListSkillSuggestions(ctx, principal, ListSkillSuggestionsInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "list_skill_suggestion_feedback",
		Title:       "List Feedback for a Skill Suggestion",
		Description: "Review the privacy-minimized feedback cited by one proposed skill change. Name a change returned by list_skill_suggestions. This tool returns evidence only and never applies the change.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillSuggestionFeedbackToolInput) (*mcp.CallToolResult, ListSkillSuggestionFeedbackOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillSuggestionFeedbackOutput, error) {
			return skills.ListSkillSuggestionFeedback(ctx, principal, ListSkillSuggestionFeedbackInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "approve_skill_suggestion",
		Title:       "Approve a Skill Suggestion",
		Description: "Take a proposed improvement from list_skill_suggestions: record it as the skill's new version and close the suggestion, exactly as approving it in the dashboard does. Name the reviewed changes in change_ids (every change to take the whole suggestion, or some to take only those and leave the rest proposed), or pass content to record a corrected SKILL.md instead of the proposed SKILL.md changes. The new version keeps the supporting files of the version the suggestion was written against, with any taken changes to them applied, unless files is passed. With content, only the supporting-file changes named in change_ids are taken and the rest stay proposed; naming them is required when the suggestion changes supporting files. Each change names the file it edits in path; files cannot be passed while taking a change whose path is not SKILL.md, so either omit files or leave those changes out of change_ids. Tell the user which skill changes and what each taken change does, ask them to confirm out loud, then call this with confirmed: true. Constraints: pass the suggestion's base_version_id as expected_base_version_id; if another approval has rebased the suggestion since you read it, nothing is recorded, so read it again and reconfirm. A change proposed after your review is never taken, because it is not in change_ids. If the skill has moved on since the suggestion was written, nothing is recorded and the suggestion is closed as superseded. The new version reaches the plugins, assistants, and MCP servers or gateways that already carry the skill and track its latest version; nobody new receives it.",
		Annotations: approveSkillSuggestionAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: externalOnly, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillWrite}, func(ctx context.Context, _ *mcp.CallToolRequest, input ApproveSkillSuggestionToolInput) (*mcp.CallToolResult, ApproveSkillSuggestionOutput, error) {
		if !input.Confirmed {
			return skillsRefusal("confirmation_required", "Tell the user which skill will change and what each change you are taking does, ask them to explicitly confirm it, then call this tool again with confirmed: true."), ApproveSkillSuggestionOutput{}, nil
		}
		return skillsToolCall(ctx, func(principal Principal) (ApproveSkillSuggestionOutput, error) {
			return skills.ApproveSkillSuggestion(ctx, principal, ApproveSkillSuggestionInput{
				ProjectSlug:           input.ProjectSlug,
				SuggestionID:          input.SuggestionID,
				ChangeIDs:             input.ChangeIDs,
				Content:               input.Content,
				Files:                 input.Files,
				ExpectedBaseVersionID: input.ExpectedBaseVersionID,
			})
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "dismiss_skill_suggestion",
		Title:       "Dismiss a Skill Suggestion",
		Description: "Discard a proposed improvement from list_skill_suggestions without changing the skill, exactly as dismissing it in the dashboard does. Tell the user which suggestion is being discarded, ask them to confirm out loud, then call this with confirmed: true. Constraints: a suggestion that is already dismissed stays dismissed, so a retry is safe; an approved or superseded suggestion is refused as a conflict.",
		Annotations: dismissSkillSuggestionAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: externalOnly, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillWrite}, func(ctx context.Context, _ *mcp.CallToolRequest, input DismissSkillSuggestionToolInput) (*mcp.CallToolResult, DismissSkillSuggestionOutput, error) {
		if !input.Confirmed {
			return skillsRefusal("confirmation_required", "Tell the user which suggestion will be discarded, ask them to explicitly confirm it, then call this tool again with confirmed: true."), DismissSkillSuggestionOutput{}, nil
		}
		return skillsToolCall(ctx, func(principal Principal) (DismissSkillSuggestionOutput, error) {
			return skills.DismissSkillSuggestion(ctx, principal, DismissSkillSuggestionInput{
				ProjectSlug:  input.ProjectSlug,
				SuggestionID: input.SuggestionID,
			})
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "create_skill",
		Title:       "Create a Skill",
		Description: "Write a new skill in a named project — a set of instructions an agent loads when it applies — from complete SKILL.md content, plus optional supporting files such as scripts/, references/ and assets/ entries. Writing it alone does nothing: no agent loads it until distribute_skill gives it to a plugin or an assistant, or link_skill_to_mcp serves it from an MCP server or gateway. Constraints: an existing active skill with the same normalized name is not changed — identical content and files return its existing version unchanged, and anything else is refused; change an existing skill with propose_skill_change.",
		Annotations: skillWriteAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillWrite}, func(ctx context.Context, _ *mcp.CallToolRequest, input CreateSkillToolInput) (*mcp.CallToolResult, SkillAuthoringResult, error) {
		return skillsToolCall(ctx, func(principal Principal) (SkillAuthoringResult, error) {
			return skills.CreateSkill(ctx, principal, CreateSkillInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "propose_skill_change",
		Title:       "Propose a Change to a Skill",
		Description: "Propose a change to what a skill tells an agent, as a change request holding the complete replacement SKILL.md and supporting files. Proposing changes nothing: the skill keeps its current version, and every plugin, assistant and MCP server keeps serving it, until a person merges the change request on the skill's Change Requests tab in the AI Control Plane dashboard. No tool merges a change request. Supporting files (scripts/, references/, assets/) carry over from the current version unless files is passed; an empty files list removes them. Constraints: content and files identical to the skill's current version are refused, since there is nothing to propose. Each call opens another change request, so do not repeat a call that succeeded. Pass the version you read as expected_latest_version_id, so a change written against an older version is refused instead of proposed over newer edits. To take a change proposed by list_skill_suggestions, use approve_skill_suggestion where it is offered instead.",
		Annotations: writeAnnotations(false, false, false),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillWrite}, func(ctx context.Context, _ *mcp.CallToolRequest, input ProposeSkillChangeToolInput) (*mcp.CallToolResult, SkillChangeProposal, error) {
		return skillsToolCall(ctx, func(principal Principal) (SkillChangeProposal, error) {
			return skills.ProposeSkillChange(ctx, principal, ProposeSkillChangeInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "update_skill_metadata",
		Title:       "Rename a Skill",
		Description: "Rename a skill, or change how it is described in the list — its canonical name, display name, and summary. Nothing here changes what the skill tells an agent to do; that lives in its versions. Constraints: pass the version you read as expected_latest_version_id.",
		Annotations: updateSkillMetadataAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillWrite}, func(ctx context.Context, _ *mcp.CallToolRequest, input UpdateSkillMetadataToolInput) (*mcp.CallToolResult, UpdateSkillMetadataOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (UpdateSkillMetadataOutput, error) {
			return skills.UpdateSkillMetadata(ctx, principal, UpdateSkillMetadataInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "distribute_skill",
		Title:       "Add a Skill to a Plugin or Assistant",
		Description: "Give a skill to one plugin or one assistant in the same project, so agents there start loading it. To serve a skill to agents connected straight to an MCP server or gateway instead, use link_skill_to_mcp. Constraints: name the target exactly — a name matching nothing is refused as not_found and a name matching more than one target as ambiguous_target, with no fallback to the default plugin. Repeat calls settle on the same result rather than adding it twice. This tool always follows the skill's latest version, so it is refused when get_skill reports has_valid_version false; a skill with an authored version never follows a captured version. Pinning a specific version is done in the AI Control Plane dashboard.",
		Annotations: distributeSkillAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input DistributeSkillToolInput) (*mcp.CallToolResult, DistributeSkillOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (DistributeSkillOutput, error) {
			return skills.DistributeSkill(ctx, principal, DistributeSkillInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "list_skill_distributions",
		Title:       "List Where Skills Are Shared",
		Description: "List which plugins carry which skills in a named project — the active distributions, oldest first — with the version each one resolves to and whether it follows the skill's latest version or is pinned. A distribution with no resolved version serves nothing until the skill has a valid authored version. Narrow it to one skill, one plugin, or both. On the first page, served_by also lists the MCP servers and gateways that serve the skill (or every skill, when none is named) over MCP, set with link_skill_to_mcp; it is empty when serving skills over MCP is off for the organization. A served_by link with has_valid_version false serves nothing: unless another link serves that skill on the same surface, the surface does not list it and loading it fails with skill has no valid version to serve until the skill has a valid authored version or the link is pinned. Constraints: this lists plugin distributions; whether an assistant carries a skill is reported per skill by get_skill. Name a plugin exactly — a name matching nothing is refused as not_found and one matching more than one plugin as ambiguous_target.",
		Annotations: readOnlyAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoverySkillRead}, func(ctx context.Context, _ *mcp.CallToolRequest, input ListSkillDistributionsToolInput) (*mcp.CallToolResult, ListSkillDistributionsOutput, error) {
		return skillsToolCall(ctx, func(principal Principal) (ListSkillDistributionsOutput, error) {
			return skills.ListSkillDistributions(ctx, principal, ListSkillDistributionsInput(input))
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "undistribute_skill",
		Title:       "Remove a Skill from a Plugin or Assistant",
		Description: "Take a skill back from one plugin or one assistant in the same project, undoing distribute_skill, so agents there stop loading it. The skill and its versions stay; only that one distribution ends. Tell the user which plugin or assistant loses the skill, ask them to confirm out loud, then call this with confirmed: true. Constraints: name the target exactly — a name matching nothing is refused as not_found and a name matching more than one target as ambiguous_target, with no fallback to the default plugin. A distribution that is already gone is a no-op, so a retry with the same idempotency_key is safe.",
		Annotations: undistributeSkillAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input UndistributeSkillToolInput) (*mcp.CallToolResult, UndistributeSkillOutput, error) {
		if !input.Confirmed {
			return skillsRefusal("confirmation_required", "Tell the user which plugin or assistant will stop carrying this skill, ask them to explicitly confirm it, then call this tool again with confirmed: true."), UndistributeSkillOutput{}, nil
		}
		return skillsToolCall(ctx, func(principal Principal) (UndistributeSkillOutput, error) {
			return skills.UndistributeSkill(ctx, principal, UndistributeSkillInput{
				ProjectSlug:    input.ProjectSlug,
				SkillID:        input.SkillID,
				Plugin:         input.Plugin,
				Assistant:      input.Assistant,
				IdempotencyKey: input.IdempotencyKey,
			})
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "link_skill_to_mcp",
		Title:       "Serve a Skill from an MCP Server",
		Description: "Serve a skill over MCP from one MCP server, one gateway, or the organization gateway in the same project, so agents connected there can load it. A skill served from an MCP server also reaches agents through every gateway that includes that server, for callers who can reach the server there. This is separate from distribute_skill, which puts a skill in a plugin or gives it to an assistant. Tell the user which skill and which MCP surface, and whether it follows the latest version or a pinned one, ask them to confirm out loud, then call this with confirmed: true. Constraints: name the target exactly — a name matching nothing is refused as not_found and one matching more than one surface as ambiguous_target, with nothing picked by default. Repeating the call for the same skill and surface settles on the same link and only changes its pin. Following the latest version is refused when get_skill reports has_valid_version false. Requires serving skills over MCP to be switched on for the organization.",
		Annotations: linkSkillToMCPAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input LinkSkillToMCPToolInput) (*mcp.CallToolResult, LinkSkillToMCPOutput, error) {
		if !input.Confirmed {
			return skillsRefusal("confirmation_required", "Tell the user which skill will be served from which MCP server or gateway, ask them to explicitly confirm it, then call this tool again with confirmed: true."), LinkSkillToMCPOutput{}, nil
		}
		return skillsToolCall(ctx, func(principal Principal) (LinkSkillToMCPOutput, error) {
			return skills.LinkSkillToMCP(ctx, principal, LinkSkillToMCPInput{
				ProjectSlug:     input.ProjectSlug,
				SkillID:         input.SkillID,
				TargetKind:      input.TargetKind,
				MCPServer:       input.MCPServer,
				Gateway:         input.Gateway,
				PinnedVersionID: input.PinnedVersionID,
				IdempotencyKey:  input.IdempotencyKey,
			})
		})
	})

	addTool(reg, &mcp.Tool{
		Name:        "unlink_skill_from_mcp",
		Title:       "Stop Serving a Skill from an MCP Server",
		Description: "Stop one MCP server, gateway, or the organization gateway serving a skill over MCP, undoing link_skill_to_mcp. The skill, its versions, and its plugin and assistant distributions stay. A gateway also serves the skills linked to its member servers, so to stop a gateway serving an inherited skill, unlink it from each member server it is linked to. Tell the user which MCP surface stops serving the skill, ask them to confirm out loud, then call this with confirmed: true. Constraints: name the target exactly, on the same terms as link_skill_to_mcp. A surface that is not serving the skill is a no-op reported as removed: false, so a retry with the same idempotency_key is safe.",
		Annotations: unlinkSkillFromMCPAnnotations(),
	}, ToolMeta{Authorization: ExternalAuthorizationOrgAdmin, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit}, func(ctx context.Context, _ *mcp.CallToolRequest, input UnlinkSkillFromMCPToolInput) (*mcp.CallToolResult, UnlinkSkillFromMCPOutput, error) {
		if !input.Confirmed {
			return skillsRefusal("confirmation_required", "Tell the user which MCP server or gateway will stop serving this skill, ask them to explicitly confirm it, then call this tool again with confirmed: true."), UnlinkSkillFromMCPOutput{}, nil
		}
		return skillsToolCall(ctx, func(principal Principal) (UnlinkSkillFromMCPOutput, error) {
			return skills.UnlinkSkillFromMCP(ctx, principal, UnlinkSkillFromMCPInput{
				ProjectSlug:    input.ProjectSlug,
				SkillID:        input.SkillID,
				TargetKind:     input.TargetKind,
				MCPServer:      input.MCPServer,
				Gateway:        input.Gateway,
				IdempotencyKey: input.IdempotencyKey,
			})
		})
	})

	registerSkillInsightsTools(reg, skills)
}

// registerUnavailableSkillsTools declares the same tools the live registration
// declares, so a rollout flip changes what a tool answers rather than whether
// the tool exists.
func registerUnavailableSkillsTools(reg *Registrar) {
	for _, tool := range []struct {
		name        string
		title       string
		description string
		readOnly    bool
		authority   ExternalAuthorization
		audiences   []Audience
	}{
		{"list_skills", "List Skills", "List the skills in a project. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"get_skill", "Get a Skill", "Read one skill in a project. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"get_skill_file", "Read a Skill's Supporting File", "Read one supporting file of a skill version. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"list_skill_versions", "List Skill Versions", "List a skill's versions. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"list_skill_feedback", "List Skill Feedback", "Review privacy-minimized feedback for one skill. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"list_skill_suggestions", "List Skill Suggestions", "Review open proposed skill improvements. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"list_skill_suggestion_feedback", "List Feedback for a Skill Suggestion", "Review feedback cited by a proposed skill change. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"approve_skill_suggestion", "Approve a Skill Suggestion", "Take a proposed skill improvement as a new version. This is not switched on for your organization yet.", false, ExternalAuthorizationMember, externalOnly},
		{"dismiss_skill_suggestion", "Dismiss a Skill Suggestion", "Discard a proposed skill improvement. This is not switched on for your organization yet.", false, ExternalAuthorizationMember, externalOnly},
		{"create_skill", "Create a Skill", "Write a new skill from complete SKILL.md content. This is not switched on for your organization yet.", false, ExternalAuthorizationMember, bothAudiences},
		{"propose_skill_change", "Propose a Change to a Skill", "Propose a change to what a skill tells an agent. This is not switched on for your organization yet.", false, ExternalAuthorizationMember, bothAudiences},
		{"update_skill_metadata", "Rename a Skill", "Rename a skill, or change how it is described. This is not switched on for your organization yet.", false, ExternalAuthorizationMember, bothAudiences},
		{"distribute_skill", "Add a Skill to a Plugin or Assistant", "Give a skill to one plugin or assistant. This is not switched on for your organization yet.", false, ExternalAuthorizationOrgAdmin, bothAudiences},
		{"list_skill_distributions", "List Where Skills Are Shared", "List which plugins carry which skills in a project. This is not switched on for your organization yet.", true, ExternalAuthorizationMember, bothAudiences},
		{"undistribute_skill", "Remove a Skill from a Plugin or Assistant", "Take a skill back from one plugin or assistant. This is not switched on for your organization yet.", false, ExternalAuthorizationOrgAdmin, bothAudiences},
		{"link_skill_to_mcp", "Serve a Skill from an MCP Server", "Serve a skill over MCP from one MCP server or gateway. This is not switched on for your organization yet.", false, ExternalAuthorizationOrgAdmin, bothAudiences},
		{"unlink_skill_from_mcp", "Stop Serving a Skill from an MCP Server", "Stop one MCP server or gateway serving a skill over MCP. This is not switched on for your organization yet.", false, ExternalAuthorizationOrgAdmin, bothAudiences},
	} {
		manifest := &mcp.Tool{
			Name:        tool.name,
			Title:       tool.title,
			Description: tool.description,
		}
		switch {
		case tool.readOnly:
			manifest.Annotations = readOnlyAnnotations()
		case tool.name == "approve_skill_suggestion":
			manifest.Annotations = approveSkillSuggestionAnnotations()
		case tool.name == "dismiss_skill_suggestion":
			manifest.Annotations = dismissSkillSuggestionAnnotations()
		case tool.name == "link_skill_to_mcp":
			manifest.Annotations = linkSkillToMCPAnnotations()
		case tool.name == "unlink_skill_from_mcp":
			manifest.Annotations = unlinkSkillFromMCPAnnotations()
		case tool.name == "update_skill_metadata":
			manifest.Annotations = updateSkillMetadataAnnotations()
		case tool.name == "undistribute_skill":
			manifest.Annotations = undistributeSkillAnnotations()
		case tool.name == "distribute_skill":
			manifest.Annotations = distributeSkillAnnotations()
		default:
			manifest.Annotations = skillWriteAnnotations()
		}
		var discoveryScopes []authz.Scope
		if tool.authority == ExternalAuthorizationMember {
			discoveryScopes = discoverySkillRead
			if tool.name == "create_skill" || tool.name == "propose_skill_change" || tool.name == "update_skill_metadata" || tool.name == "approve_skill_suggestion" || tool.name == "dismiss_skill_suggestion" {
				discoveryScopes = discoverySkillWrite
			}
		}
		addTool(reg, manifest, ToolMeta{Authorization: tool.authority, Audiences: tool.audiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: discoveryScopes}, unavailableTool("skills"))
	}
	registerSkillInsightsTools(reg, nil)
}

// skillsToolCall runs one skill call and turns a refusal into a structured
// error result rather than a transport error, so the reason survives to the
// model that has to act on it.
func skillsToolCall[Out any](ctx context.Context, call func(principal Principal) (Out, error)) (*mcp.CallToolResult, Out, error) {
	var zero Out
	principal, err := principalFromToolContext(ctx)
	if err != nil {
		return nil, zero, err
	}
	output, err := call(principal)
	if err != nil {
		if refusal, ok := skillsToolResult(err); ok {
			return refusal, zero, nil
		}
		return nil, zero, err
	}
	return nil, output, nil
}

func skillsToolResult(err error) (*mcp.CallToolResult, bool) {
	if linkResult, ok := skillLinkRefusal(err); ok {
		return skillsRefusal(linkResult.Code, linkResult.Message), true
	}
	var result skillsRefusalResult
	switch {
	case errors.Is(err, ErrSkillsUnavailable):
		result = skillsRefusalResult{Code: unavailableCode, Message: "Skills are not switched on for your organization yet."}
	case errors.Is(err, ErrSkillTargetNotFound):
		result = skillsRefusalResult{Code: "not_found", Message: "No plugin or assistant in this project has that exact name. Name one of the targets returned by create_skill, or a plugin returned by list_skill_distributions; nothing is picked by default."}
	case errors.Is(err, ErrSkillTargetAmbiguous):
		result = skillsRefusalResult{Code: "ambiguous_target", Message: "More than one plugin or assistant in this project has that name. Name it by its ID instead."}
	case errors.Is(err, ErrSkillContentTooLarge):
		result = skillsRefusalResult{Code: "invalid_request", Message: "A SKILL.md may be at most 65536 UTF-8 bytes. Shorten the instructions, or move detailed material into a supporting file such as references/REFERENCE.md, rather than splitting them across versions."}
	case errors.Is(err, ErrSkillFileContentAmbiguous):
		result = skillsRefusalResult{Code: "invalid_request", Message: "A supporting file sets both content and content_base64. Pass text files as content and binary files as content_base64, never both."}
	case errors.Is(err, ErrSkillFileContentMissing):
		result = skillsRefusalResult{Code: "invalid_request", Message: "A supporting file sets neither content nor content_base64. Pass its text as content or its bytes as content_base64; pass \"content\": \"\" for an empty file."}
	case errors.Is(err, ErrSkillFileContentInvalid):
		result = skillsRefusalResult{Code: "invalid_request", Message: "A supporting file's content_base64 is not valid standard base64. Encode the exact file bytes, or pass a text file as content."}
	default:
		if budgetResult, ok := operationBudgetToolResult(err); ok {
			return budgetResult, true
		}
		code, message, ok := skillsRefusalCode(err)
		if !ok {
			return nil, false
		}
		result = skillsRefusalResult{Code: code, Message: message}
	}
	return skillsRefusal(result.Code, result.Message), true
}

// skillsRefusal is the wire shape of every skills refusal: a structured error
// result rather than a transport error, so the code and reason reach the model.
func skillsRefusal(code, message string) *mcp.CallToolResult {
	content, err := json.Marshal(skillsRefusalResult{Code: code, Message: message})
	if err != nil {
		content = []byte(`{"code":"` + code + `"}`)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(content)}}, IsError: true}
}
