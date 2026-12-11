package activities

import (
	"context"
	"errors"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/audit"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"go.temporal.io/sdk/temporal"
)

type FinalizeWakeInput struct {
	TriggerInstanceID string `json:"trigger_instance_id"`
}

type FinalizeWake struct {
	app *bgtriggers.App
}

func NewFinalizeWake(app *bgtriggers.App) *FinalizeWake {
	return &FinalizeWake{app: app}
}

func (m *FinalizeWake) MarkFired(ctx context.Context, input FinalizeWakeInput) error {
	if m.app == nil {
		return fmt.Errorf("trigger app is not configured")
	}

	// A trigger firing on its schedule has no request behind it. Marked here
	// rather than in MarkInstanceFired so the App method keeps whatever
	// surface its caller carries.
	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))

	if err := m.app.MarkInstanceFired(ctx, input.TriggerInstanceID); err != nil {
		return fmt.Errorf("mark trigger fired: %w", err)
	}
	return nil
}

func (m *FinalizeWake) MarkFailed(ctx context.Context, input FinalizeWakeInput) error {
	if m.app == nil {
		return temporal.NewNonRetryableApplicationError("trigger app is not configured", "WakeCleanupNotConfigured", nil)
	}

	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))
	if err := m.app.FinalizeFailedWake(ctx, input.TriggerInstanceID); err != nil {
		if errors.Is(err, bgtriggers.ErrBadRequest) {
			return temporal.NewNonRetryableApplicationError("invalid wake for cleanup", "InvalidWake", err)
		}
		return fmt.Errorf("finalize failed wake: %w", err)
	}
	return nil
}
