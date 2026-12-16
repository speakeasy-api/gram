package skills

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/skills/skilldiff"
	"github.com/speakeasy-api/gram/server/internal/skills/skilltree"
)

// LoadSkillVersionFiles returns a skill version's supporting files with their
// content, sorted by path.
func LoadSkillVersionFiles(ctx context.Context, queries *repo.Queries, projectID, skillID, versionID uuid.UUID) ([]skilltree.File, error) {
	rows, err := queries.ListSkillVersionFiles(ctx, repo.ListSkillVersionFilesParams{
		ProjectID:      projectID,
		SkillID:        skillID,
		SkillVersionID: versionID,
	})
	if err != nil {
		return nil, fmt.Errorf("list skill version files: %w", err)
	}

	files := make([]skilltree.File, len(rows))
	for i, row := range rows {
		files[i] = skilltree.File{Path: row.Path, Content: row.Content, ContentType: row.ContentType}
	}
	return files, nil
}

// VersionFile names one supporting file of one skill version.
type VersionFile struct {
	VersionID uuid.UUID
	Path      string
}

// LoadSkillVersionFilesByPath returns the named supporting files with their
// content, keyed by version and sorted by path, in one query. A named file
// that does not exist is left out, and a version none of whose named files
// exist has no key.
func LoadSkillVersionFilesByPath(ctx context.Context, queries *repo.Queries, projectID uuid.UUID, wanted []VersionFile) (map[uuid.UUID][]skilltree.File, error) {
	files := make(map[uuid.UUID][]skilltree.File)
	if len(wanted) == 0 {
		return files, nil
	}

	versionIDs := make([]uuid.UUID, len(wanted))
	paths := make([]string, len(wanted))
	for i, file := range wanted {
		versionIDs[i] = file.VersionID
		paths[i] = file.Path
	}
	rows, err := queries.ListSkillVersionFilesByVersionAndPath(ctx, repo.ListSkillVersionFilesByVersionAndPathParams{
		ProjectID:       projectID,
		SkillVersionIds: versionIDs,
		Paths:           paths,
	})
	if err != nil {
		return nil, fmt.Errorf("list skill version files by path: %w", err)
	}

	for _, row := range rows {
		files[row.SkillVersionID] = append(files[row.SkillVersionID], skilltree.File{Path: row.Path, Content: row.Content, ContentType: row.ContentType})
	}
	return files, nil
}

// LoadSuggestionTree returns the content a suggestion against versionID edits:
// manifest, which the caller already holds, plus the version's supporting
// files.
func LoadSuggestionTree(ctx context.Context, queries *repo.Queries, projectID, skillID, versionID uuid.UUID, manifest string) (skilldiff.Tree, error) {
	files, err := LoadSkillVersionFiles(ctx, queries, projectID, skillID, versionID)
	if err != nil {
		return skilldiff.Tree{}, err
	}
	return skilldiff.Tree{Manifest: manifest, Files: files}, nil
}

// entryFiles converts validated entries back to files.
func entryFiles(entries []skilltree.Entry) []skilltree.File {
	files := make([]skilltree.File, len(entries))
	for i, entry := range entries {
		files[i] = skilltree.File{Path: entry.Path, Content: entry.Content, ContentType: entry.ContentType}
	}
	return files
}
