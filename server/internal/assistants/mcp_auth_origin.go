package assistants

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
)

func (s *Service) checkMCPAuthOrigin(ctx context.Context, projectID, assistantID, threadID, eventID, triggerID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(ctx, executionAdmissionTimeout)
	defer cancel()
	if err := pgx.BeginFunc(ctx, s.core.db, func(tx pgx.Tx) error {
		return validateMCPAuthOriginTx(ctx, tx, projectID, assistantID, threadID, eventID, triggerID)
	}); err != nil {
		return fmt.Errorf("validate OAuth origin transaction: %w", err)
	}
	return nil
}

// The signed flow names the original turn/root, never the current root or latest
// event in a mutable thread. Older unbound flows require a fresh authorization.
// Enqueue retains these locks through insertion, ordered after organization access.
func validateMCPAuthOriginTx(ctx context.Context, tx pgx.Tx, projectID, assistantID, threadID, eventID, triggerID uuid.UUID) error {
	if err := lockOrganizationExecutionTx(ctx, tx, projectID); err != nil {
		return err
	}
	if eventID == uuid.Nil || triggerID == uuid.Nil {
		return errRuntimeAuthorityRetired
	}
	queries := assistantrepo.New(tx)
	assistant, err := queries.GetAssistantForDispatch(ctx, assistantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errRuntimeAuthorityRetired
	}
	if err != nil {
		return fmt.Errorf("load OAuth origin assistant: %w", err)
	}
	if assistant.ProjectID != projectID || assistant.Status != StatusActive {
		return errRuntimeAuthorityRetired
	}
	target, err := queries.LockActiveAssistantTriggerForEnqueue(ctx, assistantrepo.LockActiveAssistantTriggerForEnqueueParams{ID: triggerID, ProjectID: projectID, OrganizationID: assistant.OrganizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errRuntimeAuthorityRetired
	}
	if err != nil {
		return fmt.Errorf("lock OAuth origin trigger: %w", err)
	}
	targetID, err := uuid.Parse(target)
	if err != nil || targetID != assistantID {
		return errRuntimeAuthorityRetired
	}
	_, err = queries.LockAssistantMCPAuthOriginEvent(ctx, assistantrepo.LockAssistantMCPAuthOriginEventParams{EventID: eventID, ProjectID: projectID, AssistantID: assistantID, ThreadID: threadID})
	if errors.Is(err, pgx.ErrNoRows) {
		return errRuntimeAuthorityRetired
	}
	if err != nil {
		return fmt.Errorf("lock OAuth origin event: %w", err)
	}
	return nil
}
