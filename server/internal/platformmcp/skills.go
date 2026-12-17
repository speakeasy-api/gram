//nolint:exhaustruct_v5,wrapcheck // Zero-value summaries are the documented "absent" signal, and a skills-service refusal is returned unwrapped so its typed code survives the trip to the tool result.
package platformmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	genskills "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/oops"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// maxSkillContentBytes mirrors the skills service's own manifest ceiling. It is
// checked here as well so an oversized manifest is refused before it is copied
// into a payload and shipped across the process, rather than after.
const maxSkillContentBytes = 64 << 10

// maxSkillFileReadBytes bounds the supporting-file content get_skill_file
// returns inline. Larger files, typically binary assets, come back as
// metadata only so one read cannot fill an agent's context.
const maxSkillFileReadBytes = 256 << 10

// maxSkillIdempotencyKeyLength is the ceiling the other Platform MCP mutations
// hold their caller-generated idempotency keys to.
const maxSkillIdempotencyKeyLength = 128

// maxSkillTargetCandidates bounds the distribution targets named back to the
// caller. Naming every plugin and assistant in a large project would spend the
// caller's context on a list it did not ask for.
const maxSkillTargetCandidates = 20

// maxSkillTargetLookup bounds the candidates a named target is resolved
// against. It is deliberately far larger than the advice list: a target the
// project really has must not be refused as not_found because a display cap
// cut it off.
const maxSkillTargetLookup = 500

var (
	// ErrSkillsUnavailable is the kill switch and the missing-dependency path:
	// the capability is off for this organization, or this deployment composed
	// no skills service.
	ErrSkillsUnavailable = errors.New("platform mcp skills unavailable")
	// ErrSkillTargetNotFound is an exact target that does not exist in the
	// named project. It is never softened into the default plugin: distributing
	// a skill somewhere the caller did not name is the one outcome authoring
	// safety depends on not happening.
	ErrSkillTargetNotFound = errors.New("platform mcp skill distribution target not found")
	// ErrSkillTargetAmbiguous is a target name matching more than one plugin or
	// assistant. Picking one would be a coin flip the caller cannot see.
	ErrSkillTargetAmbiguous = errors.New("platform mcp skill distribution target ambiguous")
	// ErrSkillContentTooLarge is a manifest over the reviewed ceiling.
	ErrSkillContentTooLarge = errors.New("platform mcp skill content too large")
	// ErrSkillFileContentAmbiguous is a supporting file that sets both its
	// text and its base64 bytes.
	ErrSkillFileContentAmbiguous = errors.New("platform mcp skill file sets both content and content_base64")
	// ErrSkillFileContentMissing is a supporting file that names neither its
	// text nor its base64 bytes. Treating it as empty could silently empty a
	// populated file.
	ErrSkillFileContentMissing = errors.New("platform mcp skill file sets neither content nor content_base64")
	// ErrSkillFileContentInvalid is a supporting file whose content_base64 is
	// not valid standard base64.
	ErrSkillFileContentInvalid = errors.New("platform mcp skill file content_base64 is not valid base64")
)

// SkillsManagement is the subset of the skills management service this surface
// calls. Going through the service rather than the repository is what keeps one
// definition of manifest validation, version immutability, canonical-content
// idempotency, and typed audit for every surface that authors a skill.
type SkillsManagement interface {
	Create(context.Context, *genskills.CreatePayload) (*genskills.RecordSkillResult, error)
	CreateChangeRequest(context.Context, *genskills.CreateChangeRequestPayload) (*types.SkillChangeRequest, error)
	Update(context.Context, *genskills.UpdatePayload) (*types.Skill, error)
	List(context.Context, *genskills.ListPayload) (*genskills.ListSkillsResult, error)
	Get(context.Context, *genskills.GetPayload) (*genskills.GetSkillResult, error)
	ListDistributions(context.Context, *genskills.ListDistributionsPayload) (*genskills.ListSkillDistributionsResult, error)
	ListVersions(context.Context, *genskills.ListVersionsPayload) (*genskills.ListSkillVersionsResult, error)
	// GetVersionFileUpTo reads a supporting file, loading its content only
	// when it is at most maxContentBytes.
	GetVersionFileUpTo(ctx context.Context, payload *genskills.GetVersionFilePayload, maxContentBytes int64) (*types.SkillVersionFileContent, bool, error)
	ListFeedback(context.Context, *genskills.ListFeedbackPayload) (*genskills.ListSkillFeedbackResult, error)
	ListSuggestions(context.Context, *genskills.ListSuggestionsPayload) (*genskills.ListSkillSuggestionsResult, error)
	ListSuggestionFeedback(context.Context, *genskills.ListSuggestionFeedbackPayload) (*genskills.ListSkillSuggestionFeedbackResult, error)
	ApproveSuggestion(context.Context, *genskills.ApproveSuggestionPayload) (*genskills.ApproveSkillSuggestionResult, error)
	DismissSuggestion(context.Context, *genskills.DismissSuggestionPayload) (*types.SkillEditSuggestion, error)
	Distribute(context.Context, *genskills.DistributePayload) (*types.SkillDistribution, error)
	Undistribute(context.Context, *genskills.UndistributePayload) error
	Link(context.Context, *genskills.LinkPayload) (*types.SkillLink, error)
	Unlink(context.Context, *genskills.UnlinkPayload) error
	ListLinks(context.Context, *genskills.ListLinksPayload) (*genskills.ListSkillLinksResult, error)
}

// SkillTargetInventory names the plugins and assistants a skill may be
// distributed to in one project. Lane D6 owns the full plugin catalogue
// surface; this is the resolution half it promises to supply to distribution,
// expressed as the narrow read it actually needs.
//
// The limit is per kind, not per result. A combined cap would let a project
// with many plugins push every assistant out of the answer, and a target that
// is missing from the answer is a target distribution refuses as not_found.
type SkillTargetInventory interface {
	SkillTargets(ctx context.Context, organizationID string, projectID uuid.UUID, limitPerKind int) ([]SkillTarget, error)
}

// SkillAuthorizer loads the acting user's RBAC grants onto the context and
// evaluates skill checks against them.
//
// Platform MCP does not travel the session middleware that prepares grants for
// dashboard requests, so it prepares them itself. Without this the skills
// service's scope checks would find no grants and refuse every call. The check
// is here for the one read that names a plugin before it reaches the skills
// service: authorization has to come before target resolution, or an ungranted
// caller could tell an existing plugin from a missing one by which refusal it
// got back.
type SkillAuthorizer interface {
	PrepareContext(ctx context.Context) (context.Context, error)
	Require(ctx context.Context, checks ...authz.Check) error
}

// SkillProjectResolver turns the project slug a caller names into the project
// every downstream call is scoped by.
type SkillProjectResolver interface {
	ResolveProject(ctx context.Context, organizationID, projectSlug string) (ResolvedProject, error)
}

// SkillTargetKind names what a distribution attaches to.
type SkillTargetKind string

const (
	SkillTargetPlugin    SkillTargetKind = "plugin"
	SkillTargetAssistant SkillTargetKind = "assistant"
)

// SkillTarget is one resolved or offered distribution target. It is echoed back
// on every distribution so the caller can see which plugin or assistant its
// name resolved to rather than inferring it.
type SkillTarget struct {
	Kind      SkillTargetKind `json:"kind"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Slug      string          `json:"slug,omitempty"`
	IsDefault bool            `json:"is_default,omitempty"`
}

// SkillSummary is the registry projection of one skill. Content is deliberately
// absent: listing a project's skills should not spend the caller's context on
// manifests it has not asked to read.
type SkillSummary struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	DisplayName     string   `json:"display_name"`
	Summary         string   `json:"summary,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	LatestVersionID string   `json:"latest_version_id,omitempty"`
	VersionCount    int64    `json:"version_count"`
	HasValidVersion bool     `json:"has_valid_version" jsonschema:"whether a distribution that follows the latest version has a version to serve; a skill with an authored version only follows valid authored versions, and a skill with only captured versions follows its newest valid captured version"`
	UpdatedAt       string   `json:"updated_at"`
	// LastLoadedOverMcpAt is when an agent last loaded the skill over a hosted
	// MCP server. Absent when it never has, or when the response was built
	// from a skill write that does not compute it.
	LastLoadedOverMcpAt *string `json:"last_loaded_over_mcp_at,omitempty" jsonschema:"RFC 3339 time an agent last read this skill over a hosted MCP server; absent when never loaded over MCP, and on results of skill writes, which do not compute it"`
}

// SkillVersionSummary is one immutable version. Content appears only when the
// caller opted in.
type SkillVersionSummary struct {
	ID              string `json:"id"`
	CanonicalSHA256 string `json:"canonical_sha256"`
	// ServedDigest is the digest an agent sees for this version when a hosted
	// MCP server serves it: the SHA-256 of the exact SKILL.md bytes as
	// "sha256:<hex>". Only valid versions are ever served, so it is absent on
	// an invalid one. Servers also skip a version whose frontmatter name is not
	// the skill's current name (after a rename, say), so its presence does not
	// prove the version is served; it identifies the bytes when it is.
	ServedDigest     string   `json:"served_digest,omitempty" jsonschema:"digest agents see for this version when a hosted MCP server serves it, as sha256:<hex> of the exact SKILL.md bytes; match it against agent logs to tell which version an agent read; absent on invalid versions, which are never served; a version whose frontmatter name differs from the skill's current name (for example after a rename) is not served either, so a digest here does not by itself mean the version is served"`
	SpecValid        bool     `json:"spec_valid"`
	ValidationErrors []string `json:"validation_errors,omitempty"`
	CreatedAt        string   `json:"created_at"`
	Content          string   `json:"content,omitempty"`
	ContentTruncated bool     `json:"content_truncated,omitempty"`

	// Files lists the version's supporting files besides SKILL.md.
	Files []SkillFileSummary `json:"files,omitempty" jsonschema:"the version's supporting files besides SKILL.md, such as scripts/, references/ and assets/ entries; absent when the skill is SKILL.md alone"`
}

// SkillFileSummary describes one supporting file of a skill version without
// its content.
type SkillFileSummary struct {
	// Path is the file's path relative to the skill root.
	Path string `json:"path"`

	// SHA256 is the lowercase hex SHA-256 of the file bytes.
	SHA256 string `json:"sha256"`

	// SizeBytes is the file size in bytes.
	SizeBytes int64 `json:"size_bytes"`

	// ContentType is the file's media type.
	ContentType string `json:"content_type"`
}

// SkillAuthoringResult is what create and version writes return.
//
// Distributed and DistributionTargets are on it for one reason: authoring a
// skill changes no runtime behavior at all, and a result that only said
// "created" would read as activation to the exact caller most likely to stop
// there. The result states the skill is inert and names where it can be sent.
type SkillAuthoringResult struct {
	ProjectSlug         string              `json:"project_slug"`
	Skill               SkillSummary        `json:"skill"`
	Version             SkillVersionSummary `json:"version"`
	CreatedSkill        bool                `json:"created_skill"`
	CreatedVersion      bool                `json:"created_version"`
	Distributed         bool                `json:"distributed"`
	InertMessage        string              `json:"inert_message"`
	NextAction          string              `json:"next_action"`
	DistributionTargets []SkillTarget       `json:"distribution_targets,omitempty"`
}

// SkillsService is the handler-facing boundary for skill authoring and
// distribution over Platform MCP.
type SkillsService struct {
	skills   SkillsManagement
	targets  SkillTargetInventory
	projects SkillProjectResolver

	// mcpTargets resolves the MCP servers and gateways a skill is linked to.
	// It is taken from targets when that inventory also lists them; without
	// it the link tools refuse as unavailable.
	mcpTargets SkillMCPTargetInventory

	grants SkillAuthorizer
	gate   CatalogRegistrationGateChecker
	budget OperationBudget

	// insights and insightsBudget back the skill insight tools. Both are attached by
	// WithInsights; a nil reader keeps those tools registered as stubs.
	insights       SkillInsightsReader
	insightsBudget OperationBudget

	now func() time.Time
}

func NewSkillsService(skills SkillsManagement, targets SkillTargetInventory, projects SkillProjectResolver, grants SkillAuthorizer, gate CatalogRegistrationGateChecker, budget OperationBudget) *SkillsService {
	mcpTargets, _ := targets.(SkillMCPTargetInventory)
	return &SkillsService{
		skills:         skills,
		targets:        targets,
		projects:       projects,
		mcpTargets:     mcpTargets,
		grants:         grants,
		gate:           gate,
		budget:         budget,
		insights:       nil,
		insightsBudget: OperationBudget{Connection: nil, Organization: nil},
		now:            time.Now,
	}
}

func (s *SkillsService) valid() bool {
	return s != nil && s.skills != nil && s.targets != nil && s.projects != nil && s.grants != nil && s.gate != nil && s.budget.valid()
}

// begin runs everything every skill call owes before it touches a skill: the
// organization kill switch, the metered allowance, the project the caller
// named, and the authorization context downstream RBAC is evaluated against.
//
// The returned context carries the acting user rather than a service identity,
// so a caller reaches exactly the projects its own grants reach and the audit
// row names the person, not the surface.
func (s *SkillsService) begin(ctx context.Context, principal Principal, projectSlug string) (context.Context, ResolvedProject, error) {
	return s.beginWith(ctx, principal, projectSlug, s.budget)
}

// beginWith is begin metered on a caller-chosen allowance. Authoring and
// distribution share the skills budget; a read that is really a telemetry
// aggregate is charged to the observability lane instead, so neither workflow
// can spend the other's allowance.
func (s *SkillsService) beginWith(ctx context.Context, principal Principal, projectSlug string, budget OperationBudget) (context.Context, ResolvedProject, error) {
	if !s.valid() {
		return ctx, ResolvedProject{}, ErrSkillsUnavailable
	}
	if strings.TrimSpace(projectSlug) == "" {
		return ctx, ResolvedProject{}, ErrRegistrationInvalid
	}
	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return ctx, ResolvedProject{}, fmt.Errorf("check platform mcp skills gate: %w", err)
	}
	if !enabled {
		return ctx, ResolvedProject{}, ErrSkillsUnavailable
	}
	if err := budget.Allow(ctx, principal); err != nil {
		return ctx, ResolvedProject{}, err
	}
	project, err := s.projects.ResolveProject(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return ctx, ResolvedProject{}, err
	}
	projectID := project.ID
	// A session on the incoming context is carried through rather than dropped.
	// RBAC enforcement keys on it, so replacing a session-backed context with a
	// session-less one would silently turn every downstream scope check into a
	// no-op — the same hole the acting-surface carve-out closes for the
	// connection-only path.
	var sessionID *string
	if existing, ok := contextvalues.GetAuthContext(ctx); ok && existing != nil {
		sessionID = existing.SessionID
	}
	ctx = contextvalues.WithAuthenticatedActor(ctx, &contextvalues.AuthContext{
		ActiveOrganizationID:  principal.OrganizationID,
		UserID:                principal.UserID,
		ExternalUserID:        "",
		APIKeyID:              "",
		APIKeyName:            "",
		OrgWidePluginHooksKey: false,
		SessionID:             sessionID,
		ProjectID:             &projectID,
		OrganizationSlug:      "",
		Email:                 nil,
		AccountType:           "",
		HasActiveSubscription: false,
		Whitelisted:           false,
		ProjectSlug:           &project.Slug,
		APIKeyScopes:          nil,
		IsAdmin:               false,
	}, urn.NewPrincipal(urn.PrincipalTypeUser, principal.UserID))
	// Grants are loaded for the acting user, so a connection reaches exactly the
	// projects that user's own role reaches. OAuth rechecks live membership;
	// each operation's RBAC policy separately decides what the user may do.
	ctx, err = s.grants.PrepareContext(ctx)
	if err != nil {
		return ctx, ResolvedProject{}, err
	}
	return ctx, project, nil
}

// ListSkillsInput names the project whose registry to read.
type ListSkillsInput struct {
	ProjectSlug string
	Search      string
	Cursor      string
	Limit       int
}

type ListSkillsOutput struct {
	ProjectSlug string         `json:"project_slug"`
	Skills      []SkillSummary `json:"skills"`
	TotalCount  int64          `json:"total_count"`
	NextCursor  string         `json:"next_cursor,omitempty"`
}

func (s *SkillsService) ListSkills(ctx context.Context, principal Principal, input ListSkillsInput) (ListSkillsOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ListSkillsOutput{}, err
	}
	result, err := s.skills.List(ctx, &genskills.ListPayload{
		Cursor:           optionalString(strings.TrimSpace(input.Cursor)),
		Limit:            boundedLimit(input.Limit),
		Search:           optionalString(strings.TrimSpace(input.Search)),
		SourceKinds:      nil,
		Classifications:  nil,
		Tags:             nil,
		Sort:             "updated",
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return ListSkillsOutput{}, err
	}
	summaries := make([]SkillSummary, 0, len(result.Skills))
	for _, skill := range result.Skills {
		summaries = append(summaries, buildSkillSummary(skill))
	}
	return ListSkillsOutput{
		ProjectSlug: project.Slug,
		Skills:      summaries,
		TotalCount:  result.TotalCount,
		NextCursor:  stringOrEmpty(result.NextCursor),
	}, nil
}

// GetSkillInput reads one skill. Manifest content is opt-in rather than default
// so a caller that wanted a name and a version id does not pay 64 KiB for it.
type GetSkillInput struct {
	ProjectSlug    string
	SkillID        string
	IncludeContent bool
}

type GetSkillOutput struct {
	ProjectSlug   string               `json:"project_slug"`
	Skill         SkillSummary         `json:"skill"`
	LatestVersion *SkillVersionSummary `json:"latest_version,omitempty"`
	Distributed   bool                 `json:"distributed"`
}

func (s *SkillsService) GetSkill(ctx context.Context, principal Principal, input GetSkillInput) (GetSkillOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return GetSkillOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return GetSkillOutput{}, ErrRegistrationInvalid
	}
	result, err := s.skills.Get(ctx, &genskills.GetPayload{
		ID:               input.SkillID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return GetSkillOutput{}, err
	}
	// Assistant attachments are counted on the skill; plugin attachments are
	// not, and a read that called a plugin-distributed skill undistributed
	// would contradict the distribute_skill call that activated it.
	distributed := result.AssistantCount > 0
	if !distributed {
		plugins, err := s.skills.ListDistributions(ctx, &genskills.ListDistributionsPayload{
			SkillID:          &input.SkillID,
			PluginID:         nil,
			Cursor:           nil,
			Limit:            1,
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
		})
		if err != nil {
			return GetSkillOutput{}, err
		}
		distributed = len(plugins.Distributions) > 0
	}
	output := GetSkillOutput{
		ProjectSlug:   project.Slug,
		Skill:         buildSkillSummary(result.Skill),
		LatestVersion: nil,
		Distributed:   distributed,
	}
	if result.LatestVersion != nil {
		version := buildSkillVersionSummary(result.LatestVersion, input.IncludeContent)
		output.LatestVersion = &version
	}
	return output, nil
}

type ListSkillVersionsInput struct {
	ProjectSlug    string
	SkillID        string
	IncludeContent bool
	Cursor         string
	Limit          int
}

type ListSkillVersionsOutput struct {
	ProjectSlug string                `json:"project_slug"`
	SkillID     string                `json:"skill_id"`
	Versions    []SkillVersionSummary `json:"versions"`
	NextCursor  string                `json:"next_cursor,omitempty"`
}

func (s *SkillsService) ListSkillVersions(ctx context.Context, principal Principal, input ListSkillVersionsInput) (ListSkillVersionsOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ListSkillVersionsOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return ListSkillVersionsOutput{}, ErrRegistrationInvalid
	}
	result, err := s.skills.ListVersions(ctx, &genskills.ListVersionsPayload{
		ID:               input.SkillID,
		Cursor:           optionalString(strings.TrimSpace(input.Cursor)),
		Limit:            boundedLimit(input.Limit),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return ListSkillVersionsOutput{}, err
	}
	versions := make([]SkillVersionSummary, 0, len(result.Versions))
	for _, version := range result.Versions {
		versions = append(versions, buildSkillVersionSummary(version, input.IncludeContent))
	}
	return ListSkillVersionsOutput{
		ProjectSlug: project.Slug,
		SkillID:     input.SkillID,
		Versions:    versions,
		NextCursor:  stringOrEmpty(result.NextCursor),
	}, nil
}

type GetSkillFileInput struct {
	ProjectSlug string
	SkillID     string
	VersionID   string
	Path        string
}

// GetSkillFileOutput is one supporting file of a skill version. Text files
// come back as content and other files as content_base64; a file larger than
// the inline ceiling comes back without either.
type GetSkillFileOutput struct {
	ProjectSlug    string `json:"project_slug"`
	SkillID        string `json:"skill_id"`
	VersionID      string `json:"version_id"`
	Path           string `json:"path"`
	ContentType    string `json:"content_type"`
	SHA256         string `json:"sha256"`
	SizeBytes      int64  `json:"size_bytes"`
	Content        string `json:"content,omitempty" jsonschema:"the file's text, when it is valid UTF-8"`
	ContentBase64  string `json:"content_base64,omitempty" jsonschema:"the file's bytes, standard base64-encoded, when they are not valid UTF-8 text"`
	ContentOmitted bool   `json:"content_omitted,omitempty" jsonschema:"true when the file is larger than 262144 bytes and its content is not returned; read it in full through the skills management API method skills.getVersionFile instead"`

	// contentSet records that the file came back as text, so a zero-byte
	// file still carries "content":"" and can be written back unchanged.
	contentSet bool
}

// MarshalJSON keeps an empty content string when the file is inline text.
func (o GetSkillFileOutput) MarshalJSON() ([]byte, error) {
	type plain GetSkillFileOutput
	if !o.contentSet {
		data, err := json.Marshal(plain(o))
		if err != nil {
			return nil, fmt.Errorf("encode skill file: %w", err)
		}
		return data, nil
	}
	data, err := json.Marshal(struct {
		plain
		Content string `json:"content"`
	}{plain: plain(o), Content: o.Content})
	if err != nil {
		return nil, fmt.Errorf("encode skill file: %w", err)
	}
	return data, nil
}

func (s *SkillsService) GetSkillFile(ctx context.Context, principal Principal, input GetSkillFileInput) (GetSkillFileOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return GetSkillFileOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return GetSkillFileOutput{}, ErrRegistrationInvalid
	}
	if _, err := uuid.Parse(input.VersionID); err != nil {
		return GetSkillFileOutput{}, ErrRegistrationInvalid
	}
	if strings.TrimSpace(input.Path) == "" {
		return GetSkillFileOutput{}, ErrRegistrationInvalid
	}
	file, omitted, err := s.skills.GetVersionFileUpTo(ctx, &genskills.GetVersionFilePayload{
		SkillID:          input.SkillID,
		VersionID:        input.VersionID,
		Path:             input.Path,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	}, maxSkillFileReadBytes)
	if err != nil {
		return GetSkillFileOutput{}, err
	}
	output := GetSkillFileOutput{
		ProjectSlug:    project.Slug,
		SkillID:        input.SkillID,
		VersionID:      input.VersionID,
		Path:           file.Path,
		ContentType:    file.ContentType,
		SHA256:         file.Sha256,
		SizeBytes:      file.SizeBytes,
		Content:        "",
		ContentBase64:  "",
		ContentOmitted: false,
		contentSet:     false,
	}
	switch {
	case omitted:
		output.ContentOmitted = true
	case utf8.Valid(file.Content):
		output.Content = string(file.Content)
		output.contentSet = true
	default:
		output.ContentBase64 = base64.StdEncoding.EncodeToString(file.Content)
	}
	return output, nil
}

type CreateSkillInput struct {
	ProjectSlug string
	Content     string

	// Files are the supporting files stored with SKILL.md. Nil means none for
	// a new skill and keeps the current files when the SKILL.md names an
	// existing skill; an empty list removes them.
	Files []SkillFileToolInput
}

func (s *SkillsService) CreateSkill(ctx context.Context, principal Principal, input CreateSkillInput) (SkillAuthoringResult, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return SkillAuthoringResult{}, err
	}
	if err := checkSkillContent(input.Content); err != nil {
		return SkillAuthoringResult{}, err
	}
	files, err := skillFileInputs(input.Files)
	if err != nil {
		return SkillAuthoringResult{}, err
	}
	result, err := s.skills.Create(ctx, &genskills.CreatePayload{
		Content:          input.Content,
		Files:            files,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return SkillAuthoringResult{}, err
	}
	return s.authoringResult(ctx, principal, project, result), nil
}

// ProposeSkillChangeInput carries the complete SKILL.md and supporting files
// a change request proposes as a skill's next version.
type ProposeSkillChangeInput struct {
	ProjectSlug string
	SkillID     string
	Title       string
	Description string
	Content     string

	// Files are the supporting files the change proposes. Nil keeps the
	// current version's files; an empty list removes them.
	Files []SkillFileToolInput

	// ExpectedLatestVersionID is the version the change was written against.
	// When set, the proposal is refused once the skill has moved past it.
	ExpectedLatestVersionID string
}

// SkillChangeProposal reports the change request a proposal opened and,
// deliberately, that nothing changed yet.
type SkillChangeProposal struct {
	ProjectSlug     string `json:"project_slug"`
	SkillID         string `json:"skill_id"`
	ChangeRequestID string `json:"change_request_id" jsonschema:"ID of the change request that holds the proposal"`
	Title           string `json:"title"`
	Status          string `json:"status" jsonschema:"open until a person merges or closes the change request"`
	BaseVersionID   string `json:"base_version_id" jsonschema:"the skill's current version, which the proposal was written against"`
	PendingMessage  string `json:"pending_message" jsonschema:"states that the skill is unchanged until a person merges the change request"`
}

const proposedSkillChangeMessage = "The change is proposed, and the skill is unchanged. Every plugin, assistant and MCP server keeps serving its current version until a person merges the change request on the skill's Change Requests tab in the dashboard. No tool merges it."

// ProposeSkillChange opens a change request on a skill. It never changes the
// skill: only a merge, which a person does in the dashboard, records a version.
func (s *SkillsService) ProposeSkillChange(ctx context.Context, principal Principal, input ProposeSkillChangeInput) (SkillChangeProposal, error) {
	var none SkillChangeProposal
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return none, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return none, ErrRegistrationInvalid
	}
	if strings.TrimSpace(input.Title) == "" {
		// The same refusal the API gives, so the caller learns what to fix.
		return none, oops.E(oops.CodeBadRequest, nil, "a change request needs a title")
	}
	if err := checkSkillContent(input.Content); err != nil {
		return none, err
	}
	files, err := skillFileInputs(input.Files)
	if err != nil {
		return none, err
	}
	result, err := s.skills.CreateChangeRequest(ctx, &genskills.CreateChangeRequestPayload{
		ID:               input.SkillID,
		Title:            input.Title,
		Description:      optionalString(strings.TrimSpace(input.Description)),
		Content:          input.Content,
		Files:            files,
		BaseVersionID:    optionalString(strings.TrimSpace(input.ExpectedLatestVersionID)),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return none, err
	}
	return SkillChangeProposal{
		ProjectSlug:     project.Slug,
		SkillID:         result.SkillID,
		ChangeRequestID: result.ID,
		Title:           result.Title,
		Status:          result.Status,
		BaseVersionID:   result.BaseVersionID,
		PendingMessage:  proposedSkillChangeMessage,
	}, nil
}

// UpdateSkillMetadataInput changes registry naming only. Instructions live in
// versions, so nothing here can alter what a skill tells an agent to do.
type UpdateSkillMetadataInput struct {
	ProjectSlug             string
	SkillID                 string
	Name                    string
	DisplayName             string
	Summary                 string
	ClearSummary            bool
	ExpectedLatestVersionID string
}

type UpdateSkillMetadataOutput struct {
	ProjectSlug string       `json:"project_slug"`
	Skill       SkillSummary `json:"skill"`
}

func (s *SkillsService) UpdateSkillMetadata(ctx context.Context, principal Principal, input UpdateSkillMetadataInput) (UpdateSkillMetadataOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return UpdateSkillMetadataOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return UpdateSkillMetadataOutput{}, ErrRegistrationInvalid
	}
	// The management update replaces the whole metadata record, so unspecified
	// fields are read back and re-sent rather than blanked. Tags are carried
	// through untouched: this surface does not author them.
	current, err := s.skills.Get(ctx, &genskills.GetPayload{
		ID:               input.SkillID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return UpdateSkillMetadataOutput{}, err
	}
	name := current.Skill.Name
	if strings.TrimSpace(input.Name) != "" {
		name = input.Name
	}
	displayName := current.Skill.DisplayName
	if strings.TrimSpace(input.DisplayName) != "" {
		displayName = input.DisplayName
	}
	summary := current.Skill.Summary
	switch {
	case input.ClearSummary:
		summary = nil
	case strings.TrimSpace(input.Summary) != "":
		summary = &input.Summary
	}
	updated, err := s.skills.Update(ctx, &genskills.UpdatePayload{
		ID:                      input.SkillID,
		Name:                    name,
		DisplayName:             displayName,
		Summary:                 summary,
		Tags:                    current.Skill.Tags,
		ExpectedLatestVersionID: optionalString(strings.TrimSpace(input.ExpectedLatestVersionID)),
		SessionToken:            nil,
		ApikeyToken:             nil,
		ProjectSlugInput:        nil,
	})
	if err != nil {
		return UpdateSkillMetadataOutput{}, err
	}
	return UpdateSkillMetadataOutput{ProjectSlug: project.Slug, Skill: buildSkillSummary(updated)}, nil
}

// DistributeSkillInput names exactly one target. Plugin and assistant names are
// resolved to exactly one existing target in the named project or refused.
type DistributeSkillInput struct {
	ProjectSlug string
	SkillID     string
	Plugin      string
	Assistant   string
}

type DistributeSkillOutput struct {
	ProjectSlug       string      `json:"project_slug"`
	SkillID           string      `json:"skill_id"`
	SkillName         string      `json:"skill_name"`
	Target            SkillTarget `json:"target"`
	DistributionID    string      `json:"distribution_id"`
	ResolvedVersionID string      `json:"resolved_version_id"`
	Message           string      `json:"message"`
}

type SkillFeedbackSummary struct {
	ID             string `json:"id"`
	Source         string `json:"source"`
	Outcome        string `json:"outcome"`
	Note           string `json:"note,omitempty"`
	SkillVersionID string `json:"skill_version_id,omitempty"`
	ReviewedAt     string `json:"reviewed_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

type SkillFeedbackCounts struct {
	Total           int64 `json:"total"`
	Helped          int64 `json:"helped"`
	PartiallyHelped int64 `json:"partially_helped"`
	DidNotHelp      int64 `json:"did_not_help"`
	Misleading      int64 `json:"misleading"`
	Harmful         int64 `json:"harmful"`
}

type SkillFeedbackMetrics struct {
	WindowStart                 string `json:"window_start"`
	WindowEnd                   string `json:"window_end"`
	FeedbackInWindow            int64  `json:"feedback_in_window"`
	ActivationsInWindow         int64  `json:"activations_in_window"`
	FeedbackActivationsInWindow int64  `json:"feedback_activations_in_window"`
	Unreviewed                  int64  `json:"unreviewed"`
	Converted                   int64  `json:"converted"`
}

type SkillFeedbackTimelinePoint struct {
	BucketStart   string `json:"bucket_start"`
	FeedbackCount int64  `json:"feedback_count"`
}

type ListSkillFeedbackInput struct {
	ProjectSlug string
	SkillID     string
	Cursor      string
	Limit       int
}

type ListSkillFeedbackOutput struct {
	ProjectSlug string                       `json:"project_slug"`
	SkillID     string                       `json:"skill_id"`
	Counts      SkillFeedbackCounts          `json:"counts"`
	Metrics     SkillFeedbackMetrics         `json:"metrics"`
	Timeline    []SkillFeedbackTimelinePoint `json:"timeline"`
	Feedback    []SkillFeedbackSummary       `json:"feedback"`
	NextCursor  string                       `json:"next_cursor,omitempty"`
}

type SkillSuggestionChange struct {
	ID                   string `json:"id"`
	ProposedDiff         string `json:"proposed_diff,omitempty"`
	Rationale            string `json:"rationale"`
	AppliesCleanly       bool   `json:"applies_cleanly"`
	FeedbackCount        int64  `json:"feedback_count"`
	FeedbackSessionCount int64  `json:"feedback_session_count"`
	CreatedAt            string `json:"created_at"`
	// Path is the file the change edits: SKILL.md or a supporting file such
	// as references/REFERENCE.md.
	Path string `json:"path"`
}

type SkillSuggestionSummary struct {
	ID                   string                  `json:"id"`
	SkillID              string                  `json:"skill_id"`
	SkillName            string                  `json:"skill_name"`
	SkillDisplayName     string                  `json:"skill_display_name"`
	BaseVersionID        string                  `json:"base_version_id"`
	Changes              []SkillSuggestionChange `json:"changes"`
	ProposedContent      string                  `json:"proposed_content,omitempty"`
	AppliesCleanly       bool                    `json:"applies_cleanly"`
	Rationale            string                  `json:"rationale"`
	Status               string                  `json:"status"`
	FeedbackCount        int64                   `json:"feedback_count"`
	FeedbackSessionCount int64                   `json:"feedback_session_count"`
	ScoredSessionCount   int64                   `json:"scored_session_count"`
	CreatedAt            string                  `json:"created_at"`
	UpdatedAt            string                  `json:"updated_at"`
}

type ListSkillSuggestionsInput struct {
	ProjectSlug            string
	SkillID                string
	IncludeProposedContent bool

	// OmitDiffs leaves each change's proposed diff out, for triaging the queue
	// from rationale and evidence counts before reading any change in full.
	OmitDiffs bool

	Cursor string
	Limit  int
}

type ListSkillSuggestionsOutput struct {
	ProjectSlug    string                   `json:"project_slug"`
	Suggestions    []SkillSuggestionSummary `json:"suggestions"`
	TotalOpenCount int64                    `json:"total_open_count"`
	NextCursor     string                   `json:"next_cursor,omitempty"`
}

type ListSkillSuggestionFeedbackInput struct {
	ProjectSlug string
	ChangeID    string
	Limit       int
}

type ListSkillSuggestionFeedbackOutput struct {
	ProjectSlug string                 `json:"project_slug"`
	ChangeID    string                 `json:"change_id"`
	Feedback    []SkillFeedbackSummary `json:"feedback"`
}

func (s *SkillsService) ListSkillFeedback(ctx context.Context, principal Principal, input ListSkillFeedbackInput) (ListSkillFeedbackOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ListSkillFeedbackOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return ListSkillFeedbackOutput{}, ErrRegistrationInvalid
	}
	result, err := s.skills.ListFeedback(ctx, &genskills.ListFeedbackPayload{ID: input.SkillID, Cursor: optionalString(strings.TrimSpace(input.Cursor)), Limit: boundedSkillInsightLimit(input.Limit), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	if err != nil {
		return ListSkillFeedbackOutput{}, err
	}
	return ListSkillFeedbackOutput{ProjectSlug: project.Slug, SkillID: input.SkillID, Counts: buildSkillFeedbackCounts(result.Counts), Metrics: buildSkillFeedbackMetrics(result.Metrics), Timeline: buildSkillFeedbackTimeline(result.Timeline), Feedback: buildSkillFeedback(result.Feedback), NextCursor: stringOrEmpty(result.NextCursor)}, nil
}

func (s *SkillsService) ListSkillSuggestions(ctx context.Context, principal Principal, input ListSkillSuggestionsInput) (ListSkillSuggestionsOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ListSkillSuggestionsOutput{}, err
	}
	if input.SkillID != "" {
		if _, err := uuid.Parse(input.SkillID); err != nil {
			return ListSkillSuggestionsOutput{}, ErrRegistrationInvalid
		}
	}
	result, err := s.skills.ListSuggestions(ctx, &genskills.ListSuggestionsPayload{SkillID: optionalString(strings.TrimSpace(input.SkillID)), Cursor: optionalString(strings.TrimSpace(input.Cursor)), Limit: boundedSkillInsightLimit(input.Limit), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	if err != nil {
		return ListSkillSuggestionsOutput{}, err
	}
	suggestions := buildSkillSuggestions(result.Suggestions, input.IncludeProposedContent)
	if input.OmitDiffs {
		for i := range suggestions {
			for j := range suggestions[i].Changes {
				suggestions[i].Changes[j].ProposedDiff = ""
			}
		}
	}
	return ListSkillSuggestionsOutput{ProjectSlug: project.Slug, Suggestions: suggestions, TotalOpenCount: result.TotalOpenCount, NextCursor: stringOrEmpty(result.NextCursor)}, nil
}

func (s *SkillsService) ListSkillSuggestionFeedback(ctx context.Context, principal Principal, input ListSkillSuggestionFeedbackInput) (ListSkillSuggestionFeedbackOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ListSkillSuggestionFeedbackOutput{}, err
	}
	if _, err := uuid.Parse(input.ChangeID); err != nil {
		return ListSkillSuggestionFeedbackOutput{}, ErrRegistrationInvalid
	}
	result, err := s.skills.ListSuggestionFeedback(ctx, &genskills.ListSuggestionFeedbackPayload{ID: input.ChangeID, Limit: boundedSkillInsightLimit(input.Limit), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	if err != nil {
		return ListSkillSuggestionFeedbackOutput{}, err
	}
	return ListSkillSuggestionFeedbackOutput{ProjectSlug: project.Slug, ChangeID: input.ChangeID, Feedback: buildSkillFeedback(result.Feedback)}, nil
}

// SkillSuggestionOutcome is what approving a suggestion did.
type SkillSuggestionOutcome string

const (
	// SkillSuggestionApplied recorded a new version and closed the suggestion.
	SkillSuggestionApplied SkillSuggestionOutcome = "applied"

	// SkillSuggestionPartiallyApplied recorded a new version from the named
	// changes and left the suggestion open carrying the rest, rebased onto it.
	SkillSuggestionPartiallyApplied SkillSuggestionOutcome = "partially_applied"

	// SkillSuggestionSuperseded recorded nothing: the skill had moved past the
	// version the suggestion was written against, so it was closed as stale.
	SkillSuggestionSuperseded SkillSuggestionOutcome = "superseded"
)

// ApproveSkillSuggestionInput names exactly what a reviewer is taking from one
// suggestion. Either ChangeIDs or Content is set, never both.
type ApproveSkillSuggestionInput struct {
	// ProjectSlug is the project that owns the suggestion.
	ProjectSlug string

	// SuggestionID is the suggestion being approved.
	SuggestionID string

	// ChangeIDs are the reviewed changes to take. Naming every change takes the
	// whole suggestion; a change proposed after the review is never taken
	// implicitly, because it is not in the list.
	ChangeIDs []string

	// Content is a complete edited SKILL.md recorded in place of the proposed
	// changes, for a reviewer who corrected the suggestion before taking it.
	Content string

	// Files are the supporting files of the new version. Nil keeps the files
	// of the suggestion's base version; an empty list removes them.
	Files []SkillFileToolInput

	// ExpectedBaseVersionID is the base version of the suggestion the user
	// reviewed. When set, an approval after another one rebased the
	// suggestion is refused, so a draft of the old base cannot overwrite a
	// newer correction. Empty skips the check.
	ExpectedBaseVersionID string
}

type ApproveSkillSuggestionOutput struct {
	ProjectSlug string                  `json:"project_slug"`
	Outcome     SkillSuggestionOutcome  `json:"outcome"`
	Skill       SkillSummary            `json:"skill"`
	Version     *SkillVersionSummary    `json:"version,omitempty"`
	Remaining   *SkillSuggestionSummary `json:"remaining_suggestion,omitempty"`
	NextAction  string                  `json:"next_action"`
}

// ApproveSkillSuggestion records a new skill version from a reviewed
// suggestion through the same service path the dashboard uses, so the stale
// check, version recording, suggestion state change, and audit event happen
// in one transaction. The skill is read back afterwards so the result reports
// the committed latest version rather than echoing the request.
func (s *SkillsService) ApproveSkillSuggestion(ctx context.Context, principal Principal, input ApproveSkillSuggestionInput) (ApproveSkillSuggestionOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ApproveSkillSuggestionOutput{}, err
	}
	if _, err := uuid.Parse(input.SuggestionID); err != nil {
		return ApproveSkillSuggestionOutput{}, ErrRegistrationInvalid
	}
	hasContent := strings.TrimSpace(input.Content) != ""
	// With content, change_ids name the supporting-file changes taken on top
	// of it; the skills service refuses any that edit SKILL.md.
	if len(input.ChangeIDs) == 0 && !hasContent {
		return ApproveSkillSuggestionOutput{}, ErrRegistrationInvalid
	}
	for _, id := range input.ChangeIDs {
		if _, err := uuid.Parse(id); err != nil {
			return ApproveSkillSuggestionOutput{}, ErrRegistrationInvalid
		}
	}
	var expectedBaseVersionID *string
	if input.ExpectedBaseVersionID != "" {
		if _, err := uuid.Parse(input.ExpectedBaseVersionID); err != nil {
			return ApproveSkillSuggestionOutput{}, ErrRegistrationInvalid
		}
		expectedBaseVersionID = &input.ExpectedBaseVersionID
	}
	files, err := skillFileInputs(input.Files)
	if err != nil {
		return ApproveSkillSuggestionOutput{}, err
	}
	payload := &genskills.ApproveSuggestionPayload{
		ID:        input.SuggestionID,
		Content:   nil,
		ChangeIds: input.ChangeIDs,
		Files:     files,
		// The user confirms against the suggestion they were shown. Pinning
		// its base refuses an approval after another one rebased it, as the
		// dashboard editor does, so a surviving change ID cannot carry an old
		// draft over a newer correction.
		ExpectedBaseVersionID: expectedBaseVersionID,
		SessionToken:          nil,
		ApikeyToken:           nil,
		ProjectSlugInput:      nil,
	}
	if hasContent {
		if err := checkSkillContent(input.Content); err != nil {
			return ApproveSkillSuggestionOutput{}, err
		}
		payload.Content = &input.Content
	}
	result, err := s.skills.ApproveSuggestion(ctx, payload)
	if err != nil {
		return ApproveSkillSuggestionOutput{}, err
	}

	output := ApproveSkillSuggestionOutput{
		ProjectSlug: project.Slug,
		Outcome:     SkillSuggestionOutcome(result.Outcome),
		Skill:       SkillSummary{},
		Version:     nil,
		Remaining:   nil,
		NextAction:  "",
	}
	if result.Version != nil {
		version := buildSkillVersionSummary(result.Version, false)
		output.Version = &version
	}
	switch output.Outcome {
	case SkillSuggestionApplied:
		output.NextAction = "The new version is now the skill's latest. Plugins and assistants that already carry this skill and track its latest version pick it up; nobody new receives it."
	case SkillSuggestionPartiallyApplied:
		if result.Suggestion != nil {
			remaining := buildSkillSuggestions([]*types.SkillEditSuggestion{result.Suggestion}, false)
			output.Remaining = &remaining[0]
		}
		output.NextAction = "The changes you named are in the new version. The rest stay proposed against it; review them with list_skill_suggestions, then approve or dismiss them."
	case SkillSuggestionSuperseded:
		output.NextAction = "Nothing was recorded. The skill changed after this suggestion was written, so it was closed as out of date. Read the current version with get_skill before proposing the change again."
	}

	var skillID string
	switch {
	case result.Suggestion != nil:
		skillID = result.Suggestion.SkillID
	case result.Version != nil:
		skillID = result.Version.SkillID
	default:
		return ApproveSkillSuggestionOutput{}, fmt.Errorf("approve skill suggestion: result names no skill")
	}
	current, err := s.skills.Get(ctx, &genskills.GetPayload{
		ID:               skillID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return ApproveSkillSuggestionOutput{}, err
	}
	output.Skill = buildSkillSummary(current.Skill)
	return output, nil
}

type DismissSkillSuggestionInput struct {
	// ProjectSlug is the project that owns the suggestion.
	ProjectSlug string

	// SuggestionID is the suggestion being dismissed.
	SuggestionID string
}

type DismissSkillSuggestionOutput struct {
	ProjectSlug string                 `json:"project_slug"`
	Suggestion  SkillSuggestionSummary `json:"suggestion"`
}

// DismissSkillSuggestion closes a suggestion without changing the skill. The
// skills service treats a repeat as a no-op, so a retry is safe.
func (s *SkillsService) DismissSkillSuggestion(ctx context.Context, principal Principal, input DismissSkillSuggestionInput) (DismissSkillSuggestionOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return DismissSkillSuggestionOutput{}, err
	}
	if _, err := uuid.Parse(input.SuggestionID); err != nil {
		return DismissSkillSuggestionOutput{}, ErrRegistrationInvalid
	}
	dismissed, err := s.skills.DismissSuggestion(ctx, &genskills.DismissSuggestionPayload{
		ID:               input.SuggestionID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return DismissSkillSuggestionOutput{}, err
	}
	return DismissSkillSuggestionOutput{
		ProjectSlug: project.Slug,
		Suggestion:  buildSkillSuggestions([]*types.SkillEditSuggestion{dismissed}, false)[0],
	}, nil
}

func (s *SkillsService) DistributeSkill(ctx context.Context, principal Principal, input DistributeSkillInput) (DistributeSkillOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return DistributeSkillOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return DistributeSkillOutput{}, ErrRegistrationInvalid
	}
	if (strings.TrimSpace(input.Plugin) == "") == (strings.TrimSpace(input.Assistant) == "") {
		return DistributeSkillOutput{}, ErrRegistrationInvalid
	}

	target, err := s.resolveTarget(ctx, principal, project, input.Plugin, input.Assistant)
	if err != nil {
		return DistributeSkillOutput{}, err
	}
	payload := &genskills.DistributePayload{
		ID:               input.SkillID,
		PluginID:         nil,
		AssistantID:      nil,
		PinnedVersionID:  nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	}
	if target.Kind == SkillTargetPlugin {
		payload.PluginID = &target.ID
	} else {
		payload.AssistantID = &target.ID
	}
	// Distribution is idempotent on project, target, and skill downstream, so a
	// repeat call converges on the same attachment rather than adding a second.
	distribution, err := s.skills.Distribute(ctx, payload)
	if err != nil {
		return DistributeSkillOutput{}, err
	}
	return DistributeSkillOutput{
		ProjectSlug:       project.Slug,
		SkillID:           distribution.SkillID,
		SkillName:         distribution.SkillName,
		Target:            target,
		DistributionID:    distribution.ID,
		ResolvedVersionID: distribution.ResolvedVersionID,
		Message:           fmt.Sprintf("This skill is now part of the %s %q, so agents using it will load it.", target.Kind, target.Name),
	}, nil
}

// ListSkillDistributionsInput narrows the listing. A plugin is named on the
// same terms distribute_skill accepts — id, slug, or exact name — and is
// resolved to exactly one plugin or refused, so a filter never silently
// matches a plugin the caller did not mean.
type ListSkillDistributionsInput struct {
	ProjectSlug string
	SkillID     string
	Plugin      string
	Cursor      string
	Limit       int
}

// SkillDistributionSummary is one active distribution as the caller sees it:
// which skill reaches which target, and which version it resolves to.
type SkillDistributionSummary struct {
	ID               string      `json:"id"`
	SkillID          string      `json:"skill_id"`
	SkillName        string      `json:"skill_name"`
	SkillDisplayName string      `json:"skill_display_name"`
	Target           SkillTarget `json:"target"`

	// PinnedVersionID is set only when the distribution is held to one version.
	PinnedVersionID string `json:"pinned_version_id,omitempty"`

	// FollowsLatest is true when nothing is pinned, so the distribution moves
	// to each newly recorded valid version on its own.
	FollowsLatest bool `json:"follows_latest"`

	// ResolvedVersionID is the version agents load right now. It is absent
	// when the distribution has no version it can serve.
	ResolvedVersionID string `json:"resolved_version_id,omitempty" jsonschema:"version agents load from this distribution now; absent when it has no version it can serve, which happens when it follows the latest version and the skill has authored versions but none of them is valid"`
	CreatedAt         string `json:"created_at"`
	UpdatedAt         string `json:"updated_at"`

	// LastLoadedOverMcpAt is when an agent last read this skill over one of
	// the project's hosted MCP servers. It is a per-skill value, so every
	// distribution of one skill reports the same time, and it says nothing
	// about which plugin served the read. Absent when the skill was never
	// loaded over MCP; loads reported by coding-agent hooks do not move it.
	LastLoadedOverMcpAt *string `json:"last_loaded_over_mcp_at,omitempty" jsonschema:"RFC 3339 time an agent last read this skill over a hosted MCP server; per skill, so every distribution of the same skill carries the same value; absent when never loaded over MCP"`
}

type ListSkillDistributionsOutput struct {
	ProjectSlug   string                     `json:"project_slug"`
	Distributions []SkillDistributionSummary `json:"distributions"`
	NextCursor    string                     `json:"next_cursor,omitempty"`

	// ServedBy is the MCP surfaces that serve the listed skill — or every
	// skill in the project when none is named — over MCP, from the skill's
	// live links. It is read on the first page only, and is empty when
	// serving skills over MCP is off for the organization.
	ServedBy []SkillMCPLinkSummary `json:"served_by"`

	// ServedByTruncated is true when more links exist than ServedBy holds.
	ServedByTruncated bool `json:"served_by_truncated,omitempty"`
}

// ListSkillDistributions reads the active plugin distributions in a project.
// The skills service lists plugin-channel distributions only; whether an
// assistant carries a skill is reported per skill by GetSkill.
func (s *SkillsService) ListSkillDistributions(ctx context.Context, principal Principal, input ListSkillDistributionsInput) (ListSkillDistributionsOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return ListSkillDistributionsOutput{}, err
	}
	skillID := strings.TrimSpace(input.SkillID)
	if skillID != "" {
		if parsed, err := uuid.Parse(skillID); err != nil || parsed == uuid.Nil {
			return ListSkillDistributionsOutput{}, ErrRegistrationInvalid
		}
	}
	var pluginID *string
	if strings.TrimSpace(input.Plugin) != "" {
		// The skills service checks skill read when the listing reaches it,
		// which is after the plugin name has been resolved. The same check runs
		// here first, so a caller without skill read is refused the same way
		// whether or not the plugin it named exists.
		if err := s.requireSkillRead(ctx, project, skillID); err != nil {
			return ListSkillDistributionsOutput{}, err
		}
		target, err := s.resolveTarget(ctx, principal, project, input.Plugin, "")
		if err != nil {
			return ListSkillDistributionsOutput{}, err
		}
		pluginID = &target.ID
	}
	result, err := s.skills.ListDistributions(ctx, &genskills.ListDistributionsPayload{
		SkillID:          optionalString(skillID),
		PluginID:         pluginID,
		Cursor:           optionalString(strings.TrimSpace(input.Cursor)),
		Limit:            boundedSkillInsightLimit(input.Limit),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return ListSkillDistributionsOutput{}, err
	}
	distributions := make([]SkillDistributionSummary, 0, len(result.Distributions))
	for _, row := range result.Distributions {
		if row == nil {
			continue
		}
		distributions = append(distributions, SkillDistributionSummary{
			ID:               row.ID,
			SkillID:          row.SkillID,
			SkillName:        row.SkillName,
			SkillDisplayName: row.SkillDisplayName,
			Target: SkillTarget{
				Kind:      SkillTargetPlugin,
				ID:        row.PluginID,
				Name:      row.PluginName,
				Slug:      "",
				IsDefault: false,
			},
			PinnedVersionID:     stringOrEmpty(row.PinnedVersionID),
			FollowsLatest:       row.PinnedVersionID == nil,
			ResolvedVersionID:   stringOrEmpty(row.ResolvedVersionID),
			CreatedAt:           row.CreatedAt,
			UpdatedAt:           row.UpdatedAt,
			LastLoadedOverMcpAt: row.LastLoadedOverMcpAt,
		})
	}
	servedBy := []SkillMCPLinkSummary{}
	servedByTruncated := false
	if strings.TrimSpace(input.Cursor) == "" {
		servedBy, servedByTruncated, err = s.servedBy(ctx, skillID)
		if err != nil {
			return ListSkillDistributionsOutput{}, err
		}
	}
	return ListSkillDistributionsOutput{
		ProjectSlug:       project.Slug,
		Distributions:     distributions,
		NextCursor:        stringOrEmpty(result.NextCursor),
		ServedBy:          servedBy,
		ServedByTruncated: servedByTruncated,
	}, nil
}

// requireSkillRead is the skills service's own read policy: a skill grant
// selects either the whole project or the one skill named.
func (s *SkillsService) requireSkillRead(ctx context.Context, project ResolvedProject, skillID string) error {
	checks := []authz.Check{authz.Skills(authz.ProjectIDOf(project.ID)).Read()}
	if skillID != "" {
		checks = append(checks, authz.Skill(authz.SkillIDFrom(skillID)).Read())
	}
	return s.grants.Require(ctx, authz.Either(checks...))
}

// UndistributeSkillInput names exactly one target on the same terms as
// DistributeSkillInput. The idempotency key is required so a retry loop is
// shaped like the other Platform MCP mutations; revocation itself converges,
// so a repeat with the same key finds nothing left to revoke and reports the
// same end state.
type UndistributeSkillInput struct {
	ProjectSlug    string
	SkillID        string
	Plugin         string
	Assistant      string
	IdempotencyKey string
}

// UndistributeSkillOutput is the receipt for a revocation. It mirrors
// DistributeSkillOutput so a caller reads the same skill and target back from
// both halves of the operation.
type UndistributeSkillOutput struct {
	ProjectSlug string      `json:"project_slug"`
	SkillID     string      `json:"skill_id"`
	SkillName   string      `json:"skill_name"`
	Target      SkillTarget `json:"target"`
	Message     string      `json:"message"`
}

// UndistributeSkill takes a skill back from one plugin or assistant. The
// skills service enforces the write permission the target demands — plugin
// write for a plugin, project write for an assistant — and treats a
// distribution that is already gone as a no-op, so the call is safe to repeat.
func (s *SkillsService) UndistributeSkill(ctx context.Context, principal Principal, input UndistributeSkillInput) (UndistributeSkillOutput, error) {
	ctx, project, err := s.begin(ctx, principal, input.ProjectSlug)
	if err != nil {
		return UndistributeSkillOutput{}, err
	}
	if _, err := uuid.Parse(input.SkillID); err != nil {
		return UndistributeSkillOutput{}, ErrRegistrationInvalid
	}
	if (strings.TrimSpace(input.Plugin) == "") == (strings.TrimSpace(input.Assistant) == "") {
		return UndistributeSkillOutput{}, ErrRegistrationInvalid
	}
	key := strings.TrimSpace(input.IdempotencyKey)
	if key == "" || len(key) > maxSkillIdempotencyKeyLength {
		return UndistributeSkillOutput{}, ErrRegistrationInvalid
	}

	// The revocation returns no body, so the skill is read first: that names
	// it in the receipt, refuses a skill this project does not have as
	// not_found before anything is revoked, and — because the read is
	// authorized by the skills service — refuses a caller without skill access
	// before any target is resolved, so the refusal does not reveal whether
	// the named plugin or assistant exists.
	current, err := s.skills.Get(ctx, &genskills.GetPayload{
		ID:               input.SkillID,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	if err != nil {
		return UndistributeSkillOutput{}, err
	}
	target, err := s.resolveTarget(ctx, principal, project, input.Plugin, input.Assistant)
	if err != nil {
		return UndistributeSkillOutput{}, err
	}
	payload := &genskills.UndistributePayload{
		ID:               input.SkillID,
		PluginID:         nil,
		AssistantID:      nil,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	}
	if target.Kind == SkillTargetPlugin {
		payload.PluginID = &target.ID
	} else {
		payload.AssistantID = &target.ID
	}
	if err := s.skills.Undistribute(ctx, payload); err != nil {
		return UndistributeSkillOutput{}, err
	}
	return UndistributeSkillOutput{
		ProjectSlug: project.Slug,
		SkillID:     current.Skill.ID,
		SkillName:   current.Skill.Name,
		Target:      target,
		Message:     fmt.Sprintf("This skill is no longer part of the %s %q, so agents using it stop loading it. The skill and its versions are unchanged.", target.Kind, target.Name),
	}, nil
}

// resolveTarget matches one plugin or assistant exactly. A name that matches
// nothing is not_found and a name that matches more than one is ambiguous;
// neither falls back to the default plugin.
func (s *SkillsService) resolveTarget(ctx context.Context, principal Principal, project ResolvedProject, plugin, assistant string) (SkillTarget, error) {
	// Resolution reads a far wider window than the advice list shows. Trimming
	// the candidates a name is matched against would turn a target that exists
	// into not_found, which is exactly the wrong direction for a refusal that
	// is supposed to mean "you named something that is not there".
	candidates, err := s.targets.SkillTargets(ctx, principal.OrganizationID, project.ID, maxSkillTargetLookup)
	if err != nil {
		return SkillTarget{}, err
	}
	wanted := strings.TrimSpace(plugin)
	kind := SkillTargetPlugin
	if wanted == "" {
		wanted = strings.TrimSpace(assistant)
		kind = SkillTargetAssistant
	}

	matches := make([]SkillTarget, 0, 2)
	for _, candidate := range candidates {
		if candidate.Kind == kind && matchesTargetName(candidate.ID, candidate.Slug, candidate.Name, wanted) {
			matches = append(matches, candidate)
		}
	}
	switch len(matches) {
	case 0:
		return SkillTarget{}, ErrSkillTargetNotFound
	case 1:
		return matches[0], nil
	default:
		return SkillTarget{}, ErrSkillTargetAmbiguous
	}
}

// authoringResult states what an authoring write did and, deliberately, what it
// did not do. A failure to list targets degrades the advice rather than the
// write: the skill is saved either way, and refusing here would report a
// successful, already-committed write as an error.
func (s *SkillsService) authoringResult(ctx context.Context, principal Principal, project ResolvedProject, result *genskills.RecordSkillResult) SkillAuthoringResult {
	targets, err := s.targets.SkillTargets(ctx, principal.OrganizationID, project.ID, maxSkillTargetCandidates)
	if err != nil {
		targets = nil
	}
	targets = adviceTargets(targets, maxSkillTargetCandidates)
	authored := SkillAuthoringResult{
		ProjectSlug:         project.Slug,
		Skill:               buildSkillSummary(result.Skill),
		Version:             SkillVersionSummary{},
		CreatedSkill:        result.CreatedSkill,
		CreatedVersion:      result.CreatedVersion,
		Distributed:         false,
		InertMessage:        "This skill is saved, but no agent loads it yet. Give it to a plugin or an assistant with distribute_skill, or serve it from an MCP server or gateway with link_skill_to_mcp, for it to take effect.",
		NextAction:          "distribute_skill",
		DistributionTargets: targets,
	}
	if result.Version != nil {
		authored.Version = buildSkillVersionSummary(result.Version, false)
	}
	return authored
}

func buildSkillSummary(skill *types.Skill) SkillSummary {
	if skill == nil {
		return SkillSummary{}
	}
	return SkillSummary{
		ID:                  skill.ID,
		Name:                skill.Name,
		DisplayName:         skill.DisplayName,
		Summary:             stringOrEmpty(skill.Summary),
		Tags:                skill.Tags,
		LatestVersionID:     stringOrEmpty(skill.LatestVersionID),
		VersionCount:        skill.VersionCount,
		HasValidVersion:     skill.HasValidVersion,
		UpdatedAt:           skill.UpdatedAt,
		LastLoadedOverMcpAt: skill.LastLoadedOverMcpAt,
	}
}

func buildSkillVersionSummary(version *types.SkillVersion, includeContent bool) SkillVersionSummary {
	if version == nil {
		return SkillVersionSummary{}
	}
	summary := SkillVersionSummary{
		ID:               version.ID,
		CanonicalSHA256:  version.CanonicalSha256,
		ServedDigest:     "",
		SpecValid:        version.SpecValid,
		ValidationErrors: nil,
		CreatedAt:        version.CreatedAt,
		Content:          "",
		ContentTruncated: false,
		Files:            nil,
	}
	for _, file := range version.Files {
		if file == nil {
			continue
		}
		summary.Files = append(summary.Files, SkillFileSummary{
			Path:        file.Path,
			SHA256:      file.Sha256,
			SizeBytes:   file.SizeBytes,
			ContentType: file.ContentType,
		})
	}
	if version.SpecValid && version.RawSha256 != "" {
		summary.ServedDigest = mcpskills.Digest(version.RawSha256)
	}
	for _, validationError := range version.ValidationErrors {
		if validationError == nil {
			continue
		}
		summary.ValidationErrors = append(summary.ValidationErrors, validationError.Message)
	}
	if includeContent {
		content := version.Content
		if len(content) > maxSkillContentBytes {
			// Cut on a rune boundary. Slicing bytes can land mid-rune and hand
			// the caller a manifest whose last character is mojibake.
			content = strings.ToValidUTF8(content[:maxSkillContentBytes], "")
			summary.ContentTruncated = true
		}
		summary.Content = content
	}
	return summary
}

// skillFileInputs converts tool-supplied supporting files to the management
// API shape, preserving nil so an omitted list still means "keep the base
// version's files". Path and size rules are enforced by the skills service.
func skillFileInputs(files []SkillFileToolInput) ([]*types.SkillFileInput, error) {
	if files == nil {
		return nil, nil
	}
	inputs := make([]*types.SkillFileInput, 0, len(files))
	for _, file := range files {
		// Exactly one byte source must be given; one explicitly empty field
		// is a zero-byte file.
		switch {
		case file.hasContent() && file.hasContentBase64():
			return nil, ErrSkillFileContentAmbiguous
		case !file.hasContent() && !file.hasContentBase64():
			return nil, ErrSkillFileContentMissing
		}
		content := []byte(file.Content)
		if file.hasContentBase64() {
			decoded, err := base64.StdEncoding.DecodeString(file.ContentBase64)
			if err != nil {
				return nil, ErrSkillFileContentInvalid
			}
			content = decoded
		}
		inputs = append(inputs, &types.SkillFileInput{
			Path:        file.Path,
			Content:     content,
			ContentType: optionalString(strings.TrimSpace(file.ContentType)),
		})
	}
	return inputs, nil
}

func checkSkillContent(content string) error {
	if strings.TrimSpace(content) == "" {
		return ErrRegistrationInvalid
	}
	if len(content) > maxSkillContentBytes {
		return ErrSkillContentTooLarge
	}
	return nil
}

func boundedSkillInsightLimit(limit int) int {
	if limit <= 0 {
		return 20
	}
	return min(limit, 50)
}

func buildSkillFeedback(rows []*genskills.SkillFeedback) []SkillFeedbackSummary {
	feedback := make([]SkillFeedbackSummary, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		feedback = append(feedback, SkillFeedbackSummary{ID: row.ID, Source: string(row.Source), Outcome: string(row.Outcome), Note: stringOrEmpty(row.Note), SkillVersionID: stringOrEmpty(row.SkillVersionID), ReviewedAt: stringOrEmpty(row.ReviewedAt), CreatedAt: row.CreatedAt})
	}
	return feedback
}

func buildSkillFeedbackCounts(counts *genskills.SkillFeedbackCounts) SkillFeedbackCounts {
	if counts == nil {
		return SkillFeedbackCounts{}
	}
	return SkillFeedbackCounts{Total: counts.Total, Helped: counts.Helped, PartiallyHelped: counts.PartiallyHelped, DidNotHelp: counts.DidNotHelp, Misleading: counts.Misleading, Harmful: counts.Harmful}
}

func buildSkillFeedbackMetrics(metrics *genskills.SkillFeedbackMetrics) SkillFeedbackMetrics {
	if metrics == nil {
		return SkillFeedbackMetrics{}
	}
	return SkillFeedbackMetrics{WindowStart: metrics.WindowStart, WindowEnd: metrics.WindowEnd, FeedbackInWindow: metrics.FeedbackInWindow, ActivationsInWindow: metrics.ActivationsInWindow, FeedbackActivationsInWindow: metrics.FeedbackActivationsInWindow, Unreviewed: metrics.Unreviewed, Converted: metrics.Converted}
}

func buildSkillFeedbackTimeline(rows []*genskills.SkillFeedbackTimelinePoint) []SkillFeedbackTimelinePoint {
	timeline := make([]SkillFeedbackTimelinePoint, 0, len(rows))
	for _, row := range rows {
		if row != nil {
			timeline = append(timeline, SkillFeedbackTimelinePoint{BucketStart: row.BucketStart, FeedbackCount: row.FeedbackCount})
		}
	}
	return timeline
}

func buildSkillSuggestions(rows []*types.SkillEditSuggestion, includeProposedContent bool) []SkillSuggestionSummary {
	suggestions := make([]SkillSuggestionSummary, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		changes := make([]SkillSuggestionChange, 0, len(row.Changes))
		for _, change := range row.Changes {
			if change != nil {
				changes = append(changes, SkillSuggestionChange{ID: change.ID, ProposedDiff: change.ProposedDiff, Rationale: change.Rationale, AppliesCleanly: change.AppliesCleanly, FeedbackCount: change.FeedbackCount, FeedbackSessionCount: change.FeedbackSessionCount, CreatedAt: change.CreatedAt, Path: change.Path})
			}
		}
		proposedContent := ""
		if includeProposedContent {
			proposedContent = row.ProposedContent
		}
		suggestions = append(suggestions, SkillSuggestionSummary{ID: row.ID, SkillID: row.SkillID, SkillName: row.SkillName, SkillDisplayName: row.SkillDisplayName, BaseVersionID: row.BaseVersionID, Changes: changes, ProposedContent: proposedContent, AppliesCleanly: row.AppliesCleanly, Rationale: row.Rationale, Status: row.Status, FeedbackCount: row.FeedbackCount, FeedbackSessionCount: row.FeedbackSessionCount, ScoredSessionCount: row.ScoredSessionCount, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt})
	}
	return suggestions
}

func stringOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// skillsRefusalCode maps a skills-service refusal onto the structured codes
// this surface returns. The service's own public message is carried through:
// it already says which manifest rule failed, and re-writing it here would
// leave the caller guessing at what to fix.
func skillsRefusalCode(err error) (string, string, bool) {
	var shareable *oops.ShareableError
	if !errors.As(err, &shareable) {
		return "", "", false
	}
	switch shareable.Code {
	case oops.CodeBadRequest, oops.CodeInvalid, oops.CodeUnsupportedMedia, oops.CodeRequestTooLarge:
		return "invalid_request", shareable.Error(), true
	case oops.CodeNotFound:
		return "not_found", shareable.Error(), true
	case oops.CodeConflict:
		return "conflict", shareable.Error(), true
	case oops.CodeUnauthorized, oops.CodeForbidden:
		return "forbidden", "You do not have the required skill permission in this project.", true
	case oops.CodeRateLimitExceeded:
		return "rate_limited", shareable.Error(), true
	case oops.CodeFailedPrecondition, oops.CodeInvariantViolation:
		return "conflict", shareable.Error(), true
	case oops.CodeUnavailable, oops.CodeGatewayError, oops.CodeNotImplemented:
		return unavailableCode, "Skills are temporarily unavailable. Try again shortly.", true
	case oops.CodeUnexpected, oops.CodeMethodNotAllowed, oops.CodeInsufficientCredits, oops.CodeInferenceDisabled, oops.CodeCanceled:
		return "", "", false
	default:
		return "", "", false
	}
}

// PostgresSkillTargets reads the distribution targets a project actually has.
//
// It reads the tables directly rather than calling the plugins and assistants
// management services: resolution needs two names and two ids, while those
// services return whole plugin and assistant records — and the plugins service
// provisions a missing default plugin as a side effect of listing, which is not
// something naming a target should do.
type PostgresSkillTargets struct {
	db *pgxpool.Pool
}

func NewPostgresSkillTargets(db *pgxpool.Pool) *PostgresSkillTargets {
	return &PostgresSkillTargets{db: db}
}

func (s *PostgresSkillTargets) SkillTargets(ctx context.Context, organizationID string, projectID uuid.UUID, limitPerKind int) ([]SkillTarget, error) {
	if s == nil || s.db == nil || organizationID == "" || projectID == uuid.Nil {
		return nil, ErrSkillsUnavailable
	}
	limit := limitPerKind
	// Clamped to the lookup ceiling before the narrowing conversion, so a caller
	// cannot ask for a page size that does not fit the query parameter.
	bounded := int32(min(max(limit, 1), maxSkillTargetLookup))
	queries := platformrepo.New(s.db)
	plugins, err := queries.ListPlatformMCPProjectPlugins(ctx, platformrepo.ListPlatformMCPProjectPluginsParams{
		ProjectID:      projectID,
		OrganizationID: organizationID,
		ResultLimit:    bounded,
	})
	if err != nil {
		return nil, fmt.Errorf("list platform mcp skill plugin targets: %w", err)
	}
	assistants, err := queries.ListPlatformMCPProjectAssistants(ctx, platformrepo.ListPlatformMCPProjectAssistantsParams{
		ProjectID:      projectID,
		OrganizationID: organizationID,
		ResultLimit:    bounded,
	})
	if err != nil {
		return nil, fmt.Errorf("list platform mcp skill assistant targets: %w", err)
	}
	targets := make([]SkillTarget, 0, len(plugins)+len(assistants))
	for _, plugin := range plugins {
		targets = append(targets, SkillTarget{
			Kind:      SkillTargetPlugin,
			ID:        plugin.ID.String(),
			Name:      plugin.Name,
			Slug:      plugin.Slug,
			IsDefault: plugin.IsDefault,
		})
	}
	for _, assistant := range assistants {
		targets = append(targets, SkillTarget{
			Kind:      SkillTargetAssistant,
			ID:        assistant.ID.String(),
			Name:      assistant.Name,
			Slug:      "",
			IsDefault: false,
		})
	}
	return targets, nil
}

// adviceTargets trims the targets named back to an authoring caller while
// keeping both kinds represented. Trimming the concatenation instead would let
// a project's plugins hide every assistant from the advice, which reads as
// "there is nowhere to send this" for the target the caller most likely wants.
func adviceTargets(targets []SkillTarget, limit int) []SkillTarget {
	if limit <= 0 || len(targets) <= limit {
		return targets
	}
	perKind := max(limit/2, 1)
	kept := make([]SkillTarget, 0, limit)
	counts := make(map[SkillTargetKind]int)
	for _, target := range targets {
		if len(kept) >= limit {
			break
		}
		if counts[target.Kind] < perKind {
			kept = append(kept, target)
			counts[target.Kind]++
		}
	}
	// A project holding only one kind still fills the whole allowance.
	for _, target := range targets {
		if len(kept) >= limit {
			break
		}
		if counts[target.Kind] >= perKind && !slices.Contains(kept, target) {
			kept = append(kept, target)
		}
	}
	return kept
}

// matchesTargetName accepts the id, the slug, or the exact name. All three are
// compared case-insensitively because a caller reading one off a dashboard or
// another tool should not have to reproduce its capitalization, but never by
// prefix or substring: a partial match is what turns "the marketing plugin"
// into someone else's plugin.
func matchesTargetName(id, slug, name, wanted string) bool {
	return (id != "" && strings.EqualFold(id, wanted)) ||
		(slug != "" && strings.EqualFold(slug, wanted)) ||
		strings.EqualFold(name, wanted)
}
