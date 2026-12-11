package background

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	temporalmocks "go.temporal.io/sdk/mocks"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/speakeasy-api/gram/server/internal/channels"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

func TestChannelsRetentionWorkflow(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			// Match other workflow tests: race instrumentation can delay the first yield.
			env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: 5 * time.Second})
			calls := 0
			env.RegisterActivityWithOptions(func(context.Context) error {
				calls++
				if fail {
					return errors.New("database unavailable")
				}
				return nil
			}, activity.RegisterOptions{Name: "CleanupChannelsHistory"})
			env.ExecuteWorkflow(ChannelsRetentionWorkflow)
			require.True(t, env.IsWorkflowCompleted())
			if fail {
				require.Error(t, env.GetWorkflowError())
				require.Equal(t, channelsRetention.maxAttempts, calls, "a failing sweep must use its whole retry budget")
			} else {
				require.NoError(t, env.GetWorkflowError())
				require.Equal(t, 1, calls, "a healthy sweep is one activity per tick")
			}
		})
	}
}

// TestDrainChannelsRetention verifies the bounded pass behavior of one attempt.
func TestDrainChannelsRetention(t *testing.T) {
	t.Parallel()
	t.Run("stops as soon as the backlog is clear", func(t *testing.T) {
		t.Parallel()
		passes := 0
		require.NoError(t, drainChannelsRetention(t.Context(), func(context.Context, string) (channels.RetentionResult, error) {
			passes++
			return channels.RetentionResult{Organizations: 1, Messages: 3, Instances: 0, Truncated: false, Next: ""}, nil
		}))
		require.Equal(t, 1, passes)
	})

	t.Run("repeats while a pass reports it was truncated", func(t *testing.T) {
		t.Parallel()
		passes := 0
		require.NoError(t, drainChannelsRetention(t.Context(), func(context.Context, string) (channels.RetentionResult, error) {
			passes++
			return channels.RetentionResult{Organizations: 1, Messages: 500, Instances: 0, Truncated: passes < 4, Next: ""}, nil
		}))
		require.Equal(t, 4, passes)
	})

	t.Run("each pass resumes where the previous one stopped", func(t *testing.T) {
		t.Parallel()
		var starts []string
		require.NoError(t, drainChannelsRetention(t.Context(), func(_ context.Context, after string) (channels.RetentionResult, error) {
			starts = append(starts, after)
			next := map[string]string{"": "org_b", "org_b": ""}[after]
			return channels.RetentionResult{Organizations: 1, Messages: 500, Instances: 0, Truncated: len(starts) < 3, Next: next}, nil
		}))
		require.Equal(t, []string{"", "org_b", ""}, starts)
	})

	t.Run("exhausting the budget is retryable, not silent", func(t *testing.T) {
		t.Parallel()
		passes := 0
		err := drainChannelsRetention(t.Context(), func(context.Context, string) (channels.RetentionResult, error) {
			passes++
			return channels.RetentionResult{Organizations: 1, Messages: 500, Instances: 0, Truncated: true, Next: ""}, nil
		})
		require.ErrorContains(t, err, "budget exhausted")
		require.Equal(t, channelsRetentionMaxPassesPerAttempt, passes, "the budget must bound one attempt")
	})

	t.Run("a failing pass stops immediately", func(t *testing.T) {
		t.Parallel()
		failure := errors.New("database unavailable")
		passes := 0
		err := drainChannelsRetention(t.Context(), func(context.Context, string) (channels.RetentionResult, error) {
			passes++
			return channels.RetentionResult{Organizations: 0, Messages: 0, Instances: 0, Truncated: false, Next: ""}, failure
		})
		require.ErrorIs(t, err, failure)
		require.Equal(t, 1, passes)
	})
}

// TestDrainChannelsSealing verifies the bounded pass behavior of one sealing
// attempt.
func TestDrainChannelsSealing(t *testing.T) {
	t.Parallel()
	t.Run("each pass resumes where the previous one stopped", func(t *testing.T) {
		t.Parallel()
		var starts []string
		require.NoError(t, drainChannelsSealing(t.Context(), "", func(_ context.Context, after string) (channels.SealResult, error) {
			starts = append(starts, after)
			next := map[string]string{"": "org_b", "org_b": ""}[after]
			return channels.SealResult{Projects: 1, Messages: 10, Pending: false, Deferred: 0, Next: next}, nil
		}))
		require.Equal(t, []string{"", "org_b"}, starts)
	})

	t.Run("a full batch on an earlier page is revisited", func(t *testing.T) {
		t.Parallel()
		var starts []string
		require.NoError(t, drainChannelsSealing(t.Context(), "", func(_ context.Context, after string) (channels.SealResult, error) {
			starts = append(starts, after)
			next := map[string]string{"": "org_b", "org_b": ""}[after]
			pending := len(starts) == 1
			return channels.SealResult{Projects: 1, Messages: 500, Pending: pending, Deferred: 0, Next: next}, nil
		}))
		require.Equal(t, []string{"", "org_b", "", "org_b"}, starts)
	})

	t.Run("a deferred project waits for the next tick", func(t *testing.T) {
		t.Parallel()
		passes := 0
		require.NoError(t, drainChannelsSealing(t.Context(), "", func(context.Context, string) (channels.SealResult, error) {
			passes++
			return channels.SealResult{Projects: 1, Messages: 0, Pending: false, Deferred: 1, Next: ""}, nil
		}))
		require.Equal(t, 1, passes)
	})

	t.Run("exhausting the budget is retryable, not silent", func(t *testing.T) {
		t.Parallel()
		passes := 0
		err := drainChannelsSealing(t.Context(), "", func(context.Context, string) (channels.SealResult, error) {
			passes++
			return channels.SealResult{Projects: 1, Messages: 500, Pending: true, Deferred: 0, Next: ""}, nil
		})
		require.ErrorContains(t, err, "budget exhausted")
		require.Equal(t, channelsSealingMaxPassesPerAttempt, passes, "the budget must bound one attempt")
	})

	t.Run("a traversal from a random start wraps once to the first project", func(t *testing.T) {
		t.Parallel()
		var starts []string
		require.NoError(t, drainChannelsSealing(t.Context(), "org_b", func(_ context.Context, after string) (channels.SealResult, error) {
			starts = append(starts, after)
			next := map[string]string{"": "org_b", "org_b": ""}[after]
			return channels.SealResult{Projects: 1, Messages: 10, Pending: false, Deferred: 0, Next: next}, nil
		}))
		require.Equal(t, []string{"org_b", "", "org_b"}, starts)
	})

	t.Run("projects after a prefix that keeps failing are reached from a later start", func(t *testing.T) {
		t.Parallel()
		// One project per pass, keyed p00 to p29. The first 25 always fail, more
		// than one attempt's budget, and the rest are healthy.
		const projects, failing = 30, 25
		name := func(i int) string { return fmt.Sprintf("p%02d", i) }
		sealAll := func(start string) []string {
			var sealed []string
			_ = drainChannelsSealing(t.Context(), start, func(_ context.Context, after string) (channels.SealResult, error) {
				i := 0
				if after != "" {
					_, _ = fmt.Sscanf(after, "p%d", &i)
					i++
				}
				next := ""
				if i < projects-1 {
					next = name(i)
				}
				if i < failing {
					return channels.SealResult{Projects: 1, Messages: 0, Pending: false, Deferred: 1, Next: next}, nil
				}
				sealed = append(sealed, name(i))
				return channels.SealResult{Projects: 1, Messages: 10, Pending: false, Deferred: 0, Next: next}, nil
			})
			return sealed
		}
		require.Empty(t, sealAll(""), "from the first project the failing prefix uses the whole budget")
		require.Equal(t, []string{"p25", "p26", "p27", "p28", "p29"}, sealAll(name(failing-2)))
	})

	t.Run("a failing pass stops immediately", func(t *testing.T) {
		t.Parallel()
		failure := errors.New("database unavailable")
		passes := 0
		err := drainChannelsSealing(t.Context(), "", func(context.Context, string) (channels.SealResult, error) {
			passes++
			return channels.SealResult{Projects: 0, Messages: 0, Pending: false, Deferred: 0, Next: ""}, failure
		})
		require.ErrorIs(t, err, failure)
		require.Equal(t, 1, passes)
	})
}

// TestChannelsRetentionPhaseLeavesTimeForSealing pins the retention phase to
// at most half of an attempt, so sealing always has the rest.
func TestChannelsRetentionPhaseLeavesTimeForSealing(t *testing.T) {
	t.Parallel()
	require.LessOrEqual(t, 2*channelsRetentionPhaseTimeout, channelsRetention.activityTimeout)
}

// TestChannelsRetentionRunTimeout pins the run timeout against the retry
// budget, so raising the attempt count or the activity timeout cannot leave a
// run that times out mid-retry.
func TestChannelsRetentionRunTimeout(t *testing.T) {
	t.Parallel()
	// 3 attempts x 10m, plus 1m and 2m of backoff, plus 7m of margin.
	require.Equal(t, 40*time.Minute, channelsRetention.runTimeout())
	require.Greater(t, channelsRetention.runTimeout(), time.Duration(channelsRetention.maxAttempts)*channelsRetention.activityTimeout)
	require.Less(t, channelsRetention.runTimeout(), 2*hourlyCleanupInterval,
		"a run must finish well inside its own interval so SKIP overlap does not starve the sweep")
}

// TestChannelsRetentionCostLine pins the published cost estimate: one start
// and one activity per hour per namespace, fixed rather than per organization.
func TestChannelsRetentionCostLine(t *testing.T) {
	t.Parallel()
	ticksPerMonth := int((30 * 24 * time.Hour) / hourlyCleanupInterval)
	require.Equal(t, 720, ticksPerMonth)
	require.LessOrEqual(t, ticksPerMonth*2, 2000, "the hourly sweep must stay a four-figure monthly cost")
	require.GreaterOrEqual(t, hourlyCleanupInterval, 5*time.Minute,
		"schedules under five minutes are not permitted")
}

func TestChannelsRetentionSchedule(t *testing.T) {
	t.Parallel()
	failure := errors.New("unavailable")
	for _, tc := range []struct {
		name                 string
		createErr, updateErr error
	}{
		{name: "create", createErr: nil, updateErr: nil},
		{name: "existing", createErr: temporal.ErrScheduleAlreadyRunning, updateErr: nil},
		{name: "create failure", createErr: failure, updateErr: nil},
		{name: "update failure", createErr: temporal.ErrScheduleAlreadyRunning, updateErr: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &temporalmocks.Client{}
			sc := &temporalmocks.ScheduleClient{}
			handle := &temporalmocks.ScheduleHandle{}
			env := tenv.NewEnvironment(c, "test", "channels-test")
			id := "v1:channels-retention:channels-test"
			c.On("ScheduleClient").Return(sc).Once()
			sc.On("Create", mock.Anything, mock.MatchedBy(func(options client.ScheduleOptions) bool {
				require.Equal(t, id, options.ID, "the schedule ID must name the task queue so a preview owns its own copy")
				require.Equal(t, hourlyCleanupInterval-time.Second, options.CatchupWindow)
				require.Equal(t, hourlyCleanupInterval, options.Spec.Intervals[0].Every)
				action, ok := options.Action.(*client.ScheduleWorkflowAction)
				require.True(t, ok)
				require.Equal(t, channelsRetention.runTimeout(), action.WorkflowRunTimeout)
				require.Equal(t, "channels-test", action.TaskQueue)
				return true
			})).Return(nil, tc.createErr).Once()
			if errors.Is(tc.createErr, temporal.ErrScheduleAlreadyRunning) {
				sc.On("GetHandle", mock.Anything, id).Return(handle).Once()
				handle.On("Update", mock.Anything, mock.MatchedBy(func(options client.ScheduleUpdateOptions) bool {
					state := &client.ScheduleState{Paused: true, Note: "operator pause", LimitedActions: false, RemainingActions: 0}
					spec := &client.ScheduleSpec{Intervals: []client.ScheduleIntervalSpec{{Every: hourlyCleanupInterval, Offset: 0}}}
					update, err := options.DoUpdate(client.ScheduleUpdateInput{Description: client.ScheduleDescription{Schedule: client.Schedule{
						Action: &client.ScheduleWorkflowAction{TaskQueue: "channels-test", WorkflowRunTimeout: 35 * time.Minute},
						Policy: &client.SchedulePolicies{CatchupWindow: 24 * time.Hour},
						State:  state, Spec: spec,
					}}})
					require.NoError(t, err)
					action, ok := update.Schedule.Action.(*client.ScheduleWorkflowAction)
					require.True(t, ok)
					require.Equal(t, channelsRetention.runTimeout(), action.WorkflowRunTimeout)
					require.Equal(t, hourlyCleanupInterval-time.Second, update.Schedule.Policy.CatchupWindow)
					require.Equal(t, state, update.Schedule.State, "an operator pause must survive reconciliation")
					require.Equal(t, spec, update.Schedule.Spec)

					// A later startup must not rewrite an already reconciled schedule.
					unchanged := *update.Schedule
					update, err = options.DoUpdate(client.ScheduleUpdateInput{Description: client.ScheduleDescription{Schedule: unchanged}})
					require.Nil(t, update)
					require.ErrorIs(t, err, temporal.ErrSkipScheduleUpdate)
					require.Equal(t, state, unchanged.State)

					// A preview worker must never steal the shared schedule.
					update, err = options.DoUpdate(client.ScheduleUpdateInput{Description: client.ScheduleDescription{Schedule: client.Schedule{
						Action: &client.ScheduleWorkflowAction{TaskQueue: "other-queue"},
					}}})
					require.Nil(t, update)
					require.ErrorContains(t, err, "owned by another task queue")
					return true
				})).Return(tc.updateErr).Once()
			}
			err := AddChannelsRetentionSchedule(t.Context(), env)
			if errors.Is(tc.createErr, failure) || errors.Is(tc.updateErr, failure) {
				require.ErrorIs(t, err, failure)
			} else {
				require.NoError(t, err)
			}
			c.AssertExpectations(t)
			sc.AssertExpectations(t)
			handle.AssertExpectations(t)
		})
	}
}
