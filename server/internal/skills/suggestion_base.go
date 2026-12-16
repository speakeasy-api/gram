package skills

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
)

// ReplayOpenSuggestionOntoBase repoints an open suggestion at the skill's
// current base version. Because each proposed change stores its own diff, a
// change survives edits it does not overlap and is dropped on its own when it
// no longer applies; the suggestion is superseded only once nothing is left.
func ReplayOpenSuggestionOntoBase(ctx context.Context, queries *repo.Queries, projectID, skillID uuid.UUID) error {
	base, err := queries.ResolveSkillSuggestionBase(ctx, repo.ResolveSkillSuggestionBaseParams{ProjectID: projectID, SkillID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("resolve skill suggestion base after version change: %w", err)
	}

	open, err := queries.GetOpenSkillEditSuggestion(ctx, repo.GetOpenSkillEditSuggestionParams{ProjectID: projectID, SkillID: skillID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("get open skill suggestion for replay: %w", err)
	case open.BaseVersionID == base.BaseVersionID:
		return nil
	}

	changes, err := queries.ListSkillEditSuggestionChanges(ctx, repo.ListSkillEditSuggestionChangesParams{
		ProjectID:     projectID,
		SuggestionIds: []uuid.UUID{open.ID},
	})
	if err != nil {
		return fmt.Errorf("list skill suggestion changes for replay: %w", err)
	}

	tree, err := LoadSuggestionTree(ctx, queries, projectID, skillID, base.BaseVersionID, base.BaseContent)
	if err != nil {
		return fmt.Errorf("load skill suggestion base files for replay: %w", err)
	}

	// Generation diffs each change against the content the changes before it
	// produced, so a later change can depend on an earlier one in the same
	// file. Each surviving change is therefore replayed onto the tree with
	// the earlier survivors applied, not onto the bare base.
	remaining := 0
	for _, change := range changes {
		replayed, next, err := replayDiff(tree, change.Path.String, change.ProposedDiff)
		if err != nil {
			return err
		}
		if replayed == "" {
			if err := queries.DeleteSkillEditSuggestionChange(ctx, repo.DeleteSkillEditSuggestionChangeParams{ProjectID: projectID, ID: change.ID}); err != nil {
				return fmt.Errorf("drop replayed skill suggestion change: %w", err)
			}
			continue
		}
		remaining++
		tree = next
		if replayed == change.ProposedDiff {
			continue
		}
		if err := queries.RebaseSkillEditSuggestionChange(ctx, repo.RebaseSkillEditSuggestionChangeParams{
			ProposedDiff: replayed, ProjectID: projectID, ID: change.ID,
		}); err != nil {
			return fmt.Errorf("replay skill suggestion change onto current version: %w", err)
		}
	}

	if remaining > 0 {
		if _, err := queries.RebaseOpenSkillEditSuggestion(ctx, repo.RebaseOpenSkillEditSuggestionParams{
			BaseVersionID: base.BaseVersionID,
			ProjectID:     projectID, SkillID: skillID, ID: open.ID,
		}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("replay open skill suggestion onto current version: %w", err)
		}

		return nil
	}

	if _, err := queries.SupersedeOpenSkillEditSuggestion(ctx, repo.SupersedeOpenSkillEditSuggestionParams{
		ProjectID: projectID, SkillID: skillID, CurrentBaseVersionID: base.BaseVersionID,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("supersede skill suggestion after version change: %w", err)
	}

	return nil
}

// replayDiff re-renders a stored diff against the same file in newer content.
// An empty path means SKILL.md. It returns an empty diff when the change has
// nothing left to propose: it conflicts with the newer content, its file is
// gone or no longer text, or it is already applied. For a surviving change it
// also returns tree with the change applied, which the next change replays
// onto.
func replayDiff(tree skilldiff.Tree, path, proposedDiff string) (string, skilldiff.Tree, error) {
	baseContent, err := tree.Text(path)
	if errors.Is(err, skilldiff.ErrConflict) {
		return "", tree, nil
	}
	if err != nil {
		return "", skilldiff.Tree{}, fmt.Errorf("read replayed skill file: %w", err)
	}
	proposed, err := skilldiff.ApplyFile(skilldiff.FilePath(path), baseContent, proposedDiff)
	if errors.Is(err, skilldiff.ErrConflict) {
		return "", tree, nil
	}
	if err != nil {
		return "", skilldiff.Tree{}, fmt.Errorf("replay open skill suggestion: %w", err)
	}

	replayed, err := skilldiff.UnifiedFile(skilldiff.FilePath(path), baseContent, proposed)
	if err != nil {
		return "", skilldiff.Tree{}, fmt.Errorf("re-render replayed skill suggestion: %w", err)
	}
	if strings.TrimSpace(replayed) == "" {
		return "", tree, nil
	}
	next, err := tree.WithText(path, proposed)
	if errors.Is(err, skilldiff.ErrConflict) {
		// The new version's declared charset cannot hold the proposed bytes,
		// so the change no longer applies, like a hunk that no longer matches.
		return "", tree, nil
	}
	if err != nil {
		return "", skilldiff.Tree{}, fmt.Errorf("advance replayed skill tree: %w", err)
	}

	return replayed, next, nil
}
