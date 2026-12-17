package platformmcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	genskills "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

const (
	testSkillID          = "6f2f4c0e-2f6a-4a0e-9c1a-1a2b3c4d5e6f"
	testSkillVersionID   = "5a1b2c3d-4e5f-4a6b-8c9d-0e1f2a3b4c5d"
	testDefaultPluginID  = "11111111-1111-4111-8111-111111111111"
	testMarketingPlugin  = "22222222-2222-4222-8222-222222222222"
	testAssistantID      = "33333333-3333-4333-8333-333333333333"
	testSkillProjectSlug = "acme"
)

type recordingSkillsManagement struct {
	created                   *genskills.CreatePayload
	proposedChange            *genskills.CreateChangeRequestPayload
	updated                   *genskills.UpdatePayload
	distributed               *genskills.DistributePayload
	undistributed             []*genskills.UndistributePayload
	revokedNow                []bool
	revokedTargets            map[string]bool
	listedDistributions       *genskills.ListDistributionsPayload
	skill                     *types.Skill
	latestVersion             *types.SkillVersion
	recordResult              *genskills.RecordSkillResult
	distribution              *types.SkillDistribution
	err                       error
	assistantCount            int64
	listVersionsOut           *genskills.ListSkillVersionsResult
	listFeedbackOut           *genskills.ListSkillFeedbackResult
	listSuggestionsOut        *genskills.ListSkillSuggestionsResult
	listSuggestionFeedbackOut *genskills.ListSkillSuggestionFeedbackResult
	approved                  *genskills.ApproveSuggestionPayload
	approveOut                *genskills.ApproveSkillSuggestionResult
	dismissed                 *genskills.DismissSuggestionPayload
	dismissOut                *types.SkillEditSuggestion
	pluginDistributions       []*types.PluginSkillDistribution
	links                     []*types.SkillLink
	linked                    []*genskills.LinkPayload
	unlinked                  []string
	linksErr                  error
	versionFileRead           *genskills.GetVersionFilePayload
	versionFile               *types.SkillVersionFileContent
	versionFileLimit          int64
}

func (s *recordingSkillsManagement) Create(_ context.Context, payload *genskills.CreatePayload) (*genskills.RecordSkillResult, error) {
	s.created = payload
	if s.err != nil {
		return nil, s.err
	}
	return s.recordResult, nil
}

func (s *recordingSkillsManagement) CreateChangeRequest(_ context.Context, payload *genskills.CreateChangeRequestPayload) (*types.SkillChangeRequest, error) {
	s.proposedChange = payload
	if s.err != nil {
		return nil, s.err
	}
	return &types.SkillChangeRequest{
		ID: "44444444-4444-4444-8444-444444444444", SkillID: payload.ID, BaseVersionID: testSkillVersionID,
		Title: payload.Title, Description: payload.Description, Content: payload.Content, Status: "open",
		OutOfDate: false, Revision: 1, CreatedByUserID: "user_1", ResolvedByUserID: nil, ResolvedAt: nil, MergedVersionID: nil,
		Files: nil, CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z",
	}, nil
}

func (s *recordingSkillsManagement) Update(_ context.Context, payload *genskills.UpdatePayload) (*types.Skill, error) {
	s.updated = payload
	if s.err != nil {
		return nil, s.err
	}
	return s.skill, nil
}

func (s *recordingSkillsManagement) List(_ context.Context, _ *genskills.ListPayload) (*genskills.ListSkillsResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &genskills.ListSkillsResult{Skills: []*types.Skill{s.skill}, TotalCount: 1, NextCursor: nil}, nil
}

func (s *recordingSkillsManagement) Get(_ context.Context, _ *genskills.GetPayload) (*genskills.GetSkillResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &genskills.GetSkillResult{
		Skill:                   s.skill,
		LatestVersion:           s.latestVersion,
		Adoption:                nil,
		SightingTimeline:        nil,
		Drift:                   nil,
		AssistantCount:          s.assistantCount,
		PromptInjectionFindings: nil,
	}, nil
}

func (s *recordingSkillsManagement) ListVersions(_ context.Context, _ *genskills.ListVersionsPayload) (*genskills.ListSkillVersionsResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.listVersionsOut, nil
}

func (s *recordingSkillsManagement) ListFeedback(_ context.Context, _ *genskills.ListFeedbackPayload) (*genskills.ListSkillFeedbackResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.listFeedbackOut, nil
}

func (s *recordingSkillsManagement) ListSuggestions(_ context.Context, _ *genskills.ListSuggestionsPayload) (*genskills.ListSkillSuggestionsResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.listSuggestionsOut, nil
}

func (s *recordingSkillsManagement) ListSuggestionFeedback(_ context.Context, _ *genskills.ListSuggestionFeedbackPayload) (*genskills.ListSkillSuggestionFeedbackResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.listSuggestionFeedbackOut, nil
}

func (s *recordingSkillsManagement) ApproveSuggestion(_ context.Context, payload *genskills.ApproveSuggestionPayload) (*genskills.ApproveSkillSuggestionResult, error) {
	s.approved = payload
	if s.err != nil {
		return nil, s.err
	}
	return s.approveOut, nil
}

func (s *recordingSkillsManagement) GetVersionFileUpTo(_ context.Context, payload *genskills.GetVersionFilePayload, maxContentBytes int64) (*types.SkillVersionFileContent, bool, error) {
	s.versionFileRead = payload
	s.versionFileLimit = maxContentBytes
	if s.err != nil {
		return nil, false, s.err
	}
	if s.versionFile.SizeBytes > maxContentBytes {
		withoutContent := *s.versionFile
		withoutContent.Content = nil
		return &withoutContent, true, nil
	}
	return s.versionFile, false, nil
}

func (s *recordingSkillsManagement) DismissSuggestion(_ context.Context, payload *genskills.DismissSuggestionPayload) (*types.SkillEditSuggestion, error) {
	s.dismissed = payload
	if s.err != nil {
		return nil, s.err
	}
	return s.dismissOut, nil
}

func (s *recordingSkillsManagement) ListDistributions(_ context.Context, payload *genskills.ListDistributionsPayload) (*genskills.ListSkillDistributionsResult, error) {
	s.listedDistributions = payload
	if s.err != nil {
		return nil, s.err
	}
	return &genskills.ListSkillDistributionsResult{Distributions: s.pluginDistributions, NextCursor: nil}, nil
}

func (s *recordingSkillsManagement) Distribute(_ context.Context, payload *genskills.DistributePayload) (*types.SkillDistribution, error) {
	s.distributed = payload
	if s.err != nil {
		return nil, s.err
	}
	return s.distribution, nil
}

// Undistribute models the skills service's convergence: the first revocation
// of a target finds an active distribution and ends it; a repeat finds it
// already gone and returns success without doing anything.
func (s *recordingSkillsManagement) Undistribute(_ context.Context, payload *genskills.UndistributePayload) error {
	s.undistributed = append(s.undistributed, payload)
	if s.err != nil {
		return s.err
	}
	key := payload.ID + "/" + stringOrEmpty(payload.PluginID) + "/" + stringOrEmpty(payload.AssistantID)
	if s.revokedTargets == nil {
		s.revokedTargets = map[string]bool{}
	}
	s.revokedNow = append(s.revokedNow, !s.revokedTargets[key])
	s.revokedTargets[key] = true
	return nil
}

// Link models the skills service's upsert: a repeat for the same skill and
// target keeps the live link and only moves its pin.
func (s *recordingSkillsManagement) Link(_ context.Context, payload *genskills.LinkPayload) (*types.SkillLink, error) {
	s.linked = append(s.linked, payload)
	if s.linksErr != nil {
		return nil, s.linksErr
	}
	for _, link := range s.links {
		if link.SkillID == payload.ID && link.TargetKind == payload.TargetKind &&
			stringOrEmpty(link.McpServerID) == stringOrEmpty(payload.McpServerID) &&
			stringOrEmpty(link.MetaMcpServerID) == stringOrEmpty(payload.MetaMcpServerID) {
			link.PinnedVersionID = payload.PinnedVersionID
			return link, nil
		}
	}
	name := "add-mcp"
	if s.skill != nil {
		name = s.skill.Name
	}
	var targetName *string
	switch {
	case payload.McpServerID != nil:
		targetName = new("Docs Server")
	case payload.MetaMcpServerID != nil:
		targetName = new("Team Gateway")
	}
	link := &types.SkillLink{
		ID: uuid.NewString(), SkillID: payload.ID, SkillName: name, SkillDisplayName: name,
		TargetKind: payload.TargetKind, McpServerID: payload.McpServerID, MetaMcpServerID: payload.MetaMcpServerID,
		TargetName: targetName, PinnedVersionID: payload.PinnedVersionID, HasValidVersion: true, CreatedAt: "2026-10-20T00:00:00Z",
	}
	s.links = append(s.links, link)
	return link, nil
}

func (s *recordingSkillsManagement) Unlink(_ context.Context, payload *genskills.UnlinkPayload) error {
	s.unlinked = append(s.unlinked, payload.LinkID)
	if s.linksErr != nil {
		return s.linksErr
	}
	kept := s.links[:0]
	for _, link := range s.links {
		if link.ID != payload.LinkID {
			kept = append(kept, link)
		}
	}
	s.links = kept
	return nil
}

func (s *recordingSkillsManagement) ListLinks(_ context.Context, payload *genskills.ListLinksPayload) (*genskills.ListSkillLinksResult, error) {
	if s.linksErr != nil {
		return nil, s.linksErr
	}
	out := []*types.SkillLink{}
	for _, link := range s.links {
		if payload.SkillID != nil && link.SkillID != *payload.SkillID {
			continue
		}
		if payload.TargetKind != nil && link.TargetKind != *payload.TargetKind {
			continue
		}
		if payload.McpServerID != nil && stringOrEmpty(link.McpServerID) != *payload.McpServerID {
			continue
		}
		if payload.MetaMcpServerID != nil && stringOrEmpty(link.MetaMcpServerID) != *payload.MetaMcpServerID {
			continue
		}
		out = append(out, link)
	}
	// Pages like the skills service: the cursor is the offset of the next
	// link, and a page holds at most Limit links.
	start := 0
	if payload.Cursor != nil {
		offset, err := strconv.Atoi(*payload.Cursor)
		if err != nil || offset < 0 || offset > len(out) {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid skill link cursor")
		}
		start = offset
	}
	out = out[start:]
	var next *string
	if payload.Limit > 0 && len(out) > payload.Limit {
		out = out[:payload.Limit]
		next = new(strconv.Itoa(start + payload.Limit))
	}
	return &genskills.ListSkillLinksResult{Links: out, NextCursor: next}, nil
}

type stubSkillTargets struct{ targets []SkillTarget }

func (s stubSkillTargets) SkillTargets(_ context.Context, _ string, _ uuid.UUID, limit int) ([]SkillTarget, error) {
	if len(s.targets) > limit {
		return s.targets[:limit], nil
	}
	return s.targets, nil
}

type stubSkillProjects struct{ err error }

func (s stubSkillProjects) ResolveProject(_ context.Context, _, projectSlug string) (ResolvedProject, error) {
	if s.err != nil {
		return ResolvedProject{}, s.err
	}
	return ResolvedProject{ID: uuid.MustParse("44444444-4444-4444-8444-444444444444"), Name: "Acme", Slug: projectSlug}, nil
}

// passthroughGrants stands in for the RBAC engine. Grant loading is exercised
// against a real database in the vertical slice test; here it only has to not
// be the thing under test.
type passthroughGrants struct{}

func (passthroughGrants) PrepareContext(ctx context.Context) (context.Context, error) {
	return ctx, nil
}

func (passthroughGrants) Require(context.Context, ...authz.Check) error {
	return nil
}

// denyingGrants is an RBAC engine that finds no skill grant for the caller.
type denyingGrants struct{}

func (denyingGrants) PrepareContext(ctx context.Context) (context.Context, error) {
	return ctx, nil
}

func (denyingGrants) Require(context.Context, ...authz.Check) error {
	return oops.C(oops.CodeForbidden)
}

// countingSkillTargets records whether target resolution was ever consulted.
type countingSkillTargets struct {
	targets []SkillTarget
	calls   int
}

func (s *countingSkillTargets) SkillTargets(_ context.Context, _ string, _ uuid.UUID, _ int) ([]SkillTarget, error) {
	s.calls++
	return s.targets, nil
}

type stubSkillsGate struct {
	enabled bool
	err     error
}

func (s stubSkillsGate) Enabled(_ context.Context, _, _ string) (bool, error) {
	return s.enabled, s.err
}

func (s stubSkillsGate) EnabledOrganization(_ context.Context, _ string) (bool, error) {
	return s.enabled, s.err
}

func testTargets() []SkillTarget {
	return []SkillTarget{
		{Kind: SkillTargetPlugin, ID: testDefaultPluginID, Name: "Default", Slug: "default", IsDefault: true},
		{Kind: SkillTargetPlugin, ID: testMarketingPlugin, Name: "Marketing", Slug: "marketing", IsDefault: false},
		{Kind: SkillTargetAssistant, ID: testAssistantID, Name: "Support", Slug: "", IsDefault: false},
	}
}

func testSkillsService(t *testing.T, skills *recordingSkillsManagement) *SkillsService {
	t.Helper()
	return NewSkillsService(
		skills,
		stubSkillTargets{targets: testTargets()},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)
}

func testSkill() *types.Skill {
	summary := "Adds an MCP from the catalogue"
	latest := testSkillVersionID
	return &types.Skill{
		ID:              testSkillID,
		Name:            "add-mcp",
		DisplayName:     "Add MCP",
		Summary:         &summary,
		Tags:            []string{"catalog"},
		LatestVersionID: &latest,
		VersionCount:    2,
		HasValidVersion: true,
		UpdatedAt:       "2026-08-20T00:00:00Z",
	}
}

func testSkillVersion(content string) *types.SkillVersion {
	return &types.SkillVersion{
		ID:              testSkillVersionID,
		SkillID:         testSkillID,
		Content:         content,
		CanonicalSha256: "abc123",
		SpecValid:       true,
		CreatedAt:       "2026-08-20T00:00:00Z",
	}
}

func TestCreateSkillReportsTheSkillIsInertUntilDistributed(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{
		skill:         testSkill(),
		latestVersion: testSkillVersion("---\nname: add-mcp\n---\n"),
		recordResult: &genskills.RecordSkillResult{
			Skill:          testSkill(),
			Version:        testSkillVersion("---\nname: add-mcp\n---\n"),
			CreatedSkill:   true,
			CreatedVersion: true,
		},
	}
	service := testSkillsService(t, skills)

	result, err := service.CreateSkill(t.Context(), testPrincipal(), CreateSkillInput{
		ProjectSlug: testSkillProjectSlug,
		Content:     "---\nname: add-mcp\n---\n",
	})

	require.NoError(t, err)
	require.True(t, result.CreatedSkill)
	require.False(t, result.Distributed)
	require.Equal(t, "distribute_skill", result.NextAction)
	require.Contains(t, result.InertMessage, "no agent loads it yet")
	// The result names where the skill can be sent, so a caller does not have
	// to guess a target — or assume authoring already activated it.
	require.NotEmpty(t, result.DistributionTargets)
	require.Empty(t, result.Version.Content, "authoring echoes back no manifest content")
}

func TestCreateSkillRefusesContentOverTheManifestCeiling(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{}
	service := testSkillsService(t, skills)

	_, err := service.CreateSkill(t.Context(), testPrincipal(), CreateSkillInput{
		ProjectSlug: testSkillProjectSlug,
		Content:     strings.Repeat("a", maxSkillContentBytes+1),
	})

	require.ErrorIs(t, err, ErrSkillContentTooLarge)
	require.Nil(t, skills.created, "an oversized manifest never reaches the skills service")
}

func TestUpdateSkillMetadataLeavesUnspecifiedFieldsAndTagsUntouched(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill(), latestVersion: testSkillVersion("")}
	service := testSkillsService(t, skills)

	_, err := service.UpdateSkillMetadata(t.Context(), testPrincipal(), UpdateSkillMetadataInput{
		ProjectSlug:             testSkillProjectSlug,
		SkillID:                 testSkillID,
		DisplayName:             "Add MCP from Catalogue",
		ExpectedLatestVersionID: testSkillVersionID,
	})

	require.NoError(t, err)
	require.NotNil(t, skills.updated)
	require.Equal(t, "Add MCP from Catalogue", skills.updated.DisplayName)
	require.Equal(t, "add-mcp", skills.updated.Name, "an omitted name is carried through, not blanked")
	require.NotNil(t, skills.updated.Summary)
	require.Equal(t, []string{"catalog"}, skills.updated.Tags, "this surface does not author tags")
}

func TestUpdateSkillMetadataClearsTheSummaryOnlyWhenAsked(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill(), latestVersion: testSkillVersion("")}
	service := testSkillsService(t, skills)

	_, err := service.UpdateSkillMetadata(t.Context(), testPrincipal(), UpdateSkillMetadataInput{
		ProjectSlug:             testSkillProjectSlug,
		SkillID:                 testSkillID,
		ClearSummary:            true,
		ExpectedLatestVersionID: testSkillVersionID,
	})

	require.NoError(t, err)
	require.Nil(t, skills.updated.Summary)
}

func TestGetSkillWithholdsManifestContentUntilAskedFor(t *testing.T) {
	t.Parallel()

	content := "---\nname: add-mcp\n---\nInstructions"
	skills := &recordingSkillsManagement{skill: testSkill(), latestVersion: testSkillVersion(content)}
	service := testSkillsService(t, skills)

	withheld, err := service.GetSkill(t.Context(), testPrincipal(), GetSkillInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
	})
	require.NoError(t, err)
	require.NotNil(t, withheld.LatestVersion)
	require.Empty(t, withheld.LatestVersion.Content)

	included, err := service.GetSkill(t.Context(), testPrincipal(), GetSkillInput{
		ProjectSlug:    testSkillProjectSlug,
		SkillID:        testSkillID,
		IncludeContent: true,
	})
	require.NoError(t, err)
	require.Equal(t, content, included.LatestVersion.Content)
}

func TestGetSkillTruncatesContentAtTheReadCeiling(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill(), latestVersion: testSkillVersion(strings.Repeat("a", maxSkillContentBytes+512))}
	service := testSkillsService(t, skills)

	result, err := service.GetSkill(t.Context(), testPrincipal(), GetSkillInput{
		ProjectSlug:    testSkillProjectSlug,
		SkillID:        testSkillID,
		IncludeContent: true,
	})

	require.NoError(t, err)
	require.Len(t, result.LatestVersion.Content, maxSkillContentBytes)
	require.True(t, result.LatestVersion.ContentTruncated)
}

func TestSkillInsightReadsProjectPrivacySafeServiceResults(t *testing.T) {
	t.Parallel()

	note := "Prefer a clearer first step"
	versionID := testSkillVersionID
	reviewedAt := "2026-08-21T00:00:00Z"
	feedback := &genskills.SkillFeedback{ID: "feedback", Source: genskills.SkillFeedbackSource("assistant"), Outcome: genskills.SkillFeedbackOutcome("partially_helped"), Note: &note, SkillVersionID: &versionID, ReviewedAt: &reviewedAt, CreatedAt: "2026-08-20T00:00:00Z"}
	change := &types.SkillEditSuggestionChange{ID: "change", SuggestionID: "suggestion", ProposedDiff: "@@", Rationale: "clarify", AppliesCleanly: true, FeedbackCount: 1, FeedbackSessionCount: 1, CreatedAt: "2026-08-20T00:00:00Z"}
	suggestion := &types.SkillEditSuggestion{ID: "suggestion", SkillID: testSkillID, SkillName: "add-mcp", SkillDisplayName: "Add MCP", BaseVersionID: testSkillVersionID, Changes: []*types.SkillEditSuggestionChange{change}, ProposedContent: "content", AppliesCleanly: true, Rationale: "clarify", Status: "open", FeedbackCount: 1, FeedbackSessionCount: 1, ScoredSessionCount: 2, ApprovedByUserID: nil, ApprovedAt: nil, CreatedAt: "2026-08-20T00:00:00Z", UpdatedAt: "2026-08-20T00:00:00Z"}
	skills := &recordingSkillsManagement{
		listFeedbackOut:           &genskills.ListSkillFeedbackResult{Counts: &genskills.SkillFeedbackCounts{Total: 1, PartiallyHelped: 1}, Metrics: &genskills.SkillFeedbackMetrics{WindowStart: "start", WindowEnd: "end", FeedbackInWindow: 1}, Timeline: []*genskills.SkillFeedbackTimelinePoint{{BucketStart: "day", FeedbackCount: 1}}, Feedback: []*genskills.SkillFeedback{feedback}, NextCursor: nil},
		listSuggestionsOut:        &genskills.ListSkillSuggestionsResult{Suggestions: []*types.SkillEditSuggestion{suggestion}, TotalOpenCount: 1, NextCursor: nil},
		listSuggestionFeedbackOut: &genskills.ListSkillSuggestionFeedbackResult{Feedback: []*genskills.SkillFeedback{feedback}},
	}
	service := testSkillsService(t, skills)

	feedbackOutput, err := service.ListSkillFeedback(t.Context(), testPrincipal(), ListSkillFeedbackInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID})
	require.NoError(t, err)
	require.Equal(t, int64(1), feedbackOutput.Counts.Total)
	require.Equal(t, note, feedbackOutput.Feedback[0].Note)
	require.Equal(t, reviewedAt, feedbackOutput.Feedback[0].ReviewedAt)

	suggestionsOutput, err := service.ListSkillSuggestions(t.Context(), testPrincipal(), ListSkillSuggestionsInput{ProjectSlug: testSkillProjectSlug})
	require.NoError(t, err)
	require.Equal(t, int64(1), suggestionsOutput.TotalOpenCount)
	require.Equal(t, "change", suggestionsOutput.Suggestions[0].Changes[0].ID)
	require.Empty(t, suggestionsOutput.Suggestions[0].ProposedContent)

	suggestionsWithContent, err := service.ListSkillSuggestions(t.Context(), testPrincipal(), ListSkillSuggestionsInput{ProjectSlug: testSkillProjectSlug, IncludeProposedContent: true})
	require.NoError(t, err)
	require.Equal(t, "content", suggestionsWithContent.Suggestions[0].ProposedContent)

	evidenceOutput, err := service.ListSkillSuggestionFeedback(t.Context(), testPrincipal(), ListSkillSuggestionFeedbackInput{ProjectSlug: testSkillProjectSlug, ChangeID: "11111111-1111-4111-8111-111111111111"})
	require.NoError(t, err)
	require.Equal(t, "feedback", evidenceOutput.Feedback[0].ID)
}

func TestListSkillSuggestionsOmitsDiffsOnlyWhenAsked(t *testing.T) {
	t.Parallel()

	change := &types.SkillEditSuggestionChange{ID: "change", SuggestionID: "suggestion", ProposedDiff: "--- a/SKILL.md\n+++ b/SKILL.md\n", Rationale: "clarify", AppliesCleanly: true, FeedbackCount: 3, FeedbackSessionCount: 2, CreatedAt: "2026-08-20T00:00:00Z"}
	suggestion := &types.SkillEditSuggestion{ID: "suggestion", SkillID: testSkillID, SkillName: "add-mcp", SkillDisplayName: "Add MCP", BaseVersionID: testSkillVersionID, Changes: []*types.SkillEditSuggestionChange{change}, ProposedContent: "content", AppliesCleanly: true, Rationale: "clarify", Status: "open", FeedbackCount: 3, FeedbackSessionCount: 2, ScoredSessionCount: 4, ApprovedByUserID: nil, ApprovedAt: nil, CreatedAt: "2026-08-20T00:00:00Z", UpdatedAt: "2026-08-20T00:00:00Z"}
	service := testSkillsService(t, &recordingSkillsManagement{
		listSuggestionsOut: &genskills.ListSkillSuggestionsResult{Suggestions: []*types.SkillEditSuggestion{suggestion}, TotalOpenCount: 1, NextCursor: nil},
	})

	withDiffs, err := service.ListSkillSuggestions(t.Context(), testPrincipal(), ListSkillSuggestionsInput{ProjectSlug: testSkillProjectSlug})
	require.NoError(t, err)
	require.Equal(t, change.ProposedDiff, withDiffs.Suggestions[0].Changes[0].ProposedDiff, "diffs stay in the default response")

	triage, err := service.ListSkillSuggestions(t.Context(), testPrincipal(), ListSkillSuggestionsInput{ProjectSlug: testSkillProjectSlug, OmitDiffs: true})
	require.NoError(t, err)
	triaged := triage.Suggestions[0].Changes[0]
	require.Empty(t, triaged.ProposedDiff)
	require.Equal(t, "change", triaged.ID, "a triaged change can still be approved or dismissed by ID")
	require.Equal(t, "clarify", triaged.Rationale)
	require.True(t, triaged.AppliesCleanly)
	require.EqualValues(t, 3, triaged.FeedbackCount)
	require.EqualValues(t, 2, triaged.FeedbackSessionCount)
	encoded, err := json.Marshal(triage)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "proposed_diff")
}

func TestDistributeSkillResolvesAnExactTargetAndEchoesIt(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name   string
		input  DistributeSkillInput
		wantID string
		kind   SkillTargetKind
	}{
		{name: "plugin by slug", input: DistributeSkillInput{Plugin: "marketing"}, wantID: testMarketingPlugin, kind: SkillTargetPlugin},
		{name: "plugin by name, case-insensitively", input: DistributeSkillInput{Plugin: "marketing"}, wantID: testMarketingPlugin, kind: SkillTargetPlugin},
		{name: "default plugin named exactly", input: DistributeSkillInput{Plugin: "default"}, wantID: testDefaultPluginID, kind: SkillTargetPlugin},
		{name: "plugin by id", input: DistributeSkillInput{Plugin: testMarketingPlugin}, wantID: testMarketingPlugin, kind: SkillTargetPlugin},
		{name: "assistant by name", input: DistributeSkillInput{Assistant: "Support"}, wantID: testAssistantID, kind: SkillTargetAssistant},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			skills := &recordingSkillsManagement{
				skill: testSkill(),
				distribution: &types.SkillDistribution{
					ID:                "77777777-7777-4777-8777-777777777777",
					SkillID:           testSkillID,
					SkillName:         "add-mcp",
					ResolvedVersionID: testSkillVersionID,
					Channel:           string(test.kind),
				},
			}
			service := testSkillsService(t, skills)
			input := test.input
			input.ProjectSlug = testSkillProjectSlug
			input.SkillID = testSkillID

			result, err := service.DistributeSkill(t.Context(), testPrincipal(), input)

			require.NoError(t, err)
			require.Equal(t, test.wantID, result.Target.ID)
			require.Equal(t, test.kind, result.Target.Kind)
			if test.kind == SkillTargetPlugin {
				require.NotNil(t, skills.distributed.PluginID)
				require.Equal(t, test.wantID, *skills.distributed.PluginID)
				require.Nil(t, skills.distributed.AssistantID)
			} else {
				require.NotNil(t, skills.distributed.AssistantID)
				require.Equal(t, test.wantID, *skills.distributed.AssistantID)
				require.Nil(t, skills.distributed.PluginID)
			}
		})
	}
}

func TestDistributeSkillRefusesAnUnmatchedTargetRatherThanFallingBackToDefault(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := testSkillsService(t, skills)

	_, err := service.DistributeSkill(t.Context(), testPrincipal(), DistributeSkillInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
		Plugin:      "markting",
	})

	require.ErrorIs(t, err, ErrSkillTargetNotFound)
	require.Nil(t, skills.distributed, "a target that does not exist distributes nothing at all")
}

func TestDistributeSkillRefusesAnAmbiguousTarget(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := NewSkillsService(
		skills,
		stubSkillTargets{targets: []SkillTarget{
			{Kind: SkillTargetPlugin, ID: testDefaultPluginID, Name: "Marketing", Slug: "marketing-one", IsDefault: false},
			{Kind: SkillTargetPlugin, ID: testMarketingPlugin, Name: "marketing", Slug: "marketing-two", IsDefault: false},
		}},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	_, err := service.DistributeSkill(t.Context(), testPrincipal(), DistributeSkillInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
		Plugin:      "Marketing",
	})

	require.ErrorIs(t, err, ErrSkillTargetAmbiguous)
	require.Nil(t, skills.distributed)
}

func TestDistributeSkillRequiresExactlyOneTargetKind(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := testSkillsService(t, skills)

	for _, input := range []DistributeSkillInput{
		{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID},
		{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "default", Assistant: "Support"},
	} {
		_, err := service.DistributeSkill(t.Context(), testPrincipal(), input)
		require.ErrorIs(t, err, ErrRegistrationInvalid)
	}
	require.Nil(t, skills.distributed)
}

func TestSkillCallsRefuseWhenTheCapabilityIsOff(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := NewSkillsService(
		skills,
		stubSkillTargets{targets: testTargets()},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: false},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	_, err := service.ListSkills(t.Context(), testPrincipal(), ListSkillsInput{ProjectSlug: testSkillProjectSlug})

	require.ErrorIs(t, err, ErrSkillsUnavailable)
}

func TestSkillCallsAreMeteredBeforeTheyResolveAProject(t *testing.T) {
	t.Parallel()

	projects := &countingSkillProjects{}
	service := NewSkillsService(
		&recordingSkillsManagement{skill: testSkill()},
		stubSkillTargets{targets: testTargets()},
		projects,
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: false}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	_, err := service.CreateSkill(t.Context(), testPrincipal(), CreateSkillInput{ProjectSlug: testSkillProjectSlug, Content: "---\nname: a\n---\n"})

	require.ErrorIs(t, err, ErrOperationRateLimited)
	require.Zero(t, projects.calls)
}

type countingSkillProjects struct{ calls int }

func (s *countingSkillProjects) ResolveProject(_ context.Context, _, projectSlug string) (ResolvedProject, error) {
	s.calls++
	return ResolvedProject{ID: uuid.Nil, Name: "Acme", Slug: projectSlug}, nil
}

func TestSkillCallsActUnderTheCallingUserRatherThanTheSurface(t *testing.T) {
	t.Parallel()

	skills := &authContextCapturingSkills{}
	service := NewSkillsService(
		skills,
		stubSkillTargets{targets: testTargets()},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	principal := testPrincipal()
	_, err := service.ListSkills(t.Context(), principal, ListSkillsInput{ProjectSlug: testSkillProjectSlug})

	require.NoError(t, err)
	require.NotNil(t, skills.captured)
	require.Equal(t, principal.UserID, skills.captured.UserID)
	require.Equal(t, principal.OrganizationID, skills.captured.ActiveOrganizationID)
	require.NotNil(t, skills.captured.ProjectID)
}

type authContextCapturingSkills struct {
	recordingSkillsManagement
	captured *contextvalues.AuthContext
}

func (s *authContextCapturingSkills) List(ctx context.Context, _ *genskills.ListPayload) (*genskills.ListSkillsResult, error) {
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	s.captured = authCtx
	return &genskills.ListSkillsResult{Skills: nil, TotalCount: 0, NextCursor: nil}, nil
}

func TestSkillsToolResultMapsRefusalsToStructuredCodes(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		err  error
		code string
	}{
		{name: "capability off", err: ErrSkillsUnavailable, code: unavailableCode},
		{name: "unmatched target", err: ErrSkillTargetNotFound, code: "not_found"},
		{name: "ambiguous target", err: ErrSkillTargetAmbiguous, code: "ambiguous_target"},
		{name: "oversized manifest", err: ErrSkillContentTooLarge, code: "invalid_request"},
		{name: "rate limited", err: ErrOperationRateLimited, code: "rate_limited"},
		{name: "stale version token", err: oops.E(oops.CodeConflict, nil, "the skill has a newer version than the expected one"), code: "conflict"},
		{name: "invalid manifest", err: oops.E(oops.CodeBadRequest, nil, "skill manifest frontmatter is too deeply nested"), code: "invalid_request"},
		{name: "missing skill", err: oops.E(oops.CodeNotFound, nil, "skill not found"), code: "not_found"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			result, ok := skillsToolResult(test.err)

			require.True(t, ok)
			require.True(t, result.IsError)
			text, ok := result.Content[0].(*mcp.TextContent)
			require.True(t, ok)
			var body skillsRefusalResult
			require.NoError(t, json.Unmarshal([]byte(text.Text), &body))
			require.Equal(t, test.code, body.Code)
			require.NotEmpty(t, body.Message)
		})
	}
}

func TestSkillsToolResultLeavesUnexpectedFailuresAsErrors(t *testing.T) {
	t.Parallel()

	_, ok := skillsToolResult(oops.E(oops.CodeUnexpected, nil, "load skill state"))

	require.False(t, ok, "an internal failure is a transport error, not a refusal the model should act on")
}

// The kill switch must change what a skills tool answers, not whether it
// exists: a tool that vanishes with the rollout looks to a client exactly like
// one that was never built.
func TestSkillsToolsAreDeclaredWithAndWithoutTheirDependencies(t *testing.T) {
	t.Parallel()

	wanted := []string{"list_skills", "get_skill", "list_skill_versions", "create_skill", "propose_skill_change", "update_skill_metadata", "distribute_skill", "list_skill_distributions", "undistribute_skill", "link_skill_to_mcp", "unlink_skill_from_mcp", "list_skill_insights", "compare_skill_versions"}

	for _, test := range []struct {
		name  string
		build func() *SkillsService
	}{
		{name: "composed", build: func() *SkillsService { return testSkillsService(t, &recordingSkillsManagement{skill: testSkill()}) }},
		{name: "absent", build: func() *SkillsService { return nil }},
		{name: "incomplete", build: func() *SkillsService {
			return NewSkillsService(nil, nil, nil, nil, nil, OperationBudget{Connection: nil, Organization: nil})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, registrar := newServer(nil, nil, nil, "", nil, nil, nil, test.build(), nil, nil, nil, nil, CatalogDescriptor{})

			registered := make(map[string]Descriptor, len(wanted))
			for _, descriptor := range registrar.Descriptors() {
				registered[descriptor.Name] = descriptor
			}
			for _, name := range wanted {
				descriptor, ok := registered[name]
				require.True(t, ok, "tool %q is not registered", name)
				require.Equal(t, bothAudiences, descriptor.Meta.Audiences, "skills tools serve the assistant as well; the adapter supplies the project it acts in")
				require.Equal(t, ProjectScopeExplicit, descriptor.Meta.ProjectScope)
			}
		})
	}
}

// Truncation cuts bytes, so a manifest whose 64 KiB boundary lands mid-rune
// would otherwise end in mojibake.
func TestGetSkillTruncatesContentOnARuneBoundary(t *testing.T) {
	t.Parallel()

	// One multi-byte rune straddling the ceiling.
	content := strings.Repeat("a", maxSkillContentBytes-1) + "€" + strings.Repeat("b", 16)
	skills := &recordingSkillsManagement{skill: testSkill(), latestVersion: testSkillVersion(content)}
	service := testSkillsService(t, skills)

	result, err := service.GetSkill(t.Context(), testPrincipal(), GetSkillInput{
		ProjectSlug:    testSkillProjectSlug,
		SkillID:        testSkillID,
		IncludeContent: true,
	})

	require.NoError(t, err)
	require.True(t, result.LatestVersion.ContentTruncated)
	require.True(t, utf8.ValidString(result.LatestVersion.Content))
}

// A skill carried only by a plugin is distributed. Reporting otherwise would
// contradict the distribute_skill call that put it there.
func TestGetSkillReportsAPluginOnlyDistributionAsDistributed(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{
		skill:               testSkill(),
		latestVersion:       testSkillVersion(""),
		assistantCount:      0,
		pluginDistributions: []*types.PluginSkillDistribution{{SkillID: testSkillID}},
	}
	service := testSkillsService(t, skills)

	result, err := service.GetSkill(t.Context(), testPrincipal(), GetSkillInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
	})

	require.NoError(t, err)
	require.True(t, result.Distributed)
}

// The registry read has to ask for an ordering the skills service actually
// declares, or it silently falls back to name order.
func TestListSkillsRequestsAnOrderingTheServiceSupports(t *testing.T) {
	t.Parallel()

	skills := &sortCapturingSkills{}
	service := NewSkillsService(
		skills,
		stubSkillTargets{targets: testTargets()},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	_, err := service.ListSkills(t.Context(), testPrincipal(), ListSkillsInput{ProjectSlug: testSkillProjectSlug})

	require.NoError(t, err)
	require.Contains(t, []string{"name", "updated"}, skills.sort, "sort must be one of the values the skills design declares")
	require.Equal(t, "updated", skills.sort)
}

type sortCapturingSkills struct {
	recordingSkillsManagement
	sort string
}

func (s *sortCapturingSkills) List(_ context.Context, payload *genskills.ListPayload) (*genskills.ListSkillsResult, error) {
	s.sort = payload.Sort
	return &genskills.ListSkillsResult{Skills: nil, TotalCount: 0, NextCursor: nil}, nil
}

// Resolution reads every candidate. Capping the combined list would let a
// project's plugins hide its assistants, turning an existing target into
// not_found — the one refusal that must mean "you named something absent".
func TestDistributeSkillResolvesAnAssistantBehindManyPlugins(t *testing.T) {
	t.Parallel()

	targets := make([]SkillTarget, 0, maxSkillTargetCandidates+2)
	for i := range maxSkillTargetCandidates + 1 {
		targets = append(targets, SkillTarget{Kind: SkillTargetPlugin, ID: uuid.NewString(), Name: fmt.Sprintf("plugin-%d", i), Slug: fmt.Sprintf("plugin-%d", i)})
	}
	targets = append(targets, SkillTarget{Kind: SkillTargetAssistant, ID: testAssistantID, Name: "Support"})

	skills := &recordingSkillsManagement{
		skill:        testSkill(),
		distribution: &types.SkillDistribution{ID: "d", SkillID: testSkillID, SkillName: "add-mcp", ResolvedVersionID: testSkillVersionID, Channel: "assistant"},
	}
	service := NewSkillsService(
		skills,
		stubSkillTargets{targets: targets},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	result, err := service.DistributeSkill(t.Context(), testPrincipal(), DistributeSkillInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
		Assistant:   "Support",
	})

	require.NoError(t, err)
	require.Equal(t, testAssistantID, result.Target.ID)
}

// The advice list is capped, but a caller that can only see plugins would read
// "there is nowhere else to send this" when an assistant target exists.
func TestAuthoringAdviceKeepsBothTargetKindsWithinTheCap(t *testing.T) {
	t.Parallel()

	targets := make([]SkillTarget, 0, maxSkillTargetCandidates+2)
	for i := range maxSkillTargetCandidates + 1 {
		targets = append(targets, SkillTarget{Kind: SkillTargetPlugin, ID: uuid.NewString(), Name: fmt.Sprintf("plugin-%d", i)})
	}
	targets = append(targets, SkillTarget{Kind: SkillTargetAssistant, ID: testAssistantID, Name: "Support"})

	kept := adviceTargets(targets, maxSkillTargetCandidates)

	require.Len(t, kept, maxSkillTargetCandidates)
	require.Contains(t, skillTargetKinds(kept), SkillTargetAssistant)
	require.Contains(t, skillTargetKinds(kept), SkillTargetPlugin)
}

func skillTargetKinds(targets []SkillTarget) []SkillTargetKind {
	kinds := make([]SkillTargetKind, 0, len(targets))
	for _, target := range targets {
		kinds = append(kinds, target.Kind)
	}
	return kinds
}

// The advice cap is a cap for any limit, not only the one the caller happens
// to pass today.
func TestAuthoringAdviceNeverExceedsTheCap(t *testing.T) {
	t.Parallel()

	targets := []SkillTarget{
		{Kind: SkillTargetPlugin, ID: testDefaultPluginID, Name: "Default"},
		{Kind: SkillTargetAssistant, ID: testAssistantID, Name: "Support"},
	}

	for _, limit := range []int{1, 2, 3} {
		require.LessOrEqual(t, len(adviceTargets(targets, limit)), limit)
	}
}

func TestListSkillDistributionsResolvesThePluginFilterAndReportsVersionTracking(t *testing.T) {
	t.Parallel()

	pinned := testSkillVersionID
	lastLoaded := "2026-08-22T09:30:00Z"
	skills := &recordingSkillsManagement{
		skill: testSkill(),
		pluginDistributions: []*types.PluginSkillDistribution{
			{ID: "d1", SkillID: testSkillID, SkillName: "add-mcp", SkillDisplayName: "Add MCP", PluginID: testMarketingPlugin, PluginName: "Marketing", PinnedVersionID: nil, ResolvedVersionID: new(testSkillVersionID), Channel: "plugin", CreatedAt: "2026-08-20T00:00:00Z", UpdatedAt: "2026-08-21T00:00:00Z", LastLoadedOverMcpAt: &lastLoaded},
			{ID: "d2", SkillID: testSkillID, SkillName: "add-mcp", SkillDisplayName: "Add MCP", PluginID: testDefaultPluginID, PluginName: "Default", PinnedVersionID: &pinned, ResolvedVersionID: new(testSkillVersionID), Channel: "plugin", CreatedAt: "2026-08-20T00:00:00Z", UpdatedAt: "2026-08-20T00:00:00Z", LastLoadedOverMcpAt: &lastLoaded},
		},
	}
	service := testSkillsService(t, skills)

	result, err := service.ListSkillDistributions(t.Context(), testPrincipal(), ListSkillDistributionsInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
		Plugin:      "Marketing",
	})

	require.NoError(t, err)
	require.Equal(t, testSkillProjectSlug, result.ProjectSlug)
	require.NotNil(t, skills.listedDistributions.SkillID)
	require.Equal(t, testSkillID, *skills.listedDistributions.SkillID)
	require.NotNil(t, skills.listedDistributions.PluginID, "a plugin named by display name is resolved to its id before the read")
	require.Equal(t, testMarketingPlugin, *skills.listedDistributions.PluginID)
	require.Equal(t, 20, skills.listedDistributions.Limit, "the default page size is the skills service's own default")
	require.Len(t, result.Distributions, 2)

	following := result.Distributions[0]
	require.Equal(t, SkillTarget{Kind: SkillTargetPlugin, ID: testMarketingPlugin, Name: "Marketing"}, following.Target)
	require.True(t, following.FollowsLatest)
	require.Empty(t, following.PinnedVersionID)
	require.Equal(t, testSkillVersionID, following.ResolvedVersionID)
	require.NotNil(t, following.LastLoadedOverMcpAt)
	require.Equal(t, lastLoaded, *following.LastLoadedOverMcpAt, "the last load over MCP is passed through as the management API reports it")

	held := result.Distributions[1]
	require.False(t, held.FollowsLatest)
	require.Equal(t, testSkillVersionID, held.PinnedVersionID)
	require.Equal(t, "Default", held.Target.Name)
	require.NotNil(t, held.LastLoadedOverMcpAt)
	require.Equal(t, lastLoaded, *held.LastLoadedOverMcpAt, "loads are per skill, so every distribution of the skill reports the same time")
}

func TestListSkillDistributionsReadsTheWholeProjectWhenNothingIsNamed(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := testSkillsService(t, skills)

	result, err := service.ListSkillDistributions(t.Context(), testPrincipal(), ListSkillDistributionsInput{ProjectSlug: testSkillProjectSlug, Limit: 500})

	require.NoError(t, err)
	require.Empty(t, result.Distributions)
	require.Empty(t, result.NextCursor)
	require.Nil(t, skills.listedDistributions.SkillID)
	require.Nil(t, skills.listedDistributions.PluginID)
	require.Equal(t, 50, skills.listedDistributions.Limit, "the page size is capped at what the skills service accepts")
}

func TestListSkillDistributionsRefusesAPluginFilterItCannotResolveExactly(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := testSkillsService(t, skills)

	_, err := service.ListSkillDistributions(t.Context(), testPrincipal(), ListSkillDistributionsInput{ProjectSlug: testSkillProjectSlug, Plugin: "markting"})
	require.ErrorIs(t, err, ErrSkillTargetNotFound)

	_, err = service.ListSkillDistributions(t.Context(), testPrincipal(), ListSkillDistributionsInput{ProjectSlug: testSkillProjectSlug, SkillID: "not-a-uuid"})
	require.ErrorIs(t, err, ErrRegistrationInvalid)

	require.Nil(t, skills.listedDistributions, "a filter that is refused reads nothing")
}

func TestUndistributeSkillResolvesAnExactTargetAndEchoesIt(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name   string
		input  UndistributeSkillInput
		wantID string
		kind   SkillTargetKind
	}{
		{name: "plugin by slug", input: UndistributeSkillInput{Plugin: "marketing"}, wantID: testMarketingPlugin, kind: SkillTargetPlugin},
		{name: "plugin by id", input: UndistributeSkillInput{Plugin: testMarketingPlugin}, wantID: testMarketingPlugin, kind: SkillTargetPlugin},
		{name: "assistant by name", input: UndistributeSkillInput{Assistant: "support"}, wantID: testAssistantID, kind: SkillTargetAssistant},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			skills := &recordingSkillsManagement{skill: testSkill()}
			service := testSkillsService(t, skills)
			input := test.input
			input.ProjectSlug = testSkillProjectSlug
			input.SkillID = testSkillID
			input.IdempotencyKey = "revoke-1"

			result, err := service.UndistributeSkill(t.Context(), testPrincipal(), input)

			require.NoError(t, err)
			require.Equal(t, testSkillProjectSlug, result.ProjectSlug)
			require.Equal(t, testSkillID, result.SkillID)
			require.Equal(t, "add-mcp", result.SkillName)
			require.Equal(t, test.wantID, result.Target.ID)
			require.Equal(t, test.kind, result.Target.Kind)
			require.Contains(t, result.Message, "no longer part of the "+string(test.kind))
			require.Len(t, skills.undistributed, 1)
			require.Equal(t, testSkillID, skills.undistributed[0].ID)
			if test.kind == SkillTargetPlugin {
				require.NotNil(t, skills.undistributed[0].PluginID)
				require.Equal(t, test.wantID, *skills.undistributed[0].PluginID)
				require.Nil(t, skills.undistributed[0].AssistantID)
			} else {
				require.NotNil(t, skills.undistributed[0].AssistantID)
				require.Equal(t, test.wantID, *skills.undistributed[0].AssistantID)
				require.Nil(t, skills.undistributed[0].PluginID)
			}
		})
	}
}

func TestUndistributeSkillRequiresExactlyOneTargetAndAnIdempotencyKey(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := testSkillsService(t, skills)

	for _, input := range []UndistributeSkillInput{
		{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, IdempotencyKey: "k"},
		{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "default", Assistant: "Support", IdempotencyKey: "k"},
		{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "default"},
		{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "default", IdempotencyKey: strings.Repeat("k", maxSkillIdempotencyKeyLength+1)},
		{ProjectSlug: testSkillProjectSlug, SkillID: "not-a-uuid", Plugin: "default", IdempotencyKey: "k"},
	} {
		_, err := service.UndistributeSkill(t.Context(), testPrincipal(), input)
		require.ErrorIs(t, err, ErrRegistrationInvalid)
	}
	require.Empty(t, skills.undistributed, "invalid input revokes nothing")
}

func TestUndistributeSkillRefusesAnUnmatchedOrAmbiguousTargetRatherThanGuessing(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := NewSkillsService(
		skills,
		stubSkillTargets{targets: []SkillTarget{
			{Kind: SkillTargetPlugin, ID: testDefaultPluginID, Name: "Marketing", Slug: "marketing-one", IsDefault: true},
			{Kind: SkillTargetPlugin, ID: testMarketingPlugin, Name: "marketing", Slug: "marketing-two", IsDefault: false},
		}},
		stubSkillProjects{},
		passthroughGrants{},
		stubSkillsGate{enabled: true},
		OperationBudget{
			Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
		},
	)

	_, err := service.UndistributeSkill(t.Context(), testPrincipal(), UndistributeSkillInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "Marketing", IdempotencyKey: "k"})
	require.ErrorIs(t, err, ErrSkillTargetAmbiguous)

	_, err = service.UndistributeSkill(t.Context(), testPrincipal(), UndistributeSkillInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "sales", IdempotencyKey: "k"})
	require.ErrorIs(t, err, ErrSkillTargetNotFound)

	require.Empty(t, skills.undistributed, "a target that cannot be named exactly revokes nothing, least of all from the default plugin")
}

func TestUndistributeSkillRefusesAMissingSkillBeforeRevoking(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill(), err: oops.E(oops.CodeNotFound, nil, "skill not found")}
	service := testSkillsService(t, skills)

	_, err := service.UndistributeSkill(t.Context(), testPrincipal(), UndistributeSkillInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "marketing", IdempotencyKey: "k"})

	code, _, ok := skillsRefusalCode(err)
	require.True(t, ok)
	require.Equal(t, "not_found", code)
	require.Empty(t, skills.undistributed)
}

// Revocation converges: the first call ends the distribution, the second finds
// it already gone and revokes nothing, and both report the same end state, so
// a retry with the same key is harmless.
func TestUndistributeSkillIsANoOpOnRepeat(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	service := testSkillsService(t, skills)
	input := UndistributeSkillInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: "marketing", IdempotencyKey: "revoke-once"}

	first, err := service.UndistributeSkill(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	second, err := service.UndistributeSkill(t.Context(), testPrincipal(), input)
	require.NoError(t, err)

	require.Equal(t, first, second)
	require.Len(t, skills.undistributed, 2)
	require.Equal(t, skills.undistributed[0], skills.undistributed[1])
	require.Equal(t, []bool{true, false}, skills.revokedNow, "only the first call finds a distribution to end; the repeat is the already-gone path")
}

// A caller without skill access must get the same refusal whether or not the
// plugin it named exists: authorization runs before any target is resolved,
// so the refusal cannot be used to probe plugin names.
func TestUngrantedCallerCannotProbePluginNamesThroughSkillDistributionTools(t *testing.T) {
	t.Parallel()

	for _, plugin := range []string{"marketing", "sales"} {
		listTargets := &countingSkillTargets{targets: testTargets()}
		listing := NewSkillsService(
			&recordingSkillsManagement{skill: testSkill()},
			listTargets,
			stubSkillProjects{},
			denyingGrants{},
			stubSkillsGate{enabled: true},
			OperationBudget{
				Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
				Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			},
		)
		_, err := listing.ListSkillDistributions(t.Context(), testPrincipal(), ListSkillDistributionsInput{ProjectSlug: testSkillProjectSlug, Plugin: plugin})
		code, _, ok := skillsRefusalCode(err)
		require.True(t, ok, plugin)
		require.Equal(t, "forbidden", code, plugin)
		require.Zero(t, listTargets.calls, "no plugin is looked up for a caller the read policy refuses")

		revokeTargets := &countingSkillTargets{targets: testTargets()}
		denied := &recordingSkillsManagement{skill: testSkill(), err: oops.C(oops.CodeForbidden)}
		revoking := NewSkillsService(
			denied,
			revokeTargets,
			stubSkillProjects{},
			passthroughGrants{},
			stubSkillsGate{enabled: true},
			OperationBudget{
				Connection:   &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
				Organization: &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}},
			},
		)
		_, err = revoking.UndistributeSkill(t.Context(), testPrincipal(), UndistributeSkillInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, Plugin: plugin, IdempotencyKey: "k"})
		code, _, ok = skillsRefusalCode(err)
		require.True(t, ok, plugin)
		require.Equal(t, "forbidden", code, plugin)
		require.Zero(t, revokeTargets.calls, "the skill read refuses before any target is looked up")
		require.Empty(t, denied.undistributed)
	}
}

// The revocation is gated on explicit confirmation at the tool boundary, before
// the principal is even read: an unconfirmed call must never reach the service.
func TestUndistributeSkillToolRefusesWithoutConfirmation(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill()}
	_, registrar := newServer(nil, nil, nil, "", nil, nil, nil, testSkillsService(t, skills), nil, nil, nil, nil, CatalogDescriptor{})
	var descriptor Descriptor
	for _, candidate := range registrar.Descriptors() {
		if candidate.Name == "undistribute_skill" {
			descriptor = candidate
		}
	}
	require.Equal(t, "undistribute_skill", descriptor.Name)
	require.Equal(t, ExternalAuthorizationOrgAdmin, descriptor.Meta.Authorization)
	require.NotNil(t, descriptor.Annotations)
	require.False(t, descriptor.Annotations.ReadOnlyHint, "a revocation is not a read-only tool")
	require.True(t, *descriptor.Annotations.DestructiveHint)

	_, err := descriptor.Invoke(t.Context(), json.RawMessage(fmt.Sprintf(`{"project_slug":%q,"skill_id":%q,"plugin":"marketing","confirmed":false,"idempotency_key":"k"}`, testSkillProjectSlug, testSkillID)))

	var refusal *ToolRefusalError
	require.ErrorAs(t, err, &refusal)
	var body skillsRefusalResult
	require.NoError(t, json.Unmarshal([]byte(refusal.Payload), &body))
	require.Equal(t, "confirmation_required", body.Code)
	require.Contains(t, body.Message, "confirmed: true")
	require.Empty(t, skills.undistributed)
}

func TestListSkillDistributionsToolIsAReadForMembers(t *testing.T) {
	t.Parallel()

	_, registrar := newServer(nil, nil, nil, "", nil, nil, nil, testSkillsService(t, &recordingSkillsManagement{skill: testSkill()}), nil, nil, nil, nil, CatalogDescriptor{})
	for _, descriptor := range registrar.Descriptors() {
		if descriptor.Name != "list_skill_distributions" {
			continue
		}
		require.Equal(t, ExternalAuthorizationMember, descriptor.Meta.Authorization)
		require.Equal(t, discoverySkillRead, descriptor.Meta.DiscoveryScopes)
		require.NotNil(t, descriptor.Annotations)
		require.True(t, descriptor.Annotations.ReadOnlyHint)
		return
	}
	require.Fail(t, "list_skill_distributions is not registered")
}

func TestSkillVersionSummaryReportsTheDigestAgentsSeeOnlyForServableVersions(t *testing.T) {
	t.Parallel()

	raw := strings.Repeat("AB", 32)
	valid := buildSkillVersionSummary(&types.SkillVersion{ID: testSkillVersionID, SpecValid: true, RawSha256: raw}, false)
	require.Equal(t, "sha256:"+strings.ToLower(raw), valid.ServedDigest)

	invalid := buildSkillVersionSummary(&types.SkillVersion{ID: testSkillVersionID, SpecValid: false, RawSha256: raw}, false)
	require.Empty(t, invalid.ServedDigest)

	encoded, err := json.Marshal(invalid)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "served_digest")
}

func TestCreateSkillForwardsTextAndBase64Files(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{
		skill:         testSkill(),
		latestVersion: testSkillVersion("---\nname: add-mcp\n---\n"),
		recordResult: &genskills.RecordSkillResult{
			Skill:          testSkill(),
			Version:        testSkillVersion("---\nname: add-mcp\n---\n"),
			CreatedSkill:   true,
			CreatedVersion: true,
		},
	}
	skills.recordResult.Version.Files = []*types.SkillFile{{Path: "references/a.md", Sha256: "def456", SizeBytes: 5, ContentType: "text/markdown; charset=utf-8"}}
	service := testSkillsService(t, skills)

	result, err := service.CreateSkill(t.Context(), testPrincipal(), CreateSkillInput{
		ProjectSlug: testSkillProjectSlug,
		Content:     "---\nname: add-mcp\n---\n",
		Files: []SkillFileToolInput{
			{Path: "references/a.md", Content: "hello", ContentBase64: "", ContentType: ""},
			{Path: "assets/logo.png", Content: "", ContentBase64: base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G'}), ContentType: "image/png"},
		},
	})

	require.NoError(t, err)
	require.NotNil(t, skills.created)
	require.Len(t, skills.created.Files, 2)
	require.Equal(t, []byte("hello"), skills.created.Files[0].Content)
	require.Nil(t, skills.created.Files[0].ContentType)
	require.Equal(t, []byte{0x89, 'P', 'N', 'G'}, skills.created.Files[1].Content)
	require.Equal(t, "image/png", *skills.created.Files[1].ContentType)
	require.Equal(t, []SkillFileSummary{{Path: "references/a.md", SHA256: "def456", SizeBytes: 5, ContentType: "text/markdown; charset=utf-8"}}, result.Version.Files)
}

func TestCreateSkillRefusesAmbiguousOrInvalidFileContent(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{}
	service := testSkillsService(t, skills)

	_, err := service.CreateSkill(t.Context(), testPrincipal(), CreateSkillInput{
		ProjectSlug: testSkillProjectSlug,
		Content:     "---\nname: add-mcp\n---\n",
		Files:       []SkillFileToolInput{{Path: "a.md", Content: "x", ContentBase64: "eA==", ContentType: ""}},
	})
	require.ErrorIs(t, err, ErrSkillFileContentAmbiguous)

	_, err = service.CreateSkill(t.Context(), testPrincipal(), CreateSkillInput{
		ProjectSlug: testSkillProjectSlug,
		Content:     "---\nname: add-mcp\n---\n",
		Files:       []SkillFileToolInput{{Path: "a.bin", Content: "", ContentBase64: "not base64!", ContentType: ""}},
	})
	require.ErrorIs(t, err, ErrSkillFileContentInvalid)
	require.Nil(t, skills.created, "a malformed file never reaches the skills service")
}

func TestApproveSkillSuggestionKeepsOmittedFilesDistinctFromEmpty(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{
		skill: approvedSkill(),
		approveOut: &genskills.ApproveSkillSuggestionResult{
			Suggestion: testSuggestion("approved", testChangeIDFirst),
			Outcome:    string(SkillSuggestionApplied),
			Version:    newVersion(),
		},
	}
	service := testSkillsService(t, skills)
	input := ApproveSkillSuggestionInput{
		ProjectSlug:  testSkillProjectSlug,
		SuggestionID: testSuggestionID,
		ChangeIDs:    []string{testChangeIDFirst},
		Content:      "",
		Files:        nil,
	}

	_, err := service.ApproveSkillSuggestion(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	require.Nil(t, skills.approved.Files, "omitted files keep the suggestion's base version files")

	input.Files = []SkillFileToolInput{}
	_, err = service.ApproveSkillSuggestion(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	require.NotNil(t, skills.approved.Files, "an empty list removes every supporting file")
	require.Empty(t, skills.approved.Files)

	input.Files = []SkillFileToolInput{{Path: "assets/logo.png", Content: "", ContentBase64: base64.StdEncoding.EncodeToString([]byte{0x89, 'P'}), ContentType: ""}}
	_, err = service.ApproveSkillSuggestion(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	require.Len(t, skills.approved.Files, 1)
	require.Equal(t, []byte{0x89, 'P'}, skills.approved.Files[0].Content)
}

func TestApproveSkillSuggestionRefusesAmbiguousOrInvalidFileContent(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name string
		file SkillFileToolInput
		want error
	}{
		{name: "both", file: SkillFileToolInput{Path: "a.md", Content: "x", ContentBase64: "eA==", ContentType: ""}, want: ErrSkillFileContentAmbiguous},
		{name: "invalid base64", file: SkillFileToolInput{Path: "a.bin", Content: "", ContentBase64: "not base64!", ContentType: ""}, want: ErrSkillFileContentInvalid},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			skills := &recordingSkillsManagement{skill: approvedSkill()}
			service := testSkillsService(t, skills)
			_, err := service.ApproveSkillSuggestion(t.Context(), testPrincipal(), ApproveSkillSuggestionInput{
				ProjectSlug:  testSkillProjectSlug,
				SuggestionID: testSuggestionID,
				ChangeIDs:    []string{testChangeIDFirst},
				Content:      "",
				Files:        []SkillFileToolInput{test.file},
			})
			require.ErrorIs(t, err, test.want)
			require.Nil(t, skills.approved, "a malformed file never reaches the skills service")
		})
	}
}

func TestApproveSkillSuggestionToolForwardsFilesFromItsSchema(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{
		skill: approvedSkill(),
		approveOut: &genskills.ApproveSkillSuggestionResult{
			Suggestion: testSuggestion("approved", testChangeIDFirst),
			Outcome:    string(SkillSuggestionApplied),
			Version:    newVersion(),
		},
	}
	_, registrar := newServer(nil, nil, nil, "", nil, nil, nil, testSkillsService(t, skills), nil, nil, nil, nil, CatalogDescriptor{})
	var descriptor Descriptor
	for _, candidate := range registrar.Descriptors() {
		if candidate.Name == "approve_skill_suggestion" {
			descriptor = candidate
		}
	}
	require.Equal(t, "approve_skill_suggestion", descriptor.Name)

	ctx := contextWithPrincipal(t.Context(), testPrincipal())
	_, err := descriptor.Invoke(ctx, json.RawMessage(fmt.Sprintf(`{"project_slug":%q,"suggestion_id":%q,"change_ids":[%q],"files":[{"path":"references/a.md","content":"hello"}],"confirmed":true}`, testSkillProjectSlug, testSuggestionID, testChangeIDFirst)))
	require.NoError(t, err)
	require.NotNil(t, skills.approved)
	require.Len(t, skills.approved.Files, 1)
	require.Equal(t, "references/a.md", skills.approved.Files[0].Path)
	require.Equal(t, []byte("hello"), skills.approved.Files[0].Content)

	_, err = descriptor.Invoke(ctx, json.RawMessage(fmt.Sprintf(`{"project_slug":%q,"suggestion_id":%q,"change_ids":[%q],"files":[{"path":"a.md","content":"x","content_base64":"eA=="}],"confirmed":true}`, testSkillProjectSlug, testSuggestionID, testChangeIDFirst)))
	var refusal *ToolRefusalError
	require.ErrorAs(t, err, &refusal)
	var body skillsRefusalResult
	require.NoError(t, json.Unmarshal([]byte(refusal.Payload), &body))
	require.Equal(t, "invalid_request", body.Code)
}

func TestApproveSkillSuggestionToolPinsTheReviewedBaseVersion(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{
		skill: approvedSkill(),
		approveOut: &genskills.ApproveSkillSuggestionResult{
			Suggestion: testSuggestion("approved", testChangeIDFirst),
			Outcome:    string(SkillSuggestionApplied),
			Version:    newVersion(),
		},
	}
	_, registrar := newServer(nil, nil, nil, "", nil, nil, nil, testSkillsService(t, skills), nil, nil, nil, nil, CatalogDescriptor{})
	var descriptor Descriptor
	for _, candidate := range registrar.Descriptors() {
		if candidate.Name == "approve_skill_suggestion" {
			descriptor = candidate
		}
	}
	require.Equal(t, "approve_skill_suggestion", descriptor.Name)
	ctx := contextWithPrincipal(t.Context(), testPrincipal())

	base := uuid.NewString()
	_, err := descriptor.Invoke(ctx, json.RawMessage(fmt.Sprintf(`{"project_slug":%q,"suggestion_id":%q,"change_ids":[%q],"expected_base_version_id":%q,"confirmed":true}`, testSkillProjectSlug, testSuggestionID, testChangeIDFirst, base)))
	require.NoError(t, err)
	require.NotNil(t, skills.approved)
	require.NotNil(t, skills.approved.ExpectedBaseVersionID, "the reviewed base reaches the skills service")
	require.Equal(t, base, *skills.approved.ExpectedBaseVersionID)

	skills.approved = nil
	_, err = descriptor.Invoke(ctx, json.RawMessage(fmt.Sprintf(`{"project_slug":%q,"suggestion_id":%q,"change_ids":[%q],"confirmed":true}`, testSkillProjectSlug, testSuggestionID, testChangeIDFirst)))
	require.NoError(t, err)
	require.NotNil(t, skills.approved)
	require.Nil(t, skills.approved.ExpectedBaseVersionID, "an omitted base skips the precondition")

	skills.approved = nil
	_, err = descriptor.Invoke(ctx, json.RawMessage(fmt.Sprintf(`{"project_slug":%q,"suggestion_id":%q,"change_ids":[%q],"expected_base_version_id":"not-a-uuid","confirmed":true}`, testSkillProjectSlug, testSuggestionID, testChangeIDFirst)))
	var refusal *ToolRefusalError
	require.ErrorAs(t, err, &refusal)
	require.Nil(t, skills.approved, "a malformed base never reaches the skills service")
}

func TestGetSkillFileReturnsTextBinaryOrMetadataOnly(t *testing.T) {
	t.Parallel()

	large := make([]byte, maxSkillFileReadBytes+1)
	for _, test := range []struct {
		name        string
		content     []byte
		wantText    string
		wantBase64  string
		wantOmitted bool
	}{
		{name: "text", content: []byte("# Reference\n"), wantText: "# Reference\n", wantBase64: "", wantOmitted: false},
		{name: "binary", content: []byte{0x89, 'P', 'N', 'G', 0xff}, wantText: "", wantBase64: base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 0xff}), wantOmitted: false},
		{name: "too large", content: large, wantText: "", wantBase64: "", wantOmitted: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			skills := &recordingSkillsManagement{
				skill: testSkill(),
				versionFile: &types.SkillVersionFileContent{
					Path:        "references/a.md",
					ContentType: "text/markdown; charset=utf-8",
					Sha256:      "def456",
					SizeBytes:   int64(len(test.content)),
					Content:     test.content,
				},
			}
			service := testSkillsService(t, skills)

			output, err := service.GetSkillFile(t.Context(), testPrincipal(), GetSkillFileInput{
				ProjectSlug: testSkillProjectSlug,
				SkillID:     testSkillID,
				VersionID:   testSkillVersionID,
				Path:        "references/a.md",
			})

			require.NoError(t, err)
			require.Equal(t, testSkillID, skills.versionFileRead.SkillID)
			require.Equal(t, testSkillVersionID, skills.versionFileRead.VersionID)
			require.Equal(t, "references/a.md", skills.versionFileRead.Path)
			require.Equal(t, int64(maxSkillFileReadBytes), skills.versionFileLimit, "content over the inline ceiling is never loaded")
			require.Equal(t, testSkillProjectSlug, output.ProjectSlug)
			require.Equal(t, "def456", output.SHA256)
			require.Equal(t, int64(len(test.content)), output.SizeBytes)
			require.Equal(t, test.wantText, output.Content)
			require.Equal(t, test.wantBase64, output.ContentBase64)
			require.Equal(t, test.wantOmitted, output.ContentOmitted)
		})
	}
}

// A zero-byte file is inline text, so its JSON keeps "content":"" and can be
// copied into a write; an oversized file carries neither byte source.
func TestGetSkillFileJSONKeepsEmptyContentForZeroByteFiles(t *testing.T) {
	t.Parallel()

	read := func(t *testing.T, content []byte) map[string]any {
		t.Helper()
		skills := &recordingSkillsManagement{
			skill: testSkill(),
			versionFile: &types.SkillVersionFileContent{
				Path:        "references/empty.md",
				ContentType: "text/markdown; charset=utf-8",
				Sha256:      "def456",
				SizeBytes:   int64(len(content)),
				Content:     content,
			},
		}
		output, err := testSkillsService(t, skills).GetSkillFile(t.Context(), testPrincipal(), GetSkillFileInput{
			ProjectSlug: testSkillProjectSlug,
			SkillID:     testSkillID,
			VersionID:   testSkillVersionID,
			Path:        "references/empty.md",
		})
		require.NoError(t, err)
		data, err := json.Marshal(output)
		require.NoError(t, err)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(data, &decoded))
		return decoded
	}

	empty := read(t, []byte{})
	require.Contains(t, empty, "content")
	require.Empty(t, empty["content"])
	require.NotContains(t, empty, "content_base64")

	text := read(t, []byte("# Reference\n"))
	require.Equal(t, "# Reference\n", text["content"])

	large := read(t, make([]byte, maxSkillFileReadBytes+1))
	require.NotContains(t, large, "content")
	require.NotContains(t, large, "content_base64")
	require.Equal(t, true, large["content_omitted"])
}

func TestGetSkillFileRefusesMalformedIdentifiersBeforeReading(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name  string
		input GetSkillFileInput
	}{
		{name: "malformed skill id", input: GetSkillFileInput{ProjectSlug: testSkillProjectSlug, SkillID: "not-a-uuid", VersionID: testSkillVersionID, Path: "a.md"}},
		{name: "malformed version id", input: GetSkillFileInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, VersionID: "not-a-uuid", Path: "a.md"}},
		{name: "blank path", input: GetSkillFileInput{ProjectSlug: testSkillProjectSlug, SkillID: testSkillID, VersionID: testSkillVersionID, Path: " "}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			skills := &recordingSkillsManagement{skill: testSkill()}
			service := testSkillsService(t, skills)
			_, err := service.GetSkillFile(t.Context(), testPrincipal(), test.input)
			require.ErrorIs(t, err, ErrRegistrationInvalid)
			require.Nil(t, skills.versionFileRead, "a malformed read never reaches the skills service")
		})
	}
}

func TestGetSkillFileToolIsAReadForMembers(t *testing.T) {
	t.Parallel()

	_, registrar := newServer(nil, nil, nil, "", nil, nil, nil, testSkillsService(t, &recordingSkillsManagement{skill: testSkill()}), nil, nil, nil, nil, CatalogDescriptor{})
	for _, descriptor := range registrar.Descriptors() {
		if descriptor.Name != "get_skill_file" {
			continue
		}
		require.Equal(t, ExternalAuthorizationMember, descriptor.Meta.Authorization)
		require.Equal(t, bothAudiences, descriptor.Meta.Audiences)
		require.Equal(t, ProjectScopeExplicit, descriptor.Meta.ProjectScope)
		require.Equal(t, discoverySkillRead, descriptor.Meta.DiscoveryScopes)
		require.NotNil(t, descriptor.Annotations)
		require.True(t, descriptor.Annotations.ReadOnlyHint)
		return
	}
	t.Fatal("get_skill_file is not registered")
}

func TestProposeSkillChangeOpensAChangeRequestAndSaysNothingChanged(t *testing.T) {
	t.Parallel()

	skills := &recordingSkillsManagement{skill: testSkill(), latestVersion: testSkillVersion("---\nname: add-mcp\n---\n")}
	service := testSkillsService(t, skills)
	input := ProposeSkillChangeInput{
		ProjectSlug: testSkillProjectSlug,
		SkillID:     testSkillID,
		Title:       "Add a rollback step",
		Description: "  ",
		Content:     "---\nname: add-mcp\n---\nRoll back.\n",
		Files:       nil,
	}

	proposal, err := service.ProposeSkillChange(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	require.Equal(t, "open", proposal.Status)
	require.Equal(t, testSkillID, proposal.SkillID)
	require.NotEmpty(t, proposal.ChangeRequestID)
	require.Contains(t, proposal.PendingMessage, "unchanged")
	require.Nil(t, skills.proposedChange.Description, "a blank description is not sent")
	require.Nil(t, skills.proposedChange.Files, "omitted files keep the current version's files")
	require.Nil(t, skills.proposedChange.BaseVersionID, "an omitted base is not sent")

	input.ExpectedLatestVersionID = testSkillVersionID
	_, err = service.ProposeSkillChange(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	require.NotNil(t, skills.proposedChange.BaseVersionID)
	require.Equal(t, testSkillVersionID, *skills.proposedChange.BaseVersionID, "the version the change was written against is sent as its base")
	input.ExpectedLatestVersionID = ""

	input.Files = []SkillFileToolInput{}
	_, err = service.ProposeSkillChange(t.Context(), testPrincipal(), input)
	require.NoError(t, err)
	require.NotNil(t, skills.proposedChange.Files, "an empty list removes every supporting file")
	require.Empty(t, skills.proposedChange.Files)

	input.Title = "  "
	_, err = service.ProposeSkillChange(t.Context(), testPrincipal(), input)
	code, message, ok := skillsRefusalCode(err)
	require.True(t, ok, "a blank title is a refusal the caller can act on")
	require.Equal(t, "invalid_request", code)
	require.Contains(t, message, "needs a title")
}
