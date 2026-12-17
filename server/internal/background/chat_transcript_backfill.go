package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

// The chat transcript backfill seals existing chat messages into encrypted
// transcripts on staff request (see transcriptbackfill). One workflow covers
// every organization of a run and seals transcriptbackfill.Concurrency chunks
// at once, so its load and its duration do not depend on how many organizations
// staff pick. It holds the run's whole state, so there is no table: staff read
// it with a query, and pause, resume or stop it with a signal that takes effect
// between chunks.
//
// Temporal actions/month: per run, 1 start, 1 activity per 50 organizations to
// plan and 1 activity per 1,000 messages, plus about 1 ContinueAsNew per 600
// activities, and 1 query per poll while a staff member has the page open.
// Sealing 40 million messages is about 40,000 actions, once. Scales with:
// messages that exist when staff start a run, never with new ones.
const (
	chatTranscriptBackfillWorkflowName = "ChatTranscriptBackfillWorkflow"
	chatTranscriptBackfillPlanActivity = "PlanChatTranscriptBackfill"
	chatTranscriptBackfillSealActivity = "SealChatTranscriptChunk"
	chatTranscriptBackfillStateQuery   = "state"
	chatTranscriptBackfillControl      = "control"

	// chatTranscriptBackfillPlanOrganizations is how many organizations one
	// plan step covers. A pause takes effect between two of them.
	chatTranscriptBackfillPlanOrganizations = 50

	// chatTranscriptBackfillPlanTimeout covers one index-only scan per project
	// in shadow mode. The largest production project takes a few seconds.
	chatTranscriptBackfillPlanTimeout = 10 * time.Minute

	// chatTranscriptBackfillSealTimeout covers one chunk. The speed limit makes
	// it take 4 seconds, and the database ends a statement after 60.
	chatTranscriptBackfillSealTimeout = 3 * time.Minute

	// chatTranscriptBackfillAttempts is how often a step is tried, over about
	// 30 seconds, before the run sets its slice aside or pauses.
	chatTranscriptBackfillAttempts = 5

	// chatTranscriptBackfillFirstBackoff is the wait before the first retry. It
	// doubles for each one after.
	chatTranscriptBackfillFirstBackoff = 2 * time.Second

	// chatTranscriptBackfillQueryTimeout bounds the wait for one run's state.
	// A query waits for a worker, so without one it would hang the page.
	chatTranscriptBackfillQueryTimeout = 5 * time.Second

	// chatTranscriptBackfillProgressChunks is how many chunks lie between two
	// progress lines in the log: less than 2 minutes at the speed limit, and
	// about 400 lines for all of production.
	chatTranscriptBackfillProgressChunks = 100

	// chatTranscriptNotShadowError marks a chunk that no retry can seal.
	chatTranscriptNotShadowError = "ChatTranscriptProjectNotShadow"

	// chatTranscriptStepFailedError marks a step that failed for any other
	// reason, which its text names. A retry can fix it.
	chatTranscriptStepFailedError = "ChatTranscriptStepFailed"

	// chatTranscriptModeUndecidedError marks a step that could not read a
	// project's rollout flags. A retry can fix it.
	chatTranscriptModeUndecidedError = "ChatTranscriptModeUndecided"
)

// ChatTranscriptBackfillWorkflow advances a run until it has passed every
// message or staff stop it. A slice that keeps failing is set aside while the
// others go on. When only such slices are left, or many fail in a row, the run
// pauses instead of failing, and a resume tries them again.
func ChatTranscriptBackfillWorkflow(ctx workflow.Context, state transcriptbackfill.State) error {
	if err := workflow.SetQueryHandler(ctx, chatTranscriptBackfillStateQuery, func() (transcriptbackfill.State, error) { return state, nil }); err != nil {
		return fmt.Errorf("set chat transcript backfill query handler: %w", err)
	}
	logger := workflow.GetLogger(ctx)
	if state.StartedAt.IsZero() {
		state.StartedAt = workflow.Now(ctx)
		logger.Info("chat transcript backfill started", string(attr.TenantDimensionOrganizationCountKey), len(state.Unplanned))
	}

	// Controls are applied as they arrive, so a query during a chunk already
	// shows the pause that will follow it.
	controls := workflow.GetSignalChannel(ctx, chatTranscriptBackfillControl)
	workflow.Go(ctx, func(ctx workflow.Context) {
		for {
			var control transcriptbackfill.Control
			if !controls.Receive(ctx, &control) {
				return
			}
			state.Apply(control)
			logChatTranscriptBackfill(ctx, &state, "chat transcript backfill was asked to "+string(control.Action))
		}
	})

	for !state.Done() && state.Status != transcriptbackfill.StatusStopping {
		if state.Status == transcriptbackfill.StatusPausing {
			state.Status = transcriptbackfill.StatusPaused
			state.PausedAt = workflow.Now(ctx)
			logChatTranscriptBackfill(ctx, &state, "chat transcript backfill paused")
		}
		if err := workflow.Await(ctx, func() bool { return state.Status != transcriptbackfill.StatusPaused }); err != nil {
			return fmt.Errorf("wait for chat transcript backfill resume: %w", err)
		}
		if state.Status != transcriptbackfill.StatusRunning {
			continue
		}

		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			// A control still in the channel would be lost with this
			// execution.
			var control transcriptbackfill.Control
			for controls.ReceiveAsync(&control) {
				state.Apply(control)
				logChatTranscriptBackfill(ctx, &state, "chat transcript backfill was asked to "+string(control.Action))
			}
			return workflow.NewContinueAsNewError(ctx, ChatTranscriptBackfillWorkflow, state)
		}

		if !state.Planned() {
			err := retryChatTranscriptBackfillStep(ctx, logger, &state, func() error { return planChatTranscriptBackfill(ctx, &state) })
			if ctx.Err() != nil {
				return fmt.Errorf("plan chat transcript backfill: %w", ctx.Err())
			}
			if err != nil {
				logger.Error("chat transcript backfill pauses: a plan step kept failing", string(attr.ErrorMessageKey), err.Error())
				state.PauseFor(chatTranscriptBackfillReason(err))
			}
			if err == nil && state.Planned() {
				logChatTranscriptBackfill(ctx, &state, "chat transcript backfill planned")
			}
			continue
		}

		state.StartClock(workflow.Now(ctx))
		lanes := workflow.NewWaitGroup(ctx)
		for range transcriptbackfill.Concurrency {
			lanes.Add(1)
			workflow.Go(ctx, func(ctx workflow.Context) {
				defer lanes.Done()
				runChatTranscriptBackfillLane(ctx, &state)
			})
		}
		lanes.Wait(ctx)
		if ctx.Err() != nil {
			return fmt.Errorf("advance chat transcript backfill: %w", ctx.Err())
		}
		if !state.Done() && !workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			// The lanes only stop early when the run is asked to or when every
			// slice left has failed.
			state.PauseFor(state.LastError)
		}
	}

	state.FinishedAt = workflow.Now(ctx)
	if state.Done() {
		state.Status = transcriptbackfill.StatusCompleted
		logChatTranscriptBackfill(ctx, &state, "chat transcript backfill completed")
		return nil
	}
	state.Status = transcriptbackfill.StatusStopped
	logChatTranscriptBackfill(ctx, &state, "chat transcript backfill stopped")
	return nil
}

// logChatTranscriptBackfill logs the message with how far the run is.
func logChatTranscriptBackfill(ctx workflow.Context, state *transcriptbackfill.State, message string) {
	workflow.GetLogger(ctx).Info(message,
		string(attr.TranscriptBackfillStatusKey), string(state.Status),
		string(attr.TranscriptBackfillPassedChunksKey), state.Chunks,
		string(attr.TranscriptBackfillRemainingChunksKey), state.ChunksLeft(),
		string(attr.TranscriptBackfillTotalMessagesKey), state.Total,
		string(attr.TranscriptBackfillPassedMessagesKey), state.Passed,
		string(attr.TranscriptBackfillSealedMessagesKey), state.Sealed,
		string(attr.TranscriptBackfillUnsealableMessagesKey), state.Unsealable,
		string(attr.TranscriptBackfillMessagesPerSecondKey), state.Rate(),
	)
}

// runChatTranscriptBackfillLane seals one chunk after another until every slice
// is passed or set aside, the run is asked to pause or stop, or its execution
// must roll over. A lane with nothing to take waits for the chunks in progress
// before it ends, because a resume can arrive until then and needs every lane.
func runChatTranscriptBackfillLane(ctx workflow.Context, state *transcriptbackfill.State) {
	for !workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
		slice := state.Take()
		if slice == nil && state.Idle() {
			return
		}
		if slice == nil {
			if err := workflow.Await(ctx, func() bool { return state.Ready() || state.Idle() }); err != nil {
				return
			}
			continue
		}

		// A chunk whose worker died logged nothing there, so these lines name
		// it too.
		logger := log.With(workflow.GetLogger(ctx),
			string(attr.OrganizationIDKey), state.Organizations[slice.Organization].ID,
			string(attr.ProjectIDKey), slice.ProjectID.String(),
			string(attr.TranscriptBackfillAfterMessageIDKey), slice.After.String(),
			string(attr.TranscriptBackfillUntilMessageIDKey), slice.Until.String(),
		)
		sealed := false
		err := retryChatTranscriptBackfillStep(ctx, logger, state, func() error {
			err := sealChatTranscriptChunk(ctx, state, slice)
			sealed = err == nil
			if err != nil {
				state.Halve(slice)
			}
			return err
		})
		if sealed {
			if state.Chunks%chatTranscriptBackfillProgressChunks == 0 {
				logChatTranscriptBackfill(ctx, state, "chat transcript backfill progress")
			}
			continue
		}
		if err == nil || ctx.Err() != nil {
			state.Return(slice)
			continue
		}

		if hasChatTranscriptErrorType(err, chatTranscriptNotShadowError) {
			logger.Warn("chat transcript backfill skips a project that left shadow mode")
			state.Skip(slice)
			continue
		}
		logger.Error("chat transcript backfill set a slice aside: a chunk kept failing", string(attr.ErrorMessageKey), err.Error())
		state.SetAside(slice, chatTranscriptBackfillReason(err))
	}
}

// retryChatTranscriptBackfillStep tries a step until it succeeds, is out of
// attempts, or the run no longer runs, which returns nil. The workflow retries
// it, not the activity's retry policy, so each retry can seal fewer messages,
// and a pause takes effect after the attempt in progress instead of after the
// last one. Staff pause when the database struggles, which is when chunks fail.
func retryChatTranscriptBackfillStep(ctx workflow.Context, logger log.Logger, state *transcriptbackfill.State, step func() error) error {
	backoff := chatTranscriptBackfillFirstBackoff
	for attempt := 1; ; attempt++ {
		err := step()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || attempt == chatTranscriptBackfillAttempts || hasChatTranscriptErrorType(err, chatTranscriptNotShadowError) {
			return err
		}
		logger.Warn("chat transcript backfill tries a failed step again", string(attr.TranscriptBackfillAttemptKey), attempt, string(attr.ErrorMessageKey), err.Error())

		if _, err := workflow.AwaitWithTimeout(ctx, backoff, func() bool { return state.Status != transcriptbackfill.StatusRunning }); err != nil {
			return fmt.Errorf("wait to retry chat transcript backfill step: %w", err)
		}
		if state.Status != transcriptbackfill.StatusRunning {
			return nil
		}
		backoff *= 2
	}
}

// planChatTranscriptBackfill plans the next organizations once.
func planChatTranscriptBackfill(ctx workflow.Context, state *transcriptbackfill.State) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: chatTranscriptBackfillPlanTimeout, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	next := state.Unplanned[:min(len(state.Unplanned), chatTranscriptBackfillPlanOrganizations)]
	var plan transcriptbackfill.Plan
	if err := workflow.ExecuteActivity(ctx, chatTranscriptBackfillPlanActivity, next).Get(ctx, &plan); err != nil {
		return fmt.Errorf("plan chat transcript backfill: %w", err)
	}
	state.ApplyPlan(plan)
	return nil
}

// sealChatTranscriptChunk seals the next chunk of the slice once.
func sealChatTranscriptChunk(ctx workflow.Context, state *transcriptbackfill.State, slice *transcriptbackfill.Slice) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: chatTranscriptBackfillSealTimeout, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	chunk := transcriptbackfill.Chunk{OrganizationID: state.Organizations[slice.Organization].ID, ProjectID: slice.ProjectID, After: slice.After, Until: slice.Until, Limit: slice.Limit()}
	var page transcriptstore.BackfillPage
	if err := workflow.ExecuteActivity(ctx, chatTranscriptBackfillSealActivity, chunk).Get(ctx, &page); err != nil {
		return fmt.Errorf("seal chat transcript chunk: %w", err)
	}
	state.Advance(slice, page, workflow.Now(ctx))
	return nil
}

// chatTranscriptBackfillReason is what staff read about a step that kept
// failing. The error itself stays in the worker logs.
func chatTranscriptBackfillReason(err error) string {
	if hasChatTranscriptErrorType(err, chatTranscriptModeUndecidedError) {
		return "The rollout flags could not be read. Check that chat-transcript-shadow and chat-transcript-encrypted both exist in PostHog, then resume."
	}
	return "A step failed several times. Check the worker logs, then resume to try it again."
}

func hasChatTranscriptErrorType(err error, errorType string) bool {
	appErr, ok := errors.AsType[*temporal.ApplicationError](err)
	return ok && appErr.Type() == errorType
}

// chatTranscriptBackfillActivities are the steps of a run on the worker, which
// holds the transcript keys and the rollout flags.
type chatTranscriptBackfillActivities struct {
	sealer *transcriptbackfill.Sealer
}

func (a *chatTranscriptBackfillActivities) Plan(ctx context.Context, organizationIDs []string) (transcriptbackfill.Plan, error) {
	plan, err := a.sealer.Plan(ctx, organizationIDs)
	if err != nil {
		return transcriptbackfill.Plan{}, chatTranscriptBackfillActivityError(err)
	}
	return plan, nil
}

func (a *chatTranscriptBackfillActivities) Seal(ctx context.Context, chunk transcriptbackfill.Chunk) (transcriptstore.BackfillPage, error) {
	page, err := a.sealer.Seal(ctx, chunk)
	if err != nil {
		return transcriptstore.BackfillPage{}, chatTranscriptBackfillActivityError(err)
	}
	return page, nil
}

// chatTranscriptBackfillActivityError is the error an activity returns for err:
// its text, and the type the workflow knows it by. Temporal keeps every error
// that a returned one wraps, text included, in the run's history, and the
// workflow logs them. The database's own text can quote a message, so nothing
// is wrapped.
func chatTranscriptBackfillActivityError(err error) error {
	if errors.Is(err, transcriptstore.ErrNotShadow) {
		return temporal.NewNonRetryableApplicationError(err.Error(), chatTranscriptNotShadowError, nil)
	}
	if errors.Is(err, transcriptstore.ErrModeUndecided) {
		return temporal.NewApplicationErrorWithCause(err.Error(), chatTranscriptModeUndecidedError, nil)
	}
	return temporal.NewApplicationErrorWithCause(err.Error(), chatTranscriptStepFailedError, nil)
}

// registerChatTranscriptBackfill registers the workflow and its activities.
func registerChatTranscriptBackfill(w worker.Registry, sealer *transcriptbackfill.Sealer) {
	activities := &chatTranscriptBackfillActivities{sealer: sealer}
	w.RegisterWorkflowWithOptions(ChatTranscriptBackfillWorkflow, workflow.RegisterOptions{Name: chatTranscriptBackfillWorkflowName})
	w.RegisterActivityWithOptions(activities.Plan, activity.RegisterOptions{Name: chatTranscriptBackfillPlanActivity})
	w.RegisterActivityWithOptions(activities.Seal, activity.RegisterOptions{Name: chatTranscriptBackfillSealActivity})
}

// ChatTranscriptBackfillClient starts, reads, pauses, resumes and stops the run.
type ChatTranscriptBackfillClient struct {
	TemporalEnv *tenv.Environment
}

// workflowID is fixed, so Temporal keeps one unfinished run, and the load is
// that of one run. The queue keeps preview environments, which share a
// namespace, apart.
func (c *ChatTranscriptBackfillClient) workflowID() string {
	return fmt.Sprintf("v1:chat-transcript-backfill:%s", c.TemporalEnv.Queue())
}

// Start starts a run over the organizations. It fails with
// transcriptbackfill.ErrActive while another is unfinished.
func (c *ChatTranscriptBackfillClient) Start(ctx context.Context, organizationIDs []string, requestedBy string) error {
	_, err := c.TemporalEnv.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       c.workflowID(),
		TaskQueue:                                string(c.TemporalEnv.Queue()),
		WorkflowIDReusePolicy:                    enums.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, chatTranscriptBackfillWorkflowName, transcriptbackfill.NewState(organizationIDs, requestedBy))
	if _, ok := errors.AsType[*serviceerror.WorkflowExecutionAlreadyStarted](err); ok {
		return transcriptbackfill.ErrActive
	}
	if err != nil {
		return fmt.Errorf("start chat transcript backfill: %w", err)
	}
	return nil
}

// Get returns the latest run, or transcriptbackfill.ErrNotFound. Temporal keeps
// a finished one for the namespace's retention period. A run whose worker does
// not answer is returned without its progress, so staff can still pause it.
func (c *ChatTranscriptBackfillClient) Get(ctx context.Context) (transcriptbackfill.State, error) {
	described, err := c.TemporalEnv.Client().DescribeWorkflowExecution(ctx, c.workflowID(), "")
	if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
		return transcriptbackfill.State{}, transcriptbackfill.ErrNotFound
	}
	if err != nil {
		return transcriptbackfill.State{}, fmt.Errorf("describe chat transcript backfill: %w", err)
	}
	execution := described.GetWorkflowExecutionInfo()

	ctx, cancel := context.WithTimeout(ctx, chatTranscriptBackfillQueryTimeout)
	defer cancel()
	unreachable := transcriptbackfill.NewState(nil, "")
	unreachable.Status = transcriptbackfill.StatusUnreachable
	unreachable.StartedAt = execution.GetStartTime().AsTime()

	answer, err := c.TemporalEnv.Client().QueryWorkflow(ctx, c.workflowID(), execution.GetExecution().GetRunId(), chatTranscriptBackfillStateQuery)
	if err != nil {
		return unreachable, nil
	}
	var state transcriptbackfill.State
	if err := answer.Get(&state); err != nil {
		return unreachable, nil
	}
	if execution.GetStatus() != enums.WORKFLOW_EXECUTION_STATUS_RUNNING && state.Status != transcriptbackfill.StatusCompleted {
		state.Status = transcriptbackfill.StatusStopped
	}
	return state, nil
}

// Control pauses, resumes or stops the unfinished run. It fails with
// transcriptbackfill.ErrNotFound when there is none.
func (c *ChatTranscriptBackfillClient) Control(ctx context.Context, control transcriptbackfill.Control) error {
	err := c.TemporalEnv.Client().SignalWorkflow(ctx, c.workflowID(), "", chatTranscriptBackfillControl, control)
	if _, ok := errors.AsType[*serviceerror.NotFound](err); ok {
		return transcriptbackfill.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("%s chat transcript backfill: %w", control.Action, err)
	}
	return nil
}
