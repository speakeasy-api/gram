package skills_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

// addFileChange records a proposed change to a supporting file on suggestion.
func addFileChange(t *testing.T, ti *testInstance, suggestionID uuid.UUID, path, from, to string, position int32) {
	t.Helper()
	diff, err := skilldiff.UnifiedFile(path, from, to)
	require.NoError(t, err)
	_, err = ti.repo.CreateSkillEditSuggestionChange(t.Context(), repo.CreateSkillEditSuggestionChangeParams{
		ProposedDiff: diff,
		Rationale:    "edit " + path,
		Position:     position,
		Path:         conv.ToPGText(path),
		ProjectID:    ti.projectID,
		SuggestionID: suggestionID,
	})
	require.NoError(t, err)
}

// Two reviewers open the same suggestion. The first publishes an edited
// SKILL.md and takes one file change, which rebases the rest. The second
// reviewer's draft, opened against the old base, must not replace the
// first correction even though its selected change is still open.
func TestSkillsApproveSuggestionRefusesADraftOpenedBeforeARebase(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	const guide = "# Guide\n\nOld step.\n"
	for _, firstTakesGuide := range []bool{false, true} {
		name := "stale-draft-rollback"
		if firstTakesGuide {
			name = "stale-draft-guide"
		}
		fixture := createMixedSuggestion(t, ctx, ti, name)
		skillID := uuid.MustParse(fixture.skill.Skill.ID)
		openedBase := fixture.skill.Version.ID
		seedVersionFiles(t, ti, skillID, uuid.MustParse(openedBase), []skilltree.File{
			{Path: "references/guide.md", Content: []byte(guide), ContentType: ""},
		})
		addFileChange(t, ti, fixture.suggestionID, "references/guide.md", guide, "# Guide\n\nNew step.\n", 2)
		ids := suggestionChangeIDs(t, ti, fixture.suggestionID)
		require.Len(t, ids, 3)
		first, second := ids[1], ids[2]
		if firstTakesGuide {
			first, second = ids[2], ids[1]
		}

		correction := skillManifest(fixture.skill.Skill.Name, "Runbook.", "First reviewer's correction.")
		newer, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
			ID: fixture.suggestionID.String(), Content: &correction, ChangeIds: []string{first.String()}, Files: nil,
			ExpectedBaseVersionID: &openedBase, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		require.NoError(t, err)
		require.Equal(t, "partially_applied", newer.Outcome)
		require.Len(t, newer.Suggestion.Changes, 1)
		require.Equal(t, second.String(), newer.Suggestion.Changes[0].ID, "the other change keeps its ID")

		stale := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Second reviewer's draft against the old version.")
		_, err = ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
			ID: fixture.suggestionID.String(), Content: &stale, ChangeIds: []string{second.String()}, Files: nil,
			ExpectedBaseVersionID: &openedBase, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		requireOopsCode(t, err, oops.CodeConflict)
		got, err := ti.service.Get(ctx, &gen.GetPayload{ID: fixture.skill.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		require.NoError(t, err)
		require.Equal(t, newer.Version.ID, got.LatestVersion.ID, "no version is written for the stale draft")

		// Reviewing against the rebased suggestion succeeds.
		rebasedBase := newer.Version.ID
		applied, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
			ID: fixture.suggestionID.String(), Content: &stale, ChangeIds: []string{second.String()}, Files: nil,
			ExpectedBaseVersionID: &rebasedBase, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		require.NoError(t, err)
		require.Equal(t, "applied", applied.Outcome)
	}
}

// When the selected change leaves a remainder that no longer applies once
// replayed, the approval returns the real, now terminal, suggestion rather
// than a zero value, so callers see its ID, skill and status.
func TestSkillsApproveSuggestionReturnsTheRetiredSuggestion(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	created, err := ti.service.Create(ctx, &gen.CreatePayload{
		Content: skillManifest("retired-remainder", "Runbook.", twoChangeBody), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	skillID := uuid.MustParse(created.Skill.ID)
	const reference = "intro\nstep\n"
	seedVersionFiles(t, ti, skillID, uuid.MustParse(created.Version.ID), []skilltree.File{
		{Path: "references/steps.md", Content: []byte(reference), ContentType: ""},
	})
	suggestion := createSuggestion(t, ti, created, skillManifest("retired-remainder", "Runbook.", twoChangeBody+"\nOne more line.\n"), "add a line")
	// Each change is diffed against the base, so the deletion uses "step" as
	// context and no longer applies once "step" becomes "done".
	addFileChange(t, ti, suggestion.ID, "references/steps.md", reference, "step\n", 1)
	addFileChange(t, ti, suggestion.ID, "references/steps.md", reference, "intro\ndone\n", 2)
	ids := suggestionChangeIDs(t, ti, suggestion.ID)
	require.Len(t, ids, 3)

	edited := skillManifest("retired-remainder", "Runbook.", "Reviewer rewrite.")
	approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: suggestion.ID.String(), Content: &edited, ChangeIds: []string{ids[2].String()}, Files: nil,
		ExpectedBaseVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "applied", approved.Outcome)
	require.Equal(t, suggestion.ID.String(), approved.Suggestion.ID)
	require.Equal(t, created.Skill.ID, approved.Suggestion.SkillID)
	require.NotEmpty(t, approved.Suggestion.Status)
	require.NotEqual(t, "open", approved.Suggestion.Status)
	require.Equal(t, map[string][]byte{"references/steps.md": []byte("intro\ndone\n")}, versionFiles(t, ti, skillID, approved.Version.ID))
}
