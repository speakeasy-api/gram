package triggers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// ReconcileSuspensions visits a bounded page of organizations with terminal
// trigger identities, including completed receipts. A remote create that timed
// out may arrive after cleanup observed absence, so receipts cannot permanently
// exclude an identity. Interrupted scans retain their last actual UUID.
// The returned cursor advances even on remote failures so one broken
// organization cannot starve later pages. Empty pages wrap on the next sweep.
func (h *OrganizationSuspensionHandler) ReconcileSuspensions(ctx context.Context, afterOrganizationID string) (string, error) {
	// The streams loop is the sole production caller. Serialize explicit calls
	// as well so each retained per-organization continuation advances in order.
	h.reconcileMu.Lock()
	defer h.reconcileMu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	organizations, err := triggerrepo.New(h.db).ListTerminalTriggerOrganizations(ctx, afterOrganizationID)
	if err != nil {
		return afterOrganizationID, fmt.Errorf("list pending suspension cleanup: %w", err)
	}
	if len(organizations) == 0 {
		return "", nil
	}
	app := NewApp(h.logger, h.db, h.temporalEnv, nil, nil, nil, nil, nil, nil, nil, cache.NoopCache, nil)
	var failures []error
	for _, organizationID := range organizations {
		if ctx.Err() != nil {
			return afterOrganizationID, errors.Join(append(failures, ctx.Err())...)
		}
		attemptCtx, attemptCancel := context.WithTimeout(ctx, 30*time.Second)
		nextID, err := app.suspendOrganizationAfter(attemptCtx, organizationID, h.cleanupCursors[organizationID], true)
		if nextID == uuid.Nil {
			delete(h.cleanupCursors, organizationID)
		} else {
			h.cleanupCursors[organizationID] = nextID
		}
		attemptCancel()
		afterOrganizationID = organizationID
		if err != nil {
			failures = append(failures, err)
		}
	}
	return afterOrganizationID, errors.Join(failures...)
}

// RunSuspensionReconciliation is the hourly safety net behind audit-driven cleanup.
// It starts immediately for rollout recovery and shares the streams lifecycle.
// No new Temporal workflows or timers are started. Each visited terminal wake
// incurs another cancellation request, including previously completed cleanup.
func (h *OrganizationSuspensionHandler) RunSuspensionReconciliation(ctx context.Context) error {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	cursor := ""
	for {
		next, err := h.ReconcileSuspensions(ctx, cursor)
		cursor = next
		if err != nil && ctx.Err() == nil {
			h.logger.ErrorContext(ctx, "reconcile pending trigger suspension cleanup", attr.SlogError(err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
