package skills_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

// mixedSuggestion is a suggestion whose first change edits SKILL.md and whose
// second edits references/rollback.md.
type mixedSuggestion struct {
	skill          *gen.RecordSkillResult
	suggestionID   uuid.UUID
	manifestChange uuid.UUID
	fileChange     uuid.UUID
	manifestEdit   string
}

func createMixedSuggestion(t *testing.T, ctx context.Context, ti *testInstance, name string) mixedSuggestion {
	t.Helper()

	created, err := ti.service.Create(ctx, &gen.CreatePayload{
		Content:          skillManifest(name, "Runbook.", twoChangeBody),
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	seedVersionFiles(t, ti, uuid.MustParse(created.Skill.ID), uuid.MustParse(created.Version.ID), []skilltree.File{
		{Path: "references/rollback.md", Content: []byte(rollbackReference), ContentType: ""},
	})

	manifestEdit := skillManifest(name, "Runbook.", strings.Replace(twoChangeBody, "Close the window.", "Close the window and record the duration.", 1))
	suggestion := createSuggestion(t, ti, created, manifestEdit, "record the duration")
	referenceDiff, err := skilldiff.UnifiedFile("references/rollback.md", rollbackReference,
		strings.Replace(rollbackReference, "Notify the channel.", "Notify the channel and the on-call.", 1))
	require.NoError(t, err)
	_, err = ti.repo.CreateSkillEditSuggestionChange(ctx, repo.CreateSkillEditSuggestionChangeParams{
		ProposedDiff: referenceDiff,
		Rationale:    "page the on-call on rollback",
		Position:     1,
		Path:         conv.ToPGText("references/rollback.md"),
		ProjectID:    ti.projectID,
		SuggestionID: suggestion.ID,
	})
	require.NoError(t, err)

	ids := suggestionChangeIDs(t, ti, suggestion.ID)
	require.Len(t, ids, 2)
	return mixedSuggestion{skill: created, suggestionID: suggestion.ID, manifestChange: ids[0], fileChange: ids[1], manifestEdit: manifestEdit}
}

func explicitFiles() []*types.SkillFileInput {
	return []*types.SkillFileInput{{Path: "references/notes.md", Content: []byte("Replacement notes.\n"), ContentType: nil}}
}

func TestSkillsApproveSuggestionRejectsExplicitFilesWithSupportingFileChanges(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	tests := []struct {
		name      string
		slug      string
		changeIDs func(mixedSuggestion) []string
	}{
		{name: "whole suggestion", slug: "approve-files-conflict-all", changeIDs: func(mixedSuggestion) []string { return nil }},
		{name: "selected file change", slug: "approve-files-conflict-file", changeIDs: func(f mixedSuggestion) []string { return []string{f.fileChange.String()} }},
		{name: "both changes selected", slug: "approve-files-conflict-both", changeIDs: func(f mixedSuggestion) []string {
			return []string{f.manifestChange.String(), f.fileChange.String()}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := createMixedSuggestion(t, ctx, ti, tc.slug)

			_, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
				ID: fixture.suggestionID.String(), Content: nil, ChangeIds: tc.changeIDs(fixture), Files: explicitFiles(),
				SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			})
			requireOopsCode(t, err, oops.CodeBadRequest)
			require.ErrorContains(t, err, "references/rollback.md")
			require.ErrorContains(t, err, "approve without files")
			require.ErrorContains(t, err, "change_ids")

			// Nothing was recorded and the suggestion is still open with both changes.
			require.Len(t, suggestionChangeIDs(t, ti, fixture.suggestionID), 2)
		})
	}
}

func TestSkillsApproveSuggestionAcceptsExplicitFilesWithOnlySkillMDChanges(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	fixture := createMixedSuggestion(t, ctx, ti, "approve-files-manifest-only")

	approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: fixture.suggestionID.String(), Content: nil, ChangeIds: []string{fixture.manifestChange.String()}, Files: explicitFiles(),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	// The explicit file set drops references/rollback.md, so the replay retires
	// the remaining change to it and nothing is left to propose.
	require.Equal(t, "applied", approved.Outcome)
	require.Equal(t, fixture.manifestEdit, approved.Version.Content)
	require.Equal(t, map[string][]byte{"references/notes.md": []byte("Replacement notes.\n")},
		versionFiles(t, ti, uuid.MustParse(fixture.skill.Skill.ID), approved.Version.ID))
}

func TestSkillsApproveSuggestionAcceptsExplicitFilesWithEditedContent(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	fixture := createMixedSuggestion(t, ctx, ti, "approve-files-edited")
	edited := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Reviewer rewrite.")

	approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: fixture.suggestionID.String(), Content: &edited, ChangeIds: nil, Files: explicitFiles(),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "applied", approved.Outcome)
	require.Equal(t, edited, approved.Version.Content)
	require.Equal(t, map[string][]byte{"references/notes.md": []byte("Replacement notes.\n")},
		versionFiles(t, ti, uuid.MustParse(fixture.skill.Skill.ID), approved.Version.ID))
}

func TestSkillsApproveSuggestionWithoutFilesAppliesSupportingFileChanges(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	fixture := createMixedSuggestion(t, ctx, ti, "approve-files-omitted")

	approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: fixture.suggestionID.String(), Content: nil, ChangeIds: nil, Files: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "applied", approved.Outcome)
	require.Equal(t, fixture.manifestEdit, approved.Version.Content)
	require.Equal(t, map[string][]byte{
		"references/rollback.md": []byte(strings.Replace(rollbackReference, "Notify the channel.", "Notify the channel and the on-call.", 1)),
	}, versionFiles(t, ti, uuid.MustParse(fixture.skill.Skill.ID), approved.Version.ID))
}

func TestSkillsApproveSuggestionWithEditedContentAppliesTheNamedSupportingFileChanges(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	fixture := createMixedSuggestion(t, ctx, ti, "approve-edited-keeps-files")
	edited := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Reviewer rewrite.")

	approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: fixture.suggestionID.String(), Content: &edited, ChangeIds: []string{fixture.fileChange.String()}, Files: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "applied", approved.Outcome)
	require.Equal(t, edited, approved.Version.Content, "the reviewer's SKILL.md replaces the proposed one")
	require.Equal(t, map[string][]byte{
		"references/rollback.md": []byte(strings.Replace(rollbackReference, "Notify the channel.", "Notify the channel and the on-call.", 1)),
	}, versionFiles(t, ti, uuid.MustParse(fixture.skill.Skill.ID), approved.Version.ID), "the reviewed reference edit is applied")
}

func TestSkillsApproveSuggestionWithEditedContentRefusals(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	tests := []struct {
		name      string
		slug      string
		changeIDs func(mixedSuggestion) []string
		files     []*types.SkillFileInput
		code      oops.Code
		message   string
	}{
		{
			name: "supporting-file changes not named", slug: "approve-edited-unnamed",
			changeIDs: func(mixedSuggestion) []string { return nil }, files: nil,
			code: oops.CodeBadRequest, message: "name the supporting-file changes you reviewed in change_ids",
		},
		{
			name: "SKILL.md change named", slug: "approve-edited-manifest-id",
			changeIDs: func(f mixedSuggestion) []string { return []string{f.manifestChange.String()} }, files: nil,
			code: oops.CodeBadRequest, message: "may only name changes to supporting files",
		},
		{
			name: "named change with explicit files", slug: "approve-edited-files-and-id",
			changeIDs: func(f mixedSuggestion) []string { return []string{f.fileChange.String()} }, files: explicitFiles(),
			code: oops.CodeBadRequest, message: "files cannot be sent while taking changes to supporting files",
		},
		{
			// A regeneration replaces the change rows, so an ID from the
			// reviewed revision no longer matches anything.
			name: "change regenerated after review", slug: "approve-edited-regenerated",
			changeIDs: func(mixedSuggestion) []string { return []string{uuid.NewString()} }, files: nil,
			code: oops.CodeConflict, message: "no longer part of this suggestion",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := createMixedSuggestion(t, ctx, ti, tc.slug)
			edited := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Reviewer rewrite.")

			_, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
				ID: fixture.suggestionID.String(), Content: &edited, ChangeIds: tc.changeIDs(fixture), Files: tc.files,
				SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
			})
			requireOopsCode(t, err, tc.code)
			require.ErrorContains(t, err, tc.message)
			require.Len(t, suggestionChangeIDs(t, ti, fixture.suggestionID), 2, "nothing was recorded and the suggestion is still open")
		})
	}
}

func TestSkillsApproveSuggestionWithEditedContentRefusesAStaleSupportingFileChange(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	fixture := createMixedSuggestion(t, ctx, ti, "approve-edited-stale-file")

	// Point the reference change at text the base file does not contain.
	stale, err := skilldiff.UnifiedFile("references/rollback.md", "# Rollback\n\nPage the release manager.\n", "# Rollback\n\nPage the release manager now.\n")
	require.NoError(t, err)
	require.NoError(t, ti.repo.RebaseSkillEditSuggestionChange(ctx, repo.RebaseSkillEditSuggestionChangeParams{
		ProposedDiff: stale, ProjectID: ti.projectID, ID: fixture.fileChange,
	}))

	edited := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Reviewer rewrite.")
	_, err = ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: fixture.suggestionID.String(), Content: &edited, ChangeIds: []string{fixture.fileChange.String()}, Files: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "no longer applies")
	require.Len(t, suggestionChangeIDs(t, ti, fixture.suggestionID), 2, "nothing was recorded and the suggestion is still open")
}

func TestSkillsApproveSuggestionWithEditedContentAndAnEmptySelectionKeepsTheFileChangesProposed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	fixture := createMixedSuggestion(t, ctx, ti, "approve-edited-empty-selection")
	edited := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Reviewer rewrite.")

	// An explicit empty list is the reviewer taking none of the
	// supporting-file changes, unlike an omitted list, which is refused.
	approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
		ID: fixture.suggestionID.String(), Content: &edited, ChangeIds: []string{}, Files: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "partially_applied", approved.Outcome, "the reference change stays proposed")
	require.Equal(t, edited, approved.Version.Content)
	require.Equal(t, map[string][]byte{"references/rollback.md": []byte(rollbackReference)},
		versionFiles(t, ti, uuid.MustParse(fixture.skill.Skill.ID), approved.Version.ID), "the reference is kept unchanged")
	require.Len(t, approved.Suggestion.Changes, 1, "the edit replaced the SKILL.md change")
	require.Equal(t, "references/rollback.md", approved.Suggestion.Changes[0].Path)
	require.True(t, approved.Suggestion.Changes[0].AppliesCleanly)
}

func TestSkillsApproveSuggestionWithEditedContentKeepsUnselectedFileChangesProposed(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	const guide = "# Guide\n\nOld step.\n"
	editedRollback := strings.Replace(rollbackReference, "Notify the channel.", "Notify the channel and the on-call.", 1)
	editedGuide := "# Guide\n\nNew step.\n"
	for _, selectGuide := range []bool{false, true} {
		fixture := createMixedSuggestion(t, ctx, ti, fmt.Sprintf("approve-edited-subset-%t", selectGuide))
		skillID := uuid.MustParse(fixture.skill.Skill.ID)
		seedVersionFiles(t, ti, skillID, uuid.MustParse(fixture.skill.Version.ID), []skilltree.File{
			{Path: "references/guide.md", Content: []byte(guide), ContentType: ""},
		})
		guideDiff, err := skilldiff.UnifiedFile("references/guide.md", guide, editedGuide)
		require.NoError(t, err)
		_, err = ti.repo.CreateSkillEditSuggestionChange(ctx, repo.CreateSkillEditSuggestionChangeParams{
			ProposedDiff: guideDiff,
			Rationale:    "update the step",
			Position:     2,
			Path:         conv.ToPGText("references/guide.md"),
			ProjectID:    ti.projectID,
			SuggestionID: fixture.suggestionID,
		})
		require.NoError(t, err)
		ids := suggestionChangeIDs(t, ti, fixture.suggestionID)
		require.Len(t, ids, 3)

		selected, left := ids[1], "references/guide.md"
		wantFiles := map[string][]byte{"references/rollback.md": []byte(editedRollback), "references/guide.md": []byte(guide)}
		if selectGuide {
			selected, left = ids[2], "references/rollback.md"
			wantFiles = map[string][]byte{"references/rollback.md": []byte(rollbackReference), "references/guide.md": []byte(editedGuide)}
		}

		edited := skillManifest(fixture.skill.Skill.Name, "Runbook.", "Reviewer rewrite.")
		approved, err := ti.service.ApproveSuggestion(ctx, &gen.ApproveSuggestionPayload{
			ID: fixture.suggestionID.String(), Content: &edited, ChangeIds: []string{selected.String()}, Files: nil,
			SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		require.NoError(t, err)
		require.Equal(t, "partially_applied", approved.Outcome)
		require.Equal(t, edited, approved.Version.Content)
		require.Equal(t, wantFiles, versionFiles(t, ti, skillID, approved.Version.ID), "only the selected file edit is published")
		require.Len(t, approved.Suggestion.Changes, 1)
		require.Equal(t, left, approved.Suggestion.Changes[0].Path, "the unselected file edit stays proposed")
		require.True(t, approved.Suggestion.Changes[0].AppliesCleanly)
	}
}
