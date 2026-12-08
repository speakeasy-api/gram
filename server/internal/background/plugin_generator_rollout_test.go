package background

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	bgactivities "github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func registerPluginRolloutRepairNoop(env *testsuite.TestWorkflowEnvironment) {
	env.RegisterActivityWithOptions(
		func(context.Context) error { return nil },
		activity.RegisterOptions{Name: "RepairOrphanedAPIKeyCreators"},
	)
}

// When continue-as-new fires mid-sweep, the workflow must carry the pagination
// cursor (and running tallies) into the next run. Otherwise a large rollout
// restarts at the first page every time and never advances past the point where
// continue-as-new gets suggested.
func TestPluginGeneratorRolloutWorkflow_ContinueAsNewCarriesPaginationCursor(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	metrics := newPublishOutcomeMetrics()
	suite.SetMetricsHandler(metrics)
	env := suite.NewTestWorkflowEnvironment()
	registerPluginRolloutRepairNoop(env)

	id1 := uuid.New()
	id2 := uuid.New()

	listCallCount := 0
	env.RegisterActivityWithOptions(
		func(_ context.Context, input bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			listCallCount++
			require.Equal(t, 1, listCallCount, "should continue-as-new before a second page is listed")
			require.Nil(t, input.AfterProjectID)
			// Suggest continue-as-new so the next loop iteration bails out after
			// this full page is processed.
			env.SetContinueAsNewSuggested(true)
			return &bgactivities.ListPluginPublishCandidatesResult{
				Candidates: []bgactivities.PluginPublishCandidate{
					{ProjectID: id1, CreatedByUserID: "user_1"},
					{ProjectID: id2, CreatedByUserID: "user_2"},
				},
			}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)

	env.RegisterActivityWithOptions(
		func(_ context.Context, _ plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
			return &plugins.PublishProjectResult{RepoURL: "https://example.com/repo", Skipped: false}, nil
		},
		activity.RegisterOptions{Name: "PublishPluginProject"},
	)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      2,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: nil,
		Carried:        PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Failed: 0},
	})

	require.True(t, env.IsWorkflowCompleted())

	var continueAsNewErr *workflow.ContinueAsNewError
	require.ErrorAs(t, env.GetWorkflowError(), &continueAsNewErr)
	require.Equal(t, "PluginGeneratorRolloutWorkflow", continueAsNewErr.WorkflowType.Name)

	var nextInput PluginGeneratorRolloutInput
	require.NoError(t, converter.GetDefaultDataConverter().FromPayloads(continueAsNewErr.Input, &nextInput))

	require.NotNil(t, nextInput.AfterProjectID)
	require.Equal(t, id2, *nextInput.AfterProjectID, "cursor must advance to the last project of the processed page")
	require.Equal(t, PluginGeneratorRolloutResult{Scanned: 2, Published: 2, Skipped: 0, Failed: 0}, nextInput.Carried)
	require.Equal(t, map[string]int64{"published": 2}, metrics.counts.values, "count each project once, not the rollout or continuation")
}

// A continued run is started with the carried cursor and tallies. It must
// resume listing from that cursor and fold the carried counts into its result.
func TestPluginGeneratorRolloutWorkflow_ResumesFromCarriedCursor(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	registerPluginRolloutRepairNoop(env)

	resumeFrom := uuid.New()
	next := uuid.New()

	env.RegisterActivityWithOptions(
		func(_ context.Context, input bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			require.NotNil(t, input.AfterProjectID)
			require.Equal(t, resumeFrom, *input.AfterProjectID, "must resume from the carried cursor")
			// A partial page (len < batchSize) ends the sweep.
			return &bgactivities.ListPluginPublishCandidatesResult{
				Candidates: []bgactivities.PluginPublishCandidate{
					{ProjectID: next, CreatedByUserID: "user_3"},
				},
			}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)

	env.RegisterActivityWithOptions(
		func(_ context.Context, _ plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
			return &plugins.PublishProjectResult{RepoURL: "https://example.com/repo", Skipped: false}, nil
		},
		activity.RegisterOptions{Name: "PublishPluginProject"},
	)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      2,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: &resumeFrom,
		Carried:        PluginGeneratorRolloutResult{Scanned: 10, Published: 3, Skipped: 5, Failed: 2},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	var result PluginGeneratorRolloutResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, PluginGeneratorRolloutResult{Scanned: 11, Published: 4, Skipped: 5, Failed: 2}, result)
}

func TestPluginGeneratorRolloutWorkflow_SkipsPlaceholderActor(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	registerPluginRolloutRepairNoop(env)

	placeholder := uuid.New()
	realUser := uuid.New()
	published := 0

	env.RegisterActivityWithOptions(
		func(_ context.Context, _ bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			return &bgactivities.ListPluginPublishCandidatesResult{
				Candidates: []bgactivities.PluginPublishCandidate{
					{ProjectID: placeholder, CreatedByUserID: "system"},
					{ProjectID: realUser, CreatedByUserID: "user_3"},
				},
			}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)

	env.RegisterActivityWithOptions(
		func(_ context.Context, input plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
			require.NotEqual(t, "system", input.CreatedByUserID)
			require.Equal(t, realUser, input.ProjectID)
			published++
			return &plugins.PublishProjectResult{RepoURL: "https://example.com/repo", Skipped: false}, nil
		},
		activity.RegisterOptions{Name: "PublishPluginProject"},
	)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      10,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: nil,
		Carried:        PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Conflicted: 0, Failed: 0},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	var result PluginGeneratorRolloutResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, 1, published)
	require.Equal(t, PluginGeneratorRolloutResult{Scanned: 2, Published: 1, Skipped: 1, Conflicted: 0, Failed: 0}, result)
}

// A candidate whose organization was disabled after the sweep listed it is
// refused once and counted as rejected, not retried or counted as a failure.
func TestPluginGeneratorRolloutWorkflow_CountsDisabledOrganizationAsRejected(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	registerPluginRolloutRepairNoop(env)

	env.RegisterActivityWithOptions(
		func(_ context.Context, _ bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			return &bgactivities.ListPluginPublishCandidatesResult{
				Candidates: []bgactivities.PluginPublishCandidate{{ProjectID: uuid.New(), CreatedByUserID: "user_1"}},
			}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)

	client := &rejectingPublishClient{mu: sync.Mutex{}, calls: 0, err: errDisabledOrganization}
	var a Activities
	a.pluginPublisher = bgactivities.NewPluginPublisher(testenv.NewLogger(t), nil, client)
	env.RegisterActivity(a.PublishPluginProject)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      10,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: nil,
		Carried:        PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Conflicted: 0, Rejected: 0, Failed: 0},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	var result PluginGeneratorRolloutResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, PluginGeneratorRolloutResult{Scanned: 1, Published: 0, Skipped: 0, Conflicted: 0, Rejected: 1, Failed: 0}, result)
	require.Equal(t, 1, client.calls, "a disabled organization's publish must not be retried")
}

// A candidate whose plugin has a server with no usable address is refused
// once and counted as rejected, not retried or counted as a failure.
func TestPluginGeneratorRolloutWorkflow_CountsUnresolvedServerAddressAsRejected(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	registerPluginRolloutRepairNoop(env)

	env.RegisterActivityWithOptions(
		func(_ context.Context, _ bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			return &bgactivities.ListPluginPublishCandidatesResult{
				Candidates: []bgactivities.PluginPublishCandidate{{ProjectID: uuid.New(), CreatedByUserID: "user_1"}},
			}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)

	client := &rejectingPublishClient{mu: sync.Mutex{}, calls: 0, err: errUnresolvedServerAddress}
	var a Activities
	a.pluginPublisher = bgactivities.NewPluginPublisher(testenv.NewLogger(t), nil, client)
	env.RegisterActivity(a.PublishPluginProject)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      10,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: nil,
		Carried:        PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Conflicted: 0, Rejected: 0, Failed: 0},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())

	var result PluginGeneratorRolloutResult
	require.NoError(t, env.GetWorkflowResult(&result))
	require.Equal(t, PluginGeneratorRolloutResult{Scanned: 1, Published: 0, Skipped: 0, Conflicted: 0, Rejected: 1, Failed: 0}, result)
	require.Equal(t, 1, client.calls, "a publish with an unresolved server address must not be retried")
}

func TestPluginGeneratorRolloutWorkflow_RepairsOnceOnFreshRun(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()

	repairs := 0
	env.RegisterActivityWithOptions(
		func(context.Context) error {
			repairs++
			return nil
		},
		activity.RegisterOptions{Name: "RepairOrphanedAPIKeyCreators"},
	)
	env.RegisterActivityWithOptions(
		func(_ context.Context, _ bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			return &bgactivities.ListPluginPublishCandidatesResult{Candidates: nil}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)
	env.RegisterActivityWithOptions(
		func(_ context.Context, _ plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
			t.Fatal("publish should not run when there are no candidates")
			return nil, nil
		},
		activity.RegisterOptions{Name: "PublishPluginProject"},
	)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      10,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: nil,
		Carried:        PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Conflicted: 0, Failed: 0},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	require.Equal(t, 1, repairs)
}

func TestPluginGeneratorRolloutWorkflow_SkipsRepairOnPreVersionReplay(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.OnGetVersion(pluginGeneratorRolloutRepairChangeID, workflow.DefaultVersion, pluginGeneratorRolloutRepairVersion).Return(workflow.DefaultVersion)

	env.RegisterActivityWithOptions(
		func(context.Context) error {
			t.Fatal("repair must not run when GetVersion returns DefaultVersion")
			return nil
		},
		activity.RegisterOptions{Name: "RepairOrphanedAPIKeyCreators"},
	)
	env.RegisterActivityWithOptions(
		func(_ context.Context, _ bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			return &bgactivities.ListPluginPublishCandidatesResult{Candidates: nil}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)
	env.RegisterActivityWithOptions(
		func(_ context.Context, _ plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
			t.Fatal("publish should not run when there are no candidates")
			return nil, nil
		},
		activity.RegisterOptions{Name: "PublishPluginProject"},
	)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      10,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: nil,
		Carried:        PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Conflicted: 0, Failed: 0},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
}

func TestPluginGeneratorRolloutWorkflow_SkipsRepairOnContinuedRun(t *testing.T) {
	t.Parallel()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()

	resumeFrom := uuid.New()
	env.RegisterActivityWithOptions(
		func(context.Context) error {
			t.Fatal("repair must not rerun after continue-as-new")
			return nil
		},
		activity.RegisterOptions{Name: "RepairOrphanedAPIKeyCreators"},
	)
	env.RegisterActivityWithOptions(
		func(_ context.Context, _ bgactivities.ListPluginPublishCandidatesInput) (*bgactivities.ListPluginPublishCandidatesResult, error) {
			return &bgactivities.ListPluginPublishCandidatesResult{Candidates: nil}, nil
		},
		activity.RegisterOptions{Name: "ListPluginPublishCandidates"},
	)
	env.RegisterActivityWithOptions(
		func(_ context.Context, _ plugins.PublishProjectInput) (*plugins.PublishProjectResult, error) {
			t.Fatal("publish should not run when there are no candidates")
			return nil, nil
		},
		activity.RegisterOptions{Name: "PublishPluginProject"},
	)

	env.ExecuteWorkflow(PluginGeneratorRolloutWorkflow, PluginGeneratorRolloutInput{
		BatchSize:      10,
		CommitMessage:  "Update plugin packages",
		AfterProjectID: &resumeFrom,
		Carried:        PluginGeneratorRolloutResult{Scanned: 10, Published: 3, Skipped: 5, Conflicted: 0, Failed: 2},
	})

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
}
