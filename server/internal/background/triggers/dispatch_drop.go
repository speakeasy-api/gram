package triggers

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
)

func (a *App) completeDroppedDispatch(ctx context.Context, task Task) {
	// Indicator cleanup is best effort and cannot turn terminal work into retry.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := uuid.Parse(task.TriggerInstanceID)
	if err != nil {
		return
	}
	instance, err := a.repo.GetTriggerInstanceIncludingDeleted(ctx, id)
	if err != nil {
		a.logger.WarnContext(ctx, "load dropped trigger delivery", attr.SlogError(err))
		return
	}
	event := EventEnvelope{EventID: task.EventID, CorrelationID: task.CorrelationID, TriggerInstanceID: task.TriggerInstanceID, DefinitionSlug: task.DefinitionSlug, RawPayload: task.RawPayload, Event: nil, ReceivedAt: time.Time{}}
	if a.deliveryLogger != nil {
		a.deliveryLogger.LogTriggerDelivery(ctx, instance, event, DeliveryStatusSkipped, "trigger target declined retired or unavailable work", nil)
	}
	if !isSlackDefinition(task.DefinitionSlug) || a.slackClient == nil {
		return
	}
	var slackEvent slackTriggerEvent
	if err := json.Unmarshal(task.EventJSON, &slackEvent); err != nil {
		return
	}
	event.Event = slackEvent
	token, err := a.slackBotTokenForInstance(ctx, instance)
	if err != nil {
		a.logger.WarnContext(ctx, "load slack token for dropped delivery", attr.SlogError(err))
		return
	}
	a.clearSlackThreadStatus(ctx, instance, map[string]string{"SLACK_BOT_TOKEN": token}, event)
}
