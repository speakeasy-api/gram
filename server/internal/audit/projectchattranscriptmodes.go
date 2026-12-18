package audit

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ActionProjectSetChatTranscriptMode records staff moving a project's chat
// messages to encrypted transcripts. Customers do not choose this step, so the
// event is internal: kept for staff, never shown in customer audit lists, and
// never published to an outbox consumer.
const ActionProjectSetChatTranscriptMode Action = "project:set_chat_transcript_mode"

// ProjectChatTranscriptModeSnapshot is the audited chat transcript mode of a
// project.
type ProjectChatTranscriptModeSnapshot struct {
	// Mode is plaintext, shadow or encrypted.
	Mode string `json:"mode"`
}

// LogProjectSetChatTranscriptModeEvent records one change of a project's chat
// transcript mode.
type LogProjectSetChatTranscriptModeEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID
	ProjectName    string
	ProjectSlug    string

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	ModeSnapshotBefore *ProjectChatTranscriptModeSnapshot
	ModeSnapshotAfter  *ProjectChatTranscriptModeSnapshot
}

func (l *Logger) LogProjectSetChatTranscriptMode(ctx context.Context, dbtx repo.DBTX, event LogProjectSetChatTranscriptModeEvent) error {
	action := ActionProjectSetChatTranscriptMode

	before, err := marshalAuditPayload(event.ModeSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	after, err := marshalAuditPayload(event.ModeSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:     true,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.ProjectID.String(),
		SubjectType:        string(subjectTypeProject),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ProjectName),
		SubjectSlug:        conv.ToPGTextEmpty(event.ProjectSlug),

		Metadata:       nil,
		BeforeSnapshot: before,
		AfterSnapshot:  after,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: nil})
}
