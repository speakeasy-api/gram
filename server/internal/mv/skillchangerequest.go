package mv

import (
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
)

// BuildSkillChangeRequestView renders a change request. files are the
// supporting files it proposes, and latestVersionID is the skill's current
// version, which decides whether an open change request is out of date.
func BuildSkillChangeRequestView(row repo.SkillChangeRequest, files []*types.SkillFile, latestVersionID uuid.UUID) *types.SkillChangeRequest {
	if files == nil {
		files = []*types.SkillFile{}
	}
	return &types.SkillChangeRequest{
		ID:               row.ID.String(),
		SkillID:          row.SkillID.String(),
		BaseVersionID:    row.BaseVersionID.String(),
		Revision:         row.Revision,
		Title:            row.Title,
		Description:      conv.FromPGText[string](row.Description),
		Content:          row.Content,
		Files:            files,
		Status:           row.Status,
		OutOfDate:        row.Status == "open" && row.BaseVersionID != latestVersionID,
		CreatedByUserID:  row.CreatedByUserID,
		CreatedAt:        conv.FromPGTimestamptz(row.CreatedAt),
		UpdatedAt:        conv.FromPGTimestamptz(row.UpdatedAt),
		ResolvedByUserID: conv.FromPGText[string](row.ResolvedByUserID),
		ResolvedAt:       conv.PtrEmpty(conv.FromPGTimestamptz(row.ResolvedAt)),
		MergedVersionID:  conv.FromNullableUUID(row.MergedVersionID),
	}
}

// GroupSkillChangeRequestFiles renders the supporting-file metadata of
// several change requests, keyed by change request ID.
func GroupSkillChangeRequestFiles(rows []repo.ListSkillChangeRequestFileMetadataRow) map[uuid.UUID][]*types.SkillFile {
	result := make(map[uuid.UUID][]*types.SkillFile)
	for _, row := range rows {
		result[row.ChangeRequestID] = append(result[row.ChangeRequestID], &types.SkillFile{
			Path:        row.Path,
			Sha256:      row.Sha256,
			SizeBytes:   row.SizeBytes,
			ContentType: row.ContentType,
		})
	}
	return result
}
