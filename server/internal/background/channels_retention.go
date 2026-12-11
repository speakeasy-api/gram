package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/channels"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

// channelsRetention is the hourly sweep's schedule and retry policy.
var channelsRetention = hourlyCleanup{
	name:               "channels-retention",
	interval:           hourlyCleanupInterval,
	activityTimeout:    10 * time.Minute,
	maxAttempts:        3,
	retryInterval:      time.Minute,
	backoffCoefficient: 2,
	schedulingMargin:   7 * time.Minute,
}

// channelsRetentionMaxPassesPerAttempt bounds how much backlog one attempt may
// drain. Each pass visits at most channels.DefaultRetention() organizations
// and removes at most its batch per organization.
const channelsRetentionMaxPassesPerAttempt = 20

// channelsRetentionPhaseTimeout bounds the retention phase of an attempt to
// half of channelsRetention.activityTimeout, so a slow sweep or a wait on a
// settings lock always leaves sealing the other half.
const channelsRetentionPhaseTimeout = 5 * time.Minute

// channelsSealingMaxPassesPerAttempt bounds how many plaintext message bodies
// one attempt may seal, with the same per-pass bounds as retention. Sealing is
// a one-off backlog, so the hourly ticks finish whatever an attempt leaves.
const channelsSealingMaxPassesPerAttempt = 20

// ChannelsRetentionWorkflow retires Channels history and stale instances past
// their organization's retention window, then seals message bodies still
// stored in plaintext.
//
// One global hourly sweep, one activity per tick, no per-organization
// schedules and nothing in the request path. The activity's first query
// returns only the organizations that actually have something to retire, so a
// deployment where nobody uses Channels costs one indexed query per tick.
//
// Temporal actions/month per namespace: 720 starts + 720 activities = 1,440
// normally, 2,880 if every tick exhausts all three attempts. Fixed, not scaled
// by organizations, projects or messages. Each preview task queue registers
// its own copy of this schedule and adds the same fixed 1,440.
func ChannelsRetentionWorkflow(ctx workflow.Context) error {
	ctx = workflow.WithActivityOptions(ctx, channelsRetention.activityOptions())
	var a *Activities
	return workflow.ExecuteActivity(ctx, a.CleanupChannelsHistory).Get(ctx, nil)
}

// CleanupChannelsHistory drains the retention backlog in bounded passes, and
// seals message bodies stored in plaintext before bodies were sealed.
//
// Every pass is independently committed and idempotent: the selecting queries
// only return rows that are still eligible, so a retry neither double-counts
// nor re-removes. Each attempt starts with a fresh pass budget for each phase;
// exhausting one is retryable rather than fatal, and the next hourly tick
// picks up whatever is left. Sealing runs even when retention fails or runs
// out of its share of the attempt's time, so one phase's backlog cannot hold
// up the other. A worker without organization encryption skips sealing.
func (a *Activities) CleanupChannelsHistory(ctx context.Context) error {
	retention := channels.DefaultRetention()
	retentionCtx, cancel := context.WithTimeout(ctx, channelsRetentionPhaseTimeout)
	retentionErr := drainChannelsRetention(retentionCtx, func(ctx context.Context, after string) (channels.RetentionResult, error) {
		return channels.RunRetention(ctx, a.db, a.logger, retention, time.Now(), after)
	})
	cancel()
	if a.channelsMessageBodies == nil {
		return retentionErr
	}
	start, err := channels.SealingStart(ctx, a.db)
	if err != nil {
		return errors.Join(retentionErr, fmt.Errorf("start channels message sealing: %w", err))
	}
	sealingErr := drainChannelsSealing(ctx, start, func(ctx context.Context, after string) (channels.SealResult, error) {
		return channels.SealPlaintextMessages(ctx, a.db, a.channelsMessageBodies, a.logger, retention, after)
	})
	return errors.Join(retentionErr, sealingErr)
}

// drainChannelsSealing repeats a bounded sealing pass until no project has
// plaintext another pass can seal, or the attempt's budget runs out. The first
// traversal runs from start to the last project and then wraps once to the
// first, so where the budget runs out differs between attempts and ticks. Each
// pass resumes after the project the previous one stopped at, and a traversal
// starts over only while some pass of it left a project with a full batch.
// Deferred projects, and messages another transaction held, wait for the next
// attempt instead.
func drainChannelsSealing(ctx context.Context, start string, seal func(ctx context.Context, after string) (channels.SealResult, error)) error {
	after, pending, wrapped := start, false, start == ""
	for range channelsSealingMaxPassesPerAttempt {
		result, err := seal(ctx, after)
		if err != nil {
			return fmt.Errorf("seal plaintext channels messages: %w", err)
		}
		pending = pending || result.Pending
		after = result.Next
		if after != "" {
			continue
		}
		if !wrapped {
			wrapped = true
			continue
		}
		if !pending {
			return nil
		}
		pending = false
	}
	return errors.New("channels message sealing per-attempt pass budget exhausted")
}

// drainChannelsRetention repeats a bounded pass until the backlog is clear or
// the attempt's budget runs out. Each pass resumes after the organization the
// previous one stopped at, so a deep backlog in the first organizations cannot
// spend the whole budget while later ones wait.
func drainChannelsRetention(ctx context.Context, sweep func(ctx context.Context, after string) (channels.RetentionResult, error)) error {
	after := ""
	for range channelsRetentionMaxPassesPerAttempt {
		result, err := sweep(ctx, after)
		if err != nil {
			return fmt.Errorf("sweep channels retention: %w", err)
		}
		if !result.Truncated {
			return nil
		}
		after = result.Next
	}
	return errors.New("channels retention per-attempt pass budget exhausted")
}

// AddChannelsRetentionSchedule installs the hourly sweep for this task queue.
func AddChannelsRetentionSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	return channelsRetention.ensureSchedule(ctx, temporalEnv, ChannelsRetentionWorkflow)
}
