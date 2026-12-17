package background

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	temporallog "go.temporal.io/sdk/log"
	temporalmocks "go.temporal.io/sdk/mocks"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptbackfill"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// transcriptBackfillRun runs the workflow over organizations that each hold one
// slice of the given number of chunks.
type transcriptBackfillRun struct {
	env *testsuite.TestWorkflowEnvironment
	// output is what the workflow logged, one JSON object per line.
	output        *bytes.Buffer
	organizations []string
	planned       [][]string

	mu sync.Mutex
	// sealed records the chunks in the order they finished.
	sealed []transcriptbackfill.Chunk
	// onSeal runs before a chunk returns, and can fail it.
	onSeal func(chunk transcriptbackfill.Chunk) error
}

func newTranscriptBackfillRun(chunksPerOrganization ...int) *transcriptBackfillRun {
	var suite testsuite.WorkflowTestSuite
	var output bytes.Buffer
	suite.SetLogger(temporallog.NewStructuredLogger(slog.New(slog.NewJSONHandler(&output, nil))))
	r := &transcriptBackfillRun{env: suite.NewTestWorkflowEnvironment(), output: &output, onSeal: func(transcriptbackfill.Chunk) error { return nil }}
	left := map[string]int{} // messages
	for i, chunks := range chunksPerOrganization {
		id := fmt.Sprintf("org_%d", i)
		left[id] = chunks * transcriptbackfill.ChunkSize
		r.organizations = append(r.organizations, id)
	}

	r.env.RegisterActivityWithOptions(func(_ context.Context, ids []string) (transcriptbackfill.Plan, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.planned = append(r.planned, ids)
		var plan transcriptbackfill.Plan
		for i, id := range ids {
			messages := int64(left[id])
			plan.Organizations = append(plan.Organizations, transcriptbackfill.Organization{ID: id, Messages: messages})
			if messages > 0 {
				plan.Slices = append(plan.Slices, &transcriptbackfill.Slice{Organization: i, ProjectID: uuid.New(), Left: messages})
			}
		}
		return plan, nil
	}, activity.RegisterOptions{Name: chatTranscriptBackfillPlanActivity})
	r.env.RegisterActivityWithOptions(func(_ context.Context, chunk transcriptbackfill.Chunk) (transcriptstore.BackfillPage, error) {
		if err := r.onSeal(chunk); err != nil {
			return transcriptstore.BackfillPage{}, err
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sealed = append(r.sealed, chunk)
		passed := min(int(chunk.Limit), left[chunk.OrganizationID])
		left[chunk.OrganizationID] -= passed
		return transcriptstore.BackfillPage{After: uuid.New(), Passed: passed, Sealed: passed, More: left[chunk.OrganizationID] > 0}, nil
	}, activity.RegisterOptions{Name: chatTranscriptBackfillSealActivity})
	return r
}

func (r *transcriptBackfillRun) execute() {
	r.env.ExecuteWorkflow(ChatTranscriptBackfillWorkflow, transcriptbackfill.NewState(r.organizations, "staff@example.com"))
}

func (r *transcriptBackfillRun) control(action transcriptbackfill.Action) {
	r.env.SignalWorkflow(chatTranscriptBackfillControl, transcriptbackfill.Control{Action: action, By: "staff@example.com"})
}

func (r *transcriptBackfillRun) sealedChunks() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sealed)
}

func (r *transcriptBackfillRun) state(t *testing.T) transcriptbackfill.State {
	t.Helper()
	answer, err := r.env.QueryWorkflow(chatTranscriptBackfillStateQuery)
	require.NoError(t, err)
	var state transcriptbackfill.State
	require.NoError(t, answer.Get(&state))
	return state
}

func TestChatTranscriptBackfillPassesEveryOrganization(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(2, 0, 7)
	r.execute()
	require.True(t, r.env.IsWorkflowCompleted())
	require.NoError(t, r.env.GetWorkflowError())

	require.Len(t, r.sealed, 9)
	state := r.state(t)
	require.Equal(t, transcriptbackfill.StatusCompleted, state.Status)
	require.EqualValues(t, 9000, state.Total)
	require.EqualValues(t, 9000, state.Sealed)
	require.EqualValues(t, 7000, state.Organizations[2].Passed)
	require.False(t, state.FinishedAt.IsZero())
}

func TestChatTranscriptBackfillPlansManyOrganizationsInSteps(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(make([]int, 2*chatTranscriptBackfillPlanOrganizations+1)...)
	r.execute()
	require.NoError(t, r.env.GetWorkflowError())
	require.Len(t, r.planned, 3)
	require.Len(t, r.state(t).Organizations, len(r.organizations))
}

// However many organizations a run covers, it seals the same number of chunks
// at once, and no two of them are of the same slice.
func TestChatTranscriptBackfillSealsAFixedNumberOfChunksAtOnce(t *testing.T) {
	t.Parallel()
	for _, organizations := range []int{2, 12} {
		t.Run(fmt.Sprint(organizations), func(t *testing.T) {
			t.Parallel()
			chunks := make([]int, organizations)
			for i := range chunks {
				chunks[i] = 3
			}
			r := newTranscriptBackfillRun(chunks...)
			var mu sync.Mutex
			working, most := map[string]int{}, 0
			want := min(organizations, transcriptbackfill.Concurrency)
			full := make(chan struct{})
			r.onSeal = func(chunk transcriptbackfill.Chunk) error {
				mu.Lock()
				working[chunk.OrganizationID]++
				if len(working) > most {
					most = len(working)
					if most == want {
						close(full)
					}
				}
				alone := working[chunk.OrganizationID] == 1
				mu.Unlock()
				<-full
				mu.Lock()
				defer mu.Unlock()
				delete(working, chunk.OrganizationID)
				if !alone {
					return temporal.NewApplicationError("two chunks of a slice at once", "test")
				}
				return nil
			}
			r.execute()
			require.NoError(t, r.env.GetWorkflowError())
			require.Equal(t, transcriptbackfill.StatusCompleted, r.state(t).Status)
			require.Equal(t, want, most)
		})
	}
}

func TestChatTranscriptBackfillPausesBetweenChunksAndResumes(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(3, 3, 3, 3, 3)
	var once sync.Once
	r.onSeal = func(transcriptbackfill.Chunk) error {
		once.Do(func() { r.control(transcriptbackfill.ActionPause) })
		return nil
	}
	r.env.RegisterDelayedCallback(func() {
		state := r.state(t)
		require.Equal(t, transcriptbackfill.StatusPaused, state.Status)
		require.Equal(t, "staff@example.com", state.PausedBy)
		require.LessOrEqual(t, r.sealedChunks(), transcriptbackfill.Concurrency+1, "only the chunks in progress finished")
		r.control(transcriptbackfill.ActionResume)
	}, time.Hour)
	r.execute()

	require.NoError(t, r.env.GetWorkflowError())
	require.Len(t, r.sealed, 15)
	state := r.state(t)
	require.Equal(t, transcriptbackfill.StatusCompleted, state.Status)
	require.Less(t, state.Active, time.Hour, "a pause does not slow the estimate")
}

// A resume can arrive while a chunk is still in progress after the pause. Every
// lane must go on then, not only the one that was still busy.
func TestChatTranscriptBackfillResumesEveryLaneHalfwayIntoAPause(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(3, 3, 3, 3)
	var pause, resume sync.Once
	sealedSoon := func(n int) error {
		deadline := time.After(2 * time.Second)
		poll := time.NewTicker(time.Millisecond)
		defer poll.Stop()
		for r.sealedChunks() < n {
			select {
			case <-poll.C:
			case <-deadline:
				return temporal.NewApplicationError(fmt.Sprintf("the other lanes sealed %d chunks, want %d", r.sealedChunks(), n), "test")
			}
		}
		return nil
	}
	var stuck error
	r.onSeal = func(chunk transcriptbackfill.Chunk) error {
		pause.Do(func() { r.control(transcriptbackfill.ActionPause) })
		if chunk.OrganizationID != "org_0" {
			return nil
		}
		resume.Do(func() {
			stuck = sealedSoon(3)
			r.control(transcriptbackfill.ActionResume)
			stuck = errors.Join(stuck, sealedSoon(9))
		})
		return nil
	}
	r.execute()

	require.NoError(t, r.env.GetWorkflowError())
	require.NoError(t, stuck)
	require.Len(t, r.sealed, 12)
}

func TestChatTranscriptBackfillStopsWhilePaused(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(9)
	var once sync.Once
	r.onSeal = func(transcriptbackfill.Chunk) error {
		once.Do(func() { r.control(transcriptbackfill.ActionPause) })
		return nil
	}
	r.env.RegisterDelayedCallback(func() { r.control(transcriptbackfill.ActionStop) }, time.Hour)
	r.execute()

	require.NoError(t, r.env.GetWorkflowError())
	state := r.state(t)
	require.Equal(t, transcriptbackfill.StatusStopped, state.Status)
	require.False(t, state.FinishedAt.IsZero())
	require.Less(t, len(r.sealed), 9)
}

// One organization that keeps failing does not hold up the others.
func TestChatTranscriptBackfillPassesTheOthersBeforeItPausesForAFailingOne(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(2, 2, 2)
	var mu sync.Mutex
	failing, attempts := true, 0
	r.onSeal = func(chunk transcriptbackfill.Chunk) error {
		mu.Lock()
		defer mu.Unlock()
		if chunk.OrganizationID == "org_1" && failing {
			attempts++
			return errors.New("database is overloaded")
		}
		return nil
	}
	r.env.RegisterDelayedCallback(func() {
		state := r.state(t)
		require.Equal(t, transcriptbackfill.StatusPaused, state.Status)
		require.Empty(t, state.PausedBy)
		require.Contains(t, state.LastError, "failed several times")
		require.NotContains(t, state.LastError, "overloaded", "the cause stays in the logs")
		require.Equal(t, []transcriptbackfill.OrganizationStatus{transcriptbackfill.OrganizationDone, transcriptbackfill.OrganizationFailed, transcriptbackfill.OrganizationDone}, state.OrganizationStatuses())
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, chatTranscriptBackfillAttempts, attempts)
		failing = false
		r.control(transcriptbackfill.ActionResume)
	}, time.Hour)
	r.execute()

	require.NoError(t, r.env.GetWorkflowError())
	require.EqualValues(t, 6*transcriptbackfill.ChunkSize, r.state(t).Passed)
	require.Empty(t, r.state(t).LastError)
}

// When every chunk fails, the run pauses after the first ones instead of
// trying every organization against a struggling database.
func TestChatTranscriptBackfillPausesEarlyWhenEverythingFails(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
	var mu sync.Mutex
	attempts := 0
	r.onSeal = func(transcriptbackfill.Chunk) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		return errors.New("database is down")
	}
	r.env.RegisterDelayedCallback(func() {
		require.Equal(t, transcriptbackfill.StatusPaused, r.state(t).Status)
		mu.Lock()
		defer mu.Unlock()
		require.Less(t, attempts, (transcriptbackfill.Concurrency*2)*chatTranscriptBackfillAttempts)
		r.control(transcriptbackfill.ActionStop)
	}, time.Hour)
	r.execute()
	require.NoError(t, r.env.GetWorkflowError())
}

func TestChatTranscriptBackfillPauseStopsTheRetriesOfAFailingChunk(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(1)
	var mu sync.Mutex
	attempts := 0
	r.onSeal = func(transcriptbackfill.Chunk) error {
		mu.Lock()
		defer mu.Unlock()
		attempts++
		if attempts == 1 {
			r.control(transcriptbackfill.ActionPause)
			return errors.New("database is overloaded")
		}
		return nil
	}
	r.env.RegisterDelayedCallback(func() {
		state := r.state(t)
		require.Equal(t, transcriptbackfill.StatusPaused, state.Status)
		require.Equal(t, "staff@example.com", state.PausedBy)
		require.Empty(t, state.LastError)
		require.Zero(t, r.sealedChunks(), "the failed chunk was not tried again")
		r.control(transcriptbackfill.ActionResume)
	}, time.Hour)
	r.execute()

	require.NoError(t, r.env.GetWorkflowError())
	require.EqualValues(t, transcriptbackfill.ChunkSize, r.state(t).Passed, "the resume sealed the failed chunk")
}

// The database ends a statement after a minute. Messages it cannot seal 1,000 at
// a time in that minute must pass anyway: the same chunk again would fail again,
// also after a resume.
func TestChatTranscriptBackfillPassesMessagesTooSlowForAFullChunk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		most    int32
		resumes int
	}{
		{name: "within the retries of one chunk", most: 250, resumes: 0},
		{name: "a resume goes on from the smaller chunk", most: 10, resumes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTranscriptBackfillRun(2)
			r.onSeal = func(chunk transcriptbackfill.Chunk) error {
				if chunk.Limit > tc.most {
					return errors.New("postgres 57014 query_canceled")
				}
				return nil
			}
			resumes := 0
			r.env.RegisterDelayedCallback(func() {
				if r.env.IsWorkflowCompleted() {
					return
				}
				resumes++
				r.control(transcriptbackfill.ActionResume)
			}, 24*time.Hour)
			r.execute()

			require.NoError(t, r.env.GetWorkflowError())
			require.Equal(t, tc.resumes, resumes)
			state := r.state(t)
			require.Equal(t, transcriptbackfill.StatusCompleted, state.Status)
			require.EqualValues(t, 2*transcriptbackfill.ChunkSize, state.Passed)
			for _, chunk := range r.sealed {
				require.LessOrEqual(t, chunk.Limit, tc.most)
			}
		})
	}
}

func TestChatTranscriptBackfillLogsItsCourse(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(chatTranscriptBackfillProgressChunks + 1)
	failed := false
	r.onSeal = func(transcriptbackfill.Chunk) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if failed {
			return nil
		}
		failed = true
		return errors.New("postgres 55P03 lock_not_available")
	}
	r.execute()
	require.NoError(t, r.env.GetWorkflowError())

	lines := map[string]map[string]any{}
	for line := range bytes.Lines(r.output.Bytes()) {
		var fields map[string]any
		require.NoError(t, json.Unmarshal(line, &fields))
		message, ok := fields["msg"].(string)
		require.True(t, ok)
		lines[message] = fields
	}
	require.Contains(t, lines, "chat transcript backfill started")
	require.Contains(t, lines, "chat transcript backfill planned")

	again := lines["chat transcript backfill tries a failed step again"]
	require.Equal(t, "org_0", again[string(attr.OrganizationIDKey)])
	require.InDelta(t, 1, again[string(attr.TranscriptBackfillAttemptKey)], 0)
	require.Contains(t, again[string(attr.ErrorMessageKey)], "postgres 55P03 lock_not_available")

	progress := lines["chat transcript backfill progress"]
	require.InDelta(t, chatTranscriptBackfillProgressChunks, progress[string(attr.TranscriptBackfillPassedChunksKey)], 0)
	require.InDelta(t, 2, progress[string(attr.TranscriptBackfillRemainingChunksKey)], 0) // the first chunk was halved

	completed := lines["chat transcript backfill completed"]
	require.Equal(t, string(transcriptbackfill.StatusCompleted), completed[string(attr.TranscriptBackfillStatusKey)])
	require.NotContains(t, r.output.String(), "staff@example.com")
}

// maskedError hides the text of the error it wraps, as transcriptstore does.
type maskedError struct{ cause error }

func (maskedError) Error() string   { return "postgres 22P02" }
func (e maskedError) Unwrap() error { return e.cause }

// failingTranscripts cannot seal anything.
type failingTranscripts struct {
	transcriptbackfill.Transcripts
	err error
}

func (f failingTranscripts) Backfill(context.Context, string, uuid.UUID, uuid.UUID, uuid.UUID, int32) (transcriptstore.BackfillPage, error) {
	return transcriptstore.BackfillPage{}, f.err
}

func TestChatTranscriptBackfillKeepsDatabaseTextOutOfTheHistory(t *testing.T) {
	t.Parallel()
	err := maskedError{cause: errors.New("invalid input: the customer's prompt")}
	sealer := transcriptbackfill.NewSealer(testenv.NewLogger(t), testenv.NewTracerProvider(t), nil, failingTranscripts{err: err})
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	activities := &chatTranscriptBackfillActivities{sealer: sealer}
	env.RegisterActivity(activities.Seal)

	// The environment converts the error as the server's history does.
	_, got := env.ExecuteActivity(activities.Seal, transcriptbackfill.Chunk{OrganizationID: "org_0", ProjectID: uuid.New()})
	require.ErrorContains(t, got, "postgres 22P02")
	require.NotContains(t, got.Error(), "customer's prompt")
	for cause := got; cause != nil; cause = errors.Unwrap(cause) {
		require.NotContains(t, cause.Error(), "customer's prompt")
	}
}

func TestChatTranscriptBackfillSkipsAProjectThatLeftShadowMode(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(2, 2)
	var mu sync.Mutex
	attempts := 0
	r.onSeal = func(chunk transcriptbackfill.Chunk) error {
		if chunk.OrganizationID != "org_0" {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		attempts++
		return temporal.NewNonRetryableApplicationError("not shadow", chatTranscriptNotShadowError, nil)
	}
	r.execute()
	require.NoError(t, r.env.GetWorkflowError())
	require.Equal(t, 1, attempts)
	state := r.state(t)
	require.Equal(t, transcriptbackfill.StatusCompleted, state.Status)
	require.Equal(t, transcriptbackfill.OrganizationSkipped, state.OrganizationStatuses()[0])
	require.EqualValues(t, 2000, state.Total)
}

// Staff can fix undecided flags, so the run says which ones to check.
func TestChatTranscriptBackfillNamesTheFlagsItCannotRead(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(1)
	var mu sync.Mutex
	undecided := true
	r.onSeal = func(transcriptbackfill.Chunk) error {
		mu.Lock()
		defer mu.Unlock()
		if undecided {
			return temporal.NewApplicationError("flags undecided", chatTranscriptModeUndecidedError)
		}
		return nil
	}
	r.env.RegisterDelayedCallback(func() {
		require.Equal(t, transcriptbackfill.StatusPaused, r.state(t).Status)
		require.Contains(t, r.state(t).LastError, "both exist in PostHog")
		mu.Lock()
		undecided = false
		mu.Unlock()
		r.control(transcriptbackfill.ActionResume)
	}, time.Hour)
	r.execute()
	require.NoError(t, r.env.GetWorkflowError())
	require.Equal(t, transcriptbackfill.StatusCompleted, r.state(t).Status)
}

func TestChatTranscriptBackfillCarriesItsStateIntoTheNextExecution(t *testing.T) {
	t.Parallel()
	r := newTranscriptBackfillRun(9)
	r.onSeal = func(transcriptbackfill.Chunk) error {
		if r.sealedChunks() == 1 {
			r.env.SetContinueAsNewSuggested(true)
		}
		return nil
	}
	r.execute()

	var next *workflow.ContinueAsNewError
	require.ErrorAs(t, r.env.GetWorkflowError(), &next)
	var state transcriptbackfill.State
	require.NoError(t, converter.GetDefaultDataConverter().FromPayloads(next.Input, &state))
	require.EqualValues(t, len(r.sealed), state.Chunks)
	require.Equal(t, transcriptbackfill.StatusRunning, state.Status)
	require.True(t, state.Planned(), "the next execution does not plan again")
	require.Len(t, state.Slices, 1)
	require.NotEqual(t, uuid.Nil, state.Slices[0].After)
	require.Equal(t, transcriptbackfill.SliceWaiting, state.Slices[0].Status, "no chunk is left in progress")
	require.False(t, state.StartedAt.IsZero())
}

func newTranscriptBackfillClient(t *testing.T) (*temporalmocks.Client, *ChatTranscriptBackfillClient) {
	t.Helper()
	c := &temporalmocks.Client{}
	t.Cleanup(func() { c.AssertExpectations(t) })
	return c, &ChatTranscriptBackfillClient{TemporalEnv: tenv.NewEnvironment(c, "test", "queue")}
}

const transcriptBackfillWorkflowID = "v1:chat-transcript-backfill:queue"

func TestStartChatTranscriptBackfillAllowsOneUnfinishedRun(t *testing.T) {
	t.Parallel()
	c, backfills := newTranscriptBackfillClient(t)
	c.On("ExecuteWorkflow", mock.Anything, mock.MatchedBy(func(o client.StartWorkflowOptions) bool {
		return o.ID == transcriptBackfillWorkflowID && o.WorkflowExecutionErrorWhenAlreadyStarted
	}), chatTranscriptBackfillWorkflowName, mock.Anything).Return(nil, serviceerror.NewWorkflowExecutionAlreadyStarted("started", "", "")).Once()

	require.ErrorIs(t, backfills.Start(t.Context(), []string{"org_example"}, "staff@example.com"), transcriptbackfill.ErrActive)
}

func TestGetChatTranscriptBackfill(t *testing.T) {
	t.Parallel()
	answer := &temporalmocks.Value{}
	answer.On("Get", mock.Anything).Run(func(args mock.Arguments) {
		state, ok := args.Get(0).(*transcriptbackfill.State)
		require.True(t, ok)
		*state = transcriptbackfill.NewState([]string{"org_example"}, "staff@example.com")
	}).Return(nil)
	for _, tc := range []struct {
		name     string
		status   enums.WorkflowExecutionStatus
		queryErr error
		want     transcriptbackfill.Status
	}{
		{name: "running", status: enums.WORKFLOW_EXECUTION_STATUS_RUNNING, queryErr: nil, want: transcriptbackfill.StatusRunning},
		{name: "terminated", status: enums.WORKFLOW_EXECUTION_STATUS_TERMINATED, queryErr: nil, want: transcriptbackfill.StatusStopped},
		{name: "no worker", status: enums.WORKFLOW_EXECUTION_STATUS_RUNNING, queryErr: errors.New("no worker"), want: transcriptbackfill.StatusUnreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, backfills := newTranscriptBackfillClient(t)
			c.On("DescribeWorkflowExecution", mock.Anything, transcriptBackfillWorkflowID, "").Return(&workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{
				Execution: &commonpb.WorkflowExecution{WorkflowId: transcriptBackfillWorkflowID, RunId: "run"}, Status: tc.status,
			}}, nil).Once()
			c.On("QueryWorkflow", mock.Anything, transcriptBackfillWorkflowID, "run", chatTranscriptBackfillStateQuery).Return(answer, tc.queryErr).Once()

			run, err := backfills.Get(t.Context())
			require.NoError(t, err)
			require.Equal(t, tc.want, run.Status)
		})
	}
}

func TestChatTranscriptBackfillClientReportsThatThereIsNoRun(t *testing.T) {
	t.Parallel()
	c, backfills := newTranscriptBackfillClient(t)
	c.On("DescribeWorkflowExecution", mock.Anything, transcriptBackfillWorkflowID, "").Return(nil, serviceerror.NewNotFound("none")).Once()
	_, err := backfills.Get(t.Context())
	require.ErrorIs(t, err, transcriptbackfill.ErrNotFound)

	pause := transcriptbackfill.Control{Action: transcriptbackfill.ActionPause, By: "staff@example.com"}
	c.On("SignalWorkflow", mock.Anything, transcriptBackfillWorkflowID, "", chatTranscriptBackfillControl, pause).Return(serviceerror.NewNotFound("finished")).Once()
	require.ErrorIs(t, backfills.Control(t.Context(), pause), transcriptbackfill.ErrNotFound)
}
