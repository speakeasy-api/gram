package admin

import (
	"context"
	"errors"
	"time"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// chatTranscriptCompletionPage is how many organizations one completion request
// counts. It visits an index entry per message, so a page must stay well inside
// the database's statement timeout when the largest organizations share it.
const chatTranscriptCompletionPage = 20

// ChatTranscriptBackfills starts, reads and controls the chat transcript
// backfill, which runs in the background.
type ChatTranscriptBackfills interface {
	// Start fails with transcriptbackfill.ErrActive while a run is unfinished.
	Start(ctx context.Context, organizationIDs []string, requestedBy string) error

	// Get returns the latest run, or transcriptbackfill.ErrNotFound.
	Get(ctx context.Context) (transcriptbackfill.State, error)

	// Control pauses, resumes or stops the unfinished run. It fails with
	// transcriptbackfill.ErrNotFound when there is none.
	Control(ctx context.Context, control transcriptbackfill.Control) error
}

// ChatTranscriptBackfillSpeed reads and stores the backfill's speed limit, in
// messages a second.
type ChatTranscriptBackfillSpeed interface {
	// Get returns the limit, or the default when none is set.
	Get(ctx context.Context) (int, error)

	// Set fails with transcriptbackfill.ErrSpeedLimitOutOfRange when the
	// limit is out of range.
	Set(ctx context.Context, limit int) error
}

// SetChatTranscriptBackfills enables the chat transcript backfill endpoints.
// Nil leaves them unavailable.
func (s *Service) SetChatTranscriptBackfills(backfills ChatTranscriptBackfills) {
	s.chatTranscriptBackfills = backfills
}

func (s *Service) transcriptBackfills(ctx context.Context) (ChatTranscriptBackfills, error) {
	if s.chatTranscriptBackfills == nil {
		return nil, oops.E(oops.CodeUnavailable, nil, "chat transcript backfills are not available on this server").LogWarn(ctx, s.logger)
	}
	return s.chatTranscriptBackfills, nil
}

func (s *Service) GetChatTranscriptBackfill(ctx context.Context, _ *gen.GetChatTranscriptBackfillPayload) (*gen.GetChatTranscriptBackfillResult, error) {
	backfills, err := s.transcriptBackfills(ctx)
	if err != nil {
		return nil, err
	}

	// The run and its controls matter more than the limit, so a limit that
	// cannot be read leaves only itself out. Staff can still set a new one.
	limit, err := s.chatTranscriptBackfillSpeed.Get(ctx)
	speed := &limit
	if err != nil {
		s.logger.WarnContext(ctx, "chat transcript backfill speed limit could not be read", attr.SlogError(err))
		speed = nil
	}

	run, err := backfills.Get(ctx)
	if errors.Is(err, transcriptbackfill.ErrNotFound) {
		return &gen.GetChatTranscriptBackfillResult{Run: nil, MaxMessagesPerSecond: speed}, nil
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get chat transcript backfill").LogError(ctx, s.logger)
	}
	return &gen.GetChatTranscriptBackfillResult{Run: chatTranscriptBackfillView(run), MaxMessagesPerSecond: speed}, nil
}

func (s *Service) SetChatTranscriptBackfillSpeed(ctx context.Context, payload *gen.SetChatTranscriptBackfillSpeedPayload) (*gen.SetChatTranscriptBackfillSpeedResult, error) {
	if _, err := s.transcriptBackfills(ctx); err != nil {
		return nil, err
	}
	if _, err := chatTranscriptBackfillOperator(ctx); err != nil {
		return nil, err
	}

	err := s.chatTranscriptBackfillSpeed.Set(ctx, payload.MaxMessagesPerSecond)
	if errors.Is(err, transcriptbackfill.ErrSpeedLimitOutOfRange) {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, s.logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "set chat transcript backfill speed limit").LogError(ctx, s.logger)
	}
	s.auditChatTranscriptBackfill(ctx, "speed", attr.SlogTranscriptBackfillMaxMessagesPerSecond(payload.MaxMessagesPerSecond))
	return &gen.SetChatTranscriptBackfillSpeedResult{MaxMessagesPerSecond: payload.MaxMessagesPerSecond}, nil
}

func (s *Service) ListChatTranscriptOrganizations(ctx context.Context, _ *gen.ListChatTranscriptOrganizationsPayload) (*gen.ListChatTranscriptOrganizationsResult, error) {
	rows, err := repo.New(s.db).AdminListOrganizationNames(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organizations").LogError(ctx, s.logger)
	}
	organizations := make([]*gen.AdminChatTranscriptOrganization, 0, len(rows))
	for _, row := range rows {
		organizations = append(organizations, &gen.AdminChatTranscriptOrganization{ID: row.ID, Name: row.Name, Slug: row.Slug})
	}
	return &gen.ListChatTranscriptOrganizationsResult{Organizations: organizations}, nil
}

func (s *Service) ListChatTranscriptCompletion(ctx context.Context, payload *gen.ListChatTranscriptCompletionPayload) (*gen.ListChatTranscriptCompletionResult, error) {
	ids, err := repo.New(s.db).AdminListOrganizationIDsPage(ctx, repo.AdminListOrganizationIDsPageParams{AfterID: conv.PtrValOr(payload.Cursor, ""), PageLimit: chatTranscriptCompletionPage})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organizations").LogError(ctx, s.logger)
	}
	completion, err := transcriptstore.OrganizationCompletion(ctx, s.db, ids)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count chat transcripts").LogError(ctx, s.logger)
	}

	result := &gen.ListChatTranscriptCompletionResult{Organizations: make([]*gen.AdminChatTranscriptCompletion, 0, len(ids)), NextCursor: nil}
	for _, id := range ids {
		result.Organizations = append(result.Organizations, &gen.AdminChatTranscriptCompletion{
			OrganizationID: id,
			TotalMessages:  completion[id].Messages,
			SealedMessages: completion[id].Transcripts,
		})
	}
	if len(ids) == chatTranscriptCompletionPage {
		result.NextCursor = &ids[len(ids)-1]
	}
	return result, nil
}

func (s *Service) StartChatTranscriptBackfill(ctx context.Context, payload *gen.StartChatTranscriptBackfillPayload) (*gen.AdminChatTranscriptBackfill, error) {
	backfills, err := s.transcriptBackfills(ctx)
	if err != nil {
		return nil, err
	}
	operator, err := chatTranscriptBackfillOperator(ctx)
	if err != nil {
		return nil, err
	}

	ids := dedupeInOrder(payload.OrganizationIds)
	found, err := repo.New(s.db).AdminResolveOrganizations(ctx, repo.AdminResolveOrganizationsParams{Ids: ids, Slugs: []string{}})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve chat transcript backfill organizations").LogError(ctx, s.logger)
	}
	if missing := len(ids) - len(found); len(ids) == 0 || missing > 0 {
		return nil, oops.E(oops.CodeBadRequest, nil, "%d of the organizations do not exist; reload the list and try again", missing).LogWarn(ctx, s.logger)
	}

	err = backfills.Start(ctx, ids, operator)
	if errors.Is(err, transcriptbackfill.ErrActive) {
		return nil, oops.E(oops.CodeConflict, err, "a backfill is already unfinished; wait for it or stop it first").LogWarn(ctx, s.logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "start chat transcript backfill").LogError(ctx, s.logger)
	}
	s.auditChatTranscriptBackfill(ctx, "start", attr.SlogTenantDimensionOrganizationCount(len(ids)))
	return s.currentChatTranscriptBackfill(ctx, backfills)
}

func (s *Service) ControlChatTranscriptBackfill(ctx context.Context, payload *gen.ControlChatTranscriptBackfillPayload) (*gen.AdminChatTranscriptBackfill, error) {
	backfills, err := s.transcriptBackfills(ctx)
	if err != nil {
		return nil, err
	}
	operator, err := chatTranscriptBackfillOperator(ctx)
	if err != nil {
		return nil, err
	}

	err = backfills.Control(ctx, transcriptbackfill.Control{Action: transcriptbackfill.Action(payload.Action), By: operator})
	if errors.Is(err, transcriptbackfill.ErrNotFound) {
		return nil, oops.E(oops.CodeNotFound, err, "there is no unfinished chat transcript backfill").LogWarn(ctx, s.logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "%s chat transcript backfill", payload.Action).LogError(ctx, s.logger)
	}
	s.auditChatTranscriptBackfill(ctx, payload.Action)
	return s.currentChatTranscriptBackfill(ctx, backfills)
}

// currentChatTranscriptBackfill is the run right after a change to it.
func (s *Service) currentChatTranscriptBackfill(ctx context.Context, backfills ChatTranscriptBackfills) (*gen.AdminChatTranscriptBackfill, error) {
	run, err := backfills.Get(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get chat transcript backfill").LogError(ctx, s.logger)
	}
	return chatTranscriptBackfillView(run), nil
}

// chatTranscriptBackfillOperator is the email recorded on a run. Every
// mutation needs one.
func chatTranscriptBackfillOperator(ctx context.Context) (string, error) {
	_, _, email := adminActor(ctx)
	if email == nil {
		return "", oops.C(oops.CodeUnauthorized)
	}
	return *email, nil
}

// auditChatTranscriptBackfill records who changed the run. The run itself keeps
// the organizations it covers.
func (s *Service) auditChatTranscriptBackfill(ctx context.Context, action string, attrs ...any) {
	actor, _, _ := adminActor(ctx)
	s.logger.With(attrs...).InfoContext(ctx, "chat transcript backfill changed by staff",
		attr.SlogAuditAction("chat_transcript_backfill:"+action),
		attr.SlogAdminOIDCSubject(actor.ID),
	)
}

func chatTranscriptBackfillView(run transcriptbackfill.State) *gen.AdminChatTranscriptBackfill {
	statuses := run.OrganizationStatuses()
	organizations := make([]*gen.AdminChatTranscriptBackfillOrganization, 0, len(run.Organizations))
	for i, organization := range run.Organizations {
		organizations = append(organizations, &gen.AdminChatTranscriptBackfillOrganization{
			OrganizationID:     organization.ID,
			OrganizationStatus: string(statuses[i]),
			TotalMessages:      organization.Messages,
			ProcessedMessages:  organization.Passed,
			UnsealableMessages: organization.Unsealable,
			SkippedProjects:    organization.SkippedProjects,
		})
	}

	return &gen.AdminChatTranscriptBackfill{
		BackfillStatus:         string(run.Status),
		ChunkSize:              transcriptbackfill.ChunkSize,
		Concurrency:            transcriptbackfill.Concurrency,
		TotalMessages:          run.Total,
		ProcessedMessages:      run.Passed,
		SealedMessages:         run.Sealed,
		UnsealableMessages:     run.Unsealable,
		ChunksCompleted:        run.Chunks,
		ChunksLeft:             run.ChunksLeft(),
		UnplannedOrganizations: len(run.Unplanned),
		Organizations:          organizations,
		MessagesPerSecond:      conv.PtrEmpty(run.Rate()),
		EtaSeconds:             etaSeconds(run),
		LastError:              conv.PtrEmpty(run.LastError),
		RequestedBy:            run.RequestedBy,
		StartedAt:              run.StartedAt.UTC().Format(time.RFC3339),
		PausedAt:               timestamp(run.PausedAt),
		PausedBy:               conv.PtrEmpty(run.PausedBy),
		FinishedAt:             timestamp(run.FinishedAt),
	}
}

func etaSeconds(run transcriptbackfill.State) *int64 {
	remaining, ok := run.Remaining()
	if !ok {
		return nil
	}
	return new(int64(remaining.Seconds()))
}

func timestamp(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	return new(t.UTC().Format(time.RFC3339))
}
