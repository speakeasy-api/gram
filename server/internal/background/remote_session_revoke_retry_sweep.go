package background

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

// The remote session revoke retry sweep sends again the RFC 7009 revocations
// that failed in a way a later attempt could fix when the grant was removed: an
// organization key outage, an unreachable provider, a 429 or 503 answer, an
// internal error, or a bulk batch that ran out of budget. It is the only
// mechanism that retries them: the removal tried once and scheduled the retry
// on the removed row.
//
// Temporal actions/month ≈ 2,880 starts + 2,880 activities ≈ 5,800 per
// namespace (up to one more activity per run while a backlog drains, so at
// most ≈ 8,700). Fixed: one fleet-wide schedule, not per tenant.
const (
	remoteSessionRevokeRetrySweepScheduleID = "v1:remote-session-revoke-retry-sweep-schedule"
	remoteSessionRevokeRetrySweepWorkflowID = remoteSessionRevokeRetrySweepScheduleID + "/scheduled"

	// remoteSessionRevokeRetrySweepInterval matches the retry delay: key and
	// provider outages last minutes to hours, so sweeping more often finds
	// nothing new.
	remoteSessionRevokeRetrySweepInterval = 15 * time.Minute

	// Allow lateness up to one interval minus 1s; skip older missed ticks.
	remoteSessionRevokeRetrySweepCatchupWindow = remoteSessionRevokeRetrySweepInterval - time.Second

	// RemoteSessionRevokeRetrySweepActivityName names the sweep activity.
	RemoteSessionRevokeRetrySweepActivityName = "SweepRemoteSessionRevokeRetries"

	// Batches run one at a time without activity retries (the next run is the
	// retry). A full batch finishes in under a minute, so two fit the run
	// timeout with room to spare.
	remoteSessionRevokeRetrySweepMaxBatchesPerRun = 2
	remoteSessionRevokeRetrySweepStartToClose     = 2 * time.Minute
	remoteSessionRevokeRetrySweepRunTimeout       = 5 * time.Minute
)

// RemoteSessionRevokeRetrier sends one batch of failed revocations again and
// reports how many it claimed.
type RemoteSessionRevokeRetrier interface {
	RetryFailedRevocations(ctx context.Context) (int, error)
}

// newRemoteSessionRevokeRetrier builds the retrier from the worker's own
// dependencies. A worker without a database or an outbound HTTP policy, such
// as a test worker, gets none and sweeps nothing.
func newRemoteSessionRevokeRetrier(logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider, opts *WorkerOptions) RemoteSessionRevokeRetrier {
	if opts.DB == nil || opts.GuardianPolicy == nil {
		return nil
	}

	var signers []remotesessions.TokenEndpointAssertionSigner
	if opts.RemoteSessionAssertionSigner != nil {
		signers = append(signers, opts.RemoteSessionAssertionSigner)
	}
	return remotesessions.NewUpstreamRevoker(logger, tracerProvider, meterProvider, opts.DB, opts.EncryptionClient, opts.ClientSecrets, opts.UpstreamTokens, opts.GuardianPolicy, opts.TunnelHTTPClient, signers...)
}

// RemoteSessionRevokeRetrySweepWorkflow drains due retries, a bounded number
// of batches per run.
func RemoteSessionRevokeRetrySweepWorkflow(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: remoteSessionRevokeRetrySweepStartToClose,
		// The next scheduled run is the retry.
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1},
	})

	for range remoteSessionRevokeRetrySweepMaxBatchesPerRun {
		var claimed int
		if err := workflow.ExecuteActivity(ctx, RemoteSessionRevokeRetrySweepActivityName).Get(ctx, &claimed); err != nil {
			return fmt.Errorf("sweep remote session revoke retries: %w", err)
		}
		if claimed < remotesessions.RevokeRetryBatchSize {
			return nil
		}
	}
	return nil
}

// RemoteSessionRevokeRetrySweepActivities runs the sweep. A worker without a
// retrier sweeps nothing.
type RemoteSessionRevokeRetrySweepActivities struct {
	// logger records each run that retried anything.
	logger *slog.Logger

	// retrier sends the retries; nil sweeps nothing.
	retrier RemoteSessionRevokeRetrier
}

// NewRemoteSessionRevokeRetrySweepActivities builds the sweep's activities.
// A nil retrier sweeps nothing.
func NewRemoteSessionRevokeRetrySweepActivities(logger *slog.Logger, retrier RemoteSessionRevokeRetrier) *RemoteSessionRevokeRetrySweepActivities {
	return &RemoteSessionRevokeRetrySweepActivities{logger: logger, retrier: retrier}
}

// Sweep retries one batch and reports how many it claimed.
func (a *RemoteSessionRevokeRetrySweepActivities) Sweep(ctx context.Context) (int, error) {
	if a.retrier == nil {
		return 0, nil
	}

	claimed, err := a.retrier.RetryFailedRevocations(ctx)
	if err != nil {
		return claimed, fmt.Errorf("retry failed revocations: %w", err)
	}

	if claimed > 0 {
		a.logger.InfoContext(ctx, "retried failed outbound revocations", attr.SlogValueInt(claimed))
	}

	return claimed, nil
}

func AddRemoteSessionRevokeRetrySweepSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	_, err := createScheduleWithCatchup(ctx, temporalEnv.Client().ScheduleClient(), client.ScheduleOptions{
		CatchupWindow: remoteSessionRevokeRetrySweepCatchupWindow,
		ID:            remoteSessionRevokeRetrySweepScheduleID,
		Spec: client.ScheduleSpec{
			Intervals: []client.ScheduleIntervalSpec{{Every: remoteSessionRevokeRetrySweepInterval}},
		},
		Action: &client.ScheduleWorkflowAction{
			ID:                 remoteSessionRevokeRetrySweepWorkflowID,
			Workflow:           RemoteSessionRevokeRetrySweepWorkflow,
			TaskQueue:          string(temporalEnv.Queue()),
			WorkflowRunTimeout: remoteSessionRevokeRetrySweepRunTimeout,
		},
		Overlap: enums.SCHEDULE_OVERLAP_POLICY_SKIP,
	})
	if err != nil {
		return fmt.Errorf("create remote session revoke retry sweep schedule: %w", err)
	}

	return nil
}
