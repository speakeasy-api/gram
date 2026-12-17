package triggers

import (
	"context"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// SlackBotTokenForTest exposes slackBotToken to black-box package tests in triggers_test.
func (a *App) SlackBotTokenForTest(ctx context.Context, triggerInstanceID string) (string, error) {
	return a.slackBotToken(ctx, triggerInstanceID)
}

// ReconcileScheduleForTest exercises the postcommit boundary with a stale row.
func (a *App) ReconcileScheduleForTest(ctx context.Context, instance triggerrepo.TriggerInstance) error {
	return a.reconcileSchedule(ctx, instance)
}

// CompensateCreateForTest exercises failed postcommit scheduling.
func (a *App) CompensateCreateForTest(ctx context.Context, instance triggerrepo.TriggerInstance) error {
	return a.compensateCreate(ctx, instance)
}
