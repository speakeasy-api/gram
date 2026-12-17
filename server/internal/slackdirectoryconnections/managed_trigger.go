package slackdirectoryconnections

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// An explicit, authorized default-project setup may replace retired identities.
// The caller holds organization admission through commit; passive Slack events
// never call this helper. Existing live triggers are reused idempotently.
func (s *Service) ensureManagedSlackTrigger(ctx context.Context, tx pgx.Tx, organizationID string, projectID uuid.UUID) error {
	managed, err := assistantrepo.New(tx).GetManagedAssistantByProject(ctx, projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read managed assistant: %w", err)
	}
	if managed.OrganizationID != organizationID || managed.Status != "active" {
		return nil
	}
	if s.identities == nil {
		return errors.New("managed Slack trigger identities are not configured")
	}
	if err := s.identities.LockTarget(ctx, tx, projectID, triggers.TargetKindAssistant, managed.ID.String()); err != nil {
		return fmt.Errorf("lock managed Slack trigger target: %w", err)
	}
	q := triggerrepo.New(tx)
	lookup := triggerrepo.GetSpeakeasySlackTriggerInstanceParams{ProjectID: projectID, TargetKind: triggers.TargetKindAssistant, TargetRef: managed.ID.String()}
	instance, err := q.GetSpeakeasySlackTriggerInstance(ctx, lookup)
	if errors.Is(err, pgx.ErrNoRows) {
		instance, err = q.CreateSpeakeasySlackTriggerInstance(ctx, triggerrepo.CreateSpeakeasySlackTriggerInstanceParams{
			OrganizationID: organizationID, ProjectID: projectID, Name: "Speakeasy Slack app",
			TargetKind: triggers.TargetKindAssistant, TargetRef: managed.ID.String(), TargetDisplay: managed.Name,
			ConfigJson: triggers.SpeakeasySlackConfig,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			instance, err = q.GetSpeakeasySlackTriggerInstance(ctx, lookup)
		}
	}
	if err != nil {
		return fmt.Errorf("create managed Slack trigger: %w", err)
	}
	if err := s.identities.BindRootTrigger(ctx, tx, projectID, instance.ID); err != nil {
		return fmt.Errorf("bind managed Slack trigger identity: %w", err)
	}
	return nil
}
