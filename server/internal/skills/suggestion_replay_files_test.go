package skills_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

func TestSkillsPartialApprovalKeepsDependentSupportingFileChanges(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created, err := ti.service.Create(ctx, &gen.CreatePayload{
		Content:          skillManifest("replay-dependent-files", "Runbook.", twoChangeBody),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	skillID := uuid.MustParse(created.Skill.ID)
	const stepA = "# Steps\n\nStep A.\n"
	const stepB = "# Steps\n\nStep B.\n"
	const stepC = "# Steps\n\nStep C.\n"
	seedVersionFiles(t, ti, skillID, uuid.MustParse(created.Version.ID), []skilltree.File{
		{Path: "references/steps.md", Content: []byte(stepA), ContentType: ""},
	})

	// Generation diffs each change against what the changes before it
	// produced, so the second reference change is recorded against B.
	manifestEdit := skillManifest(created.Skill.Name, "Runbook.", strings.Replace(twoChangeBody, "Close the window.", "Close the window and record the duration.", 1))
	suggestion := createSuggestion(t, ti, created, manifestEdit, "record the duration")
	for _, edit := range []struct {
		from, to string
		position int32
	}{{from: stepA, to: stepB, position: 1}, {from: stepB, to: stepC, position: 2}} {
		diff, err := skilldiff.UnifiedFile("references/steps.md", edit.from, edit.to)
		require.NoError(t, err)
		_, err = ti.repo.CreateSkillEditSuggestionChange(ctx, repo.CreateSkillEditSuggestionChangeParams{
			ProposedDiff: diff,
			Rationale:    "advance the step",
			Position:     edit.position,
			Path:         conv.ToPGText("references/steps.md"),
			ProjectID:    ti.projectID,
			SuggestionID: suggestion.ID,
		})
		require.NoError(t, err)
	}
	changeIDs := suggestionChangeIDs(t, ti, suggestion.ID)
	require.Len(t, changeIDs, 3)

	// Taking only the SKILL.md change replays the two reference changes onto
	// the new version. The second must survive on top of the first.
	partial, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: suggestion.ID.String(), Content: nil, ChangeIds: []string{changeIDs[0].String()}, Files: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "partially_applied", partial.Outcome)
	require.Len(t, partial.Suggestion.Changes, 2, "the dependent reference change is not dropped")
	for _, change := range partial.Suggestion.Changes {
		require.Equal(t, "references/steps.md", change.Path)
		require.True(t, change.AppliesCleanly)
	}

	final, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: suggestion.ID.String(), Content: nil, ChangeIds: nil, Files: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "applied", final.Outcome)
	require.Equal(t, map[string][]byte{"references/steps.md": []byte(stepC)}, versionFiles(t, ti, skillID, final.Version.ID))
}
