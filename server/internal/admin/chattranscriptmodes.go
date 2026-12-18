package admin

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// ChatTranscriptKeys makes sure an organization can seal chat transcripts.
type ChatTranscriptKeys interface {
	EnsureUseCase(ctx context.Context, organizationID string, useCase orgencryption.UseCase, actor orgencryption.Actor) error
}

// SetChatTranscriptKeys enables changes of a project's chat transcript mode.
// Nil leaves them unavailable.
func (s *Service) SetChatTranscriptKeys(keys ChatTranscriptKeys) {
	s.chatTranscriptKeys = keys
}

func (s *Service) ListChatTranscriptProjects(ctx context.Context, payload *gen.ListChatTranscriptProjectsPayload) (*gen.ListChatTranscriptProjectsResult, error) {
	rows, err := transcriptstore.ListProjectTranscripts(ctx, s.db, payload.OrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list chat transcript projects").LogError(ctx, s.logger)
	}

	projects := make([]*gen.AdminChatTranscriptProject, 0, len(rows))
	for _, row := range rows {
		projects = append(projects, &gen.AdminChatTranscriptProject{
			ID:             row.ProjectID.String(),
			Name:           row.Name,
			Slug:           row.Slug,
			TranscriptMode: row.Mode.String(),
			ModeChangedAt:  timestamp(row.ModeChangedAt),
			TotalMessages:  row.Messages,
			SealedMessages: row.Transcripts,
		})
	}
	return &gen.ListChatTranscriptProjectsResult{Projects: projects}, nil
}

func (s *Service) SetChatTranscriptMode(ctx context.Context, payload *gen.SetChatTranscriptModePayload) (*gen.SetChatTranscriptModeResult, error) {
	if s.chatTranscriptKeys == nil {
		return nil, oops.E(oops.CodeUnavailable, nil, "chat transcript modes cannot change on this server: organization encryption is not configured").LogWarn(ctx, s.logger)
	}
	if _, err := chatTranscriptBackfillOperator(ctx); err != nil {
		return nil, err
	}
	logger := s.logger.With(attr.SlogOrganizationID(payload.OrganizationID))

	// Deduplicate parsed IDs: two spellings of one UUID are one project.
	ids := make([]uuid.UUID, 0, len(payload.ProjectIds))
	seen := make(map[uuid.UUID]struct{}, len(payload.ProjectIds))
	for _, raw := range payload.ProjectIds {
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid project id").LogWarn(ctx, logger)
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}

	// Check ownership before making a key, so a wrong organization gets none.
	projects, err := repo.New(s.db).AdminListOrganizationProjectsByID(ctx, repo.AdminListOrganizationProjectsByIDParams{OrganizationID: payload.OrganizationID, ProjectIds: ids})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve chat transcript projects").LogError(ctx, logger)
	}
	if missing := len(ids) - len(projects); missing > 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "%d of the projects do not exist in this organization; reload the list and try again", missing).LogWarn(ctx, logger)
	}

	// With its key in place, the project's next write can seal at once.
	if err := s.chatTranscriptKeys.EnsureUseCase(ctx, payload.OrganizationID, orgencryption.UseCaseChatTranscripts, orgencryption.SystemActor()); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "prepare the organization's chat transcript key").LogError(ctx, logger)
	}

	changes := make([]*gen.AdminChatTranscriptModeChange, 0, len(projects))
	for _, project := range projects {
		changed, err := s.switchToShadow(ctx, payload.OrganizationID, project)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "set chat transcript mode; projects before this one may have changed, so reload the list").LogError(ctx, logger.With(attr.SlogProjectID(project.ID.String())))
		}
		changes = append(changes, &gen.AdminChatTranscriptModeChange{ProjectID: project.ID.String(), Changed: changed, Reason: nil})
	}
	return &gen.SetChatTranscriptModeResult{Changes: changes}, nil
}

// switchToShadow moves one project from plaintext to shadow mode and records
// who did it in the same transaction.
func (s *Service) switchToShadow(ctx context.Context, organizationID string, project repo.AdminListOrganizationProjectsByIDRow) (bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin chat transcript mode change: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	changed, err := transcriptstore.SwitchToShadow(ctx, tx, organizationID, project.ID)
	if err != nil {
		return false, fmt.Errorf("change chat transcript mode: %w", err)
	}
	if !changed {
		return false, nil
	}

	actor, displayName, _ := adminActor(ctx)
	if err := s.audit.LogProjectSetChatTranscriptMode(ctx, tx, audit.LogProjectSetChatTranscriptModeEvent{
		OrganizationID:     organizationID,
		ProjectID:          project.ID,
		ProjectName:        project.Name,
		ProjectSlug:        project.Slug,
		Actor:              actor,
		ActorDisplayName:   displayName,
		ActorSlug:          nil,
		ModeSnapshotBefore: &audit.ProjectChatTranscriptModeSnapshot{Mode: transcriptstore.ModePlaintext.String()},
		ModeSnapshotAfter:  &audit.ProjectChatTranscriptModeSnapshot{Mode: transcriptstore.ModeShadow.String()},
	}); err != nil {
		return false, fmt.Errorf("audit chat transcript mode change: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit chat transcript mode change: %w", err)
	}
	return true, nil
}
