package background

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	backgroundactivities "github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

func TestProcessDeploymentWorkflowUnguardedUsesLegacyCompletionActivity(t *testing.T) {
	t.Parallel()
	testProcessDeploymentWorkflowCompletionActivity(t, false, 0)
}

func TestProcessDeploymentWorkflowGuardedUsesExpectedActiveCompletionActivity(t *testing.T) {
	t.Parallel()
	testProcessDeploymentWorkflowCompletionActivity(t, true, 0)
}

func testProcessDeploymentWorkflowCompletionActivity(t *testing.T, guarded bool, registrationFailures int) {
	t.Helper()

	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(ProcessDeploymentWorkflow)
	env.RegisterWorkflow(ProcessGuardedDeploymentWorkflow)
	env.RegisterWorkflowWithOptions(
		func(workflow.Context, IndexToolsetSweepParams) error { return nil },
		workflow.RegisterOptions{Name: "IndexToolsetSweepWorkflow"},
	)

	projectID := uuid.New()
	deploymentID := uuid.New()
	expectedActiveID := uuid.New()
	var transitionStatuses []string
	guardedCalls := 0

	env.RegisterActivityWithOptions(func(_ context.Context, _ uuid.UUID, _ uuid.UUID, status string) (*backgroundactivities.TransitionDeploymentResult, error) {
		transitionStatuses = append(transitionStatuses, status)
		resultStatus := status
		if status == "completed" {
			resultStatus = "failed"
		}
		return &backgroundactivities.TransitionDeploymentResult{Status: resultStatus, Moved: true}, nil
	}, activity.RegisterOptions{Name: "TransitionDeployment"})
	env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID) error { return nil }, activity.RegisterOptions{Name: "ValidateDeployment"})
	env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID) error { return nil }, activity.RegisterOptions{Name: "ProcessDeployment"})
	env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID) error { return nil }, activity.RegisterOptions{Name: "ProvisionFunctionsAccess"})
	env.RegisterActivityWithOptions(func(context.Context, backgroundactivities.DeployFunctionRunnersRequest) error { return nil }, activity.RegisterOptions{Name: "DeployFunctionRunners"})
	env.RegisterActivityWithOptions(func(_ context.Context, gotProjectID uuid.UUID, gotDeploymentID uuid.UUID, gotExpectedActiveID uuid.UUID) (*backgroundactivities.TransitionDeploymentResult, error) {
		guardedCalls++
		if guardedCalls <= registrationFailures {
			return nil, temporal.NewApplicationError("activity not yet registered on old worker", "ActivityNotRegisteredError")
		}
		require.Equal(t, projectID, gotProjectID)
		require.Equal(t, deploymentID, gotDeploymentID)
		require.Equal(t, expectedActiveID, gotExpectedActiveID)
		return &backgroundactivities.TransitionDeploymentResult{Status: "completed", Moved: true}, nil
	}, activity.RegisterOptions{Name: "CompleteDeploymentWithExpectedActive"})

	params := ProcessDeploymentWorkflowParams{ProjectID: projectID, DeploymentID: deploymentID}
	if guarded {
		params.ExpectedActiveDeploymentID = &expectedActiveID
	}
	if guarded {
		env.ExecuteWorkflow(ProcessGuardedDeploymentWorkflow, params)
	} else {
		env.ExecuteWorkflow(ProcessDeploymentWorkflow, params)
	}

	require.True(t, env.IsWorkflowCompleted())
	require.NoError(t, env.GetWorkflowError())
	var result ProcessDeploymentWorkflowResult
	require.NoError(t, env.GetWorkflowResult(&result))
	if guarded {
		require.Equal(t, "completed", result.Status)
		require.Equal(t, []string{"pending"}, transitionStatuses)
		require.Equal(t, registrationFailures+1, guardedCalls)
	} else {
		require.Equal(t, "failed", result.Status)
		require.Equal(t, []string{"pending", "completed"}, transitionStatuses)
		require.Zero(t, guardedCalls)
	}
}

func TestProcessGuardedDeploymentWorkflowRefusesMissingGuard(t *testing.T) {
	t.Parallel()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(ProcessGuardedDeploymentWorkflow)
	env.ExecuteWorkflow(ProcessGuardedDeploymentWorkflow, ProcessDeploymentWorkflowParams{ProjectID: uuid.New(), DeploymentID: uuid.New()})
	require.True(t, env.IsWorkflowCompleted())
	require.ErrorContains(t, env.GetWorkflowError(), "MissingDeploymentGuard")
}

func TestProcessGuardedDeploymentWorkflowRetriesDuringRollingRegistration(t *testing.T) {
	t.Parallel()
	testProcessDeploymentWorkflowCompletionActivity(t, true, 6)
}

func TestProcessDeploymentWorkflowUnsupportedSourceFailsWithoutRetry(t *testing.T) {
	t.Parallel()
	for _, guarded := range []bool{false, true} {
		t.Run(fmt.Sprintf("guarded=%t", guarded), func(t *testing.T) {
			t.Parallel()
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.RegisterWorkflow(ProcessDeploymentWorkflow)
			env.RegisterWorkflow(ProcessGuardedDeploymentWorkflow)
			var statuses []string
			attempts := 0
			env.RegisterActivityWithOptions(func(_ context.Context, _ uuid.UUID, _ uuid.UUID, status string) (*backgroundactivities.TransitionDeploymentResult, error) {
				statuses = append(statuses, status)
				return &backgroundactivities.TransitionDeploymentResult{Status: status, Moved: true}, nil
			}, activity.RegisterOptions{Name: "TransitionDeployment"})
			env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID) error { return nil }, activity.RegisterOptions{Name: "ValidateDeployment"})
			env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID) error {
				attempts++
				return temporal.NewNonRetryableApplicationError("unsupported catalog source", "unsupported_catalog_source", catalogreader.ErrUnsupportedCatalogSource)
			}, activity.RegisterOptions{Name: "ProcessDeployment"})
			env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID) error { return nil }, activity.RegisterOptions{Name: "ProvisionFunctionsAccess"})
			env.RegisterActivityWithOptions(func(context.Context, backgroundactivities.DeployFunctionRunnersRequest) error { return nil }, activity.RegisterOptions{Name: "DeployFunctionRunners"})
			activationCalls := 0
			env.RegisterActivityWithOptions(func(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (*backgroundactivities.TransitionDeploymentResult, error) {
				activationCalls++
				return &backgroundactivities.TransitionDeploymentResult{Status: "completed", Moved: true}, nil
			}, activity.RegisterOptions{Name: "CompleteDeploymentWithExpectedActive"})
			params := ProcessDeploymentWorkflowParams{ProjectID: uuid.New(), DeploymentID: uuid.New()}
			if guarded {
				expected := uuid.New()
				params.ExpectedActiveDeploymentID = &expected
				env.ExecuteWorkflow(ProcessGuardedDeploymentWorkflow, params)
			} else {
				env.ExecuteWorkflow(ProcessDeploymentWorkflow, params)
			}
			require.True(t, env.IsWorkflowCompleted())
			require.NoError(t, env.GetWorkflowError())
			var result ProcessDeploymentWorkflowResult
			require.NoError(t, env.GetWorkflowResult(&result))
			require.Equal(t, "failed", result.Status)
			require.Equal(t, []string{"pending", "failed"}, statuses)
			require.Equal(t, 1, attempts)
			require.Zero(t, activationCalls)
		})
	}
}

type fakeDeploymentWorkflowRun struct {
	workflowID string
	runID      string
	result     ProcessDeploymentWorkflowResult
	running    bool
}

func (r *fakeDeploymentWorkflowRun) GetID() string    { return r.workflowID }
func (r *fakeDeploymentWorkflowRun) GetRunID() string { return r.runID }
func (r *fakeDeploymentWorkflowRun) Get(_ context.Context, valuePtr any) error {
	if out, ok := valuePtr.(*ProcessDeploymentWorkflowResult); ok && out != nil {
		*out = r.result
	}
	return nil
}

func (r *fakeDeploymentWorkflowRun) GetWithOptions(_ context.Context, valuePtr any, _ client.WorkflowRunGetOptions) error {
	return r.Get(context.Background(), valuePtr)
}

type fakeDeploymentTemporalClient struct {
	client.Client

	mu        sync.Mutex
	keepOpen  bool
	runs      map[string]*fakeDeploymentWorkflowRun
	processed []ProcessDeploymentWorkflowParams
}

func newFakeDeploymentTemporalClient(keepOpen bool) *fakeDeploymentTemporalClient {
	return &fakeDeploymentTemporalClient{
		Client:    nil,
		mu:        sync.Mutex{},
		keepOpen:  keepOpen,
		runs:      make(map[string]*fakeDeploymentWorkflowRun),
		processed: nil,
	}
}

func (c *fakeDeploymentTemporalClient) ExecuteWorkflow(
	_ context.Context,
	options client.StartWorkflowOptions,
	_ any,
	args ...any,
) (client.WorkflowRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, exists := c.runs[options.ID]; exists {
		if existing.running && options.WorkflowIDConflictPolicy == enums.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING {
			return existing, nil
		}
		if !existing.running && options.WorkflowIDReusePolicy == enums.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE_FAILED_ONLY {
			return nil, fmt.Errorf("execute workflow: %w", serviceerror.NewWorkflowExecutionAlreadyStarted("workflow execution already started", "", existing.runID))
		}
	}

	params, _ := args[0].(ProcessDeploymentWorkflowParams)
	c.processed = append(c.processed, params)

	run := &fakeDeploymentWorkflowRun{
		workflowID: options.ID,
		runID:      uuid.NewString(),
		result: ProcessDeploymentWorkflowResult{
			ProjectID:    params.ProjectID,
			DeploymentID: params.DeploymentID,
			Status:       "completed",
		},
		running: c.keepOpen,
	}
	c.runs[options.ID] = run
	return run, nil
}

func TestExecuteProcessDeploymentWorkflow_DistinctWorkflowIDsAcrossProjectsWithSharedKey(t *testing.T) {
	t.Parallel()

	for _, keepOpen := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%t", keepOpen), func(t *testing.T) {
			t.Parallel()

			fakeClient := newFakeDeploymentTemporalClient(keepOpen)
			env := tenv.NewEnvironment(fakeClient, "shared-namespace", "default")

			projectA := uuid.New()
			deploymentA := uuid.New()
			projectB := uuid.New()
			deploymentB := uuid.New()
			sharedKey := "shared-deploy-key"

			runA, err := ExecuteProcessDeploymentWorkflow(t.Context(), env, ProcessDeploymentWorkflowParams{
				ProjectID:                  projectA,
				DeploymentID:               deploymentA,
				IdempotencyKey:             sharedKey,
				ExpectedActiveDeploymentID: nil,
			})
			require.NoError(t, err)

			runB, err := ExecuteProcessDeploymentWorkflow(t.Context(), env, ProcessDeploymentWorkflowParams{
				ProjectID:                  projectB,
				DeploymentID:               deploymentB,
				IdempotencyKey:             sharedKey,
				ExpectedActiveDeploymentID: nil,
			})
			require.NoError(t, err)

			require.NotEqual(t, runA.GetID(), runB.GetID())
			require.Contains(t, runA.GetID(), projectA.String())
			require.Contains(t, runB.GetID(), projectB.String())
			require.NotContains(t, runA.GetID(), sharedKey)
			require.NotContains(t, runB.GetID(), sharedKey)

			var resA, resB ProcessDeploymentWorkflowResult
			require.NoError(t, runA.Get(t.Context(), &resA))
			require.NoError(t, runB.Get(t.Context(), &resB))
			require.Equal(t, deploymentA, resA.DeploymentID)
			require.Equal(t, deploymentB, resB.DeploymentID)
			require.Len(t, fakeClient.processed, 2)
		})
	}
}

func TestExecuteProcessDeploymentWorkflow_DeduplicatesSameProjectDeployment(t *testing.T) {
	t.Parallel()

	fakeClient := newFakeDeploymentTemporalClient(true)
	env := tenv.NewEnvironment(fakeClient, "shared-namespace", "default")

	projectID := uuid.New()
	deploymentID := uuid.New()
	params := ProcessDeploymentWorkflowParams{
		ProjectID:                  projectID,
		DeploymentID:               deploymentID,
		IdempotencyKey:             "same-project-key",
		ExpectedActiveDeploymentID: nil,
	}

	first, err := ExecuteProcessDeploymentWorkflow(t.Context(), env, params)
	require.NoError(t, err)

	second, err := ExecuteProcessDeploymentWorkflow(t.Context(), env, params)
	require.NoError(t, err)

	require.Equal(t, first.GetID(), second.GetID())
	require.Equal(t, first.GetRunID(), second.GetRunID())
	require.Len(t, fakeClient.processed, 1)
}

func TestExecuteProcessDeploymentWorkflow_RejectsMissingIdentifiers(t *testing.T) {
	t.Parallel()

	env := tenv.NewEnvironment(newFakeDeploymentTemporalClient(false), "shared-namespace", "default")

	_, err := ExecuteProcessDeploymentWorkflow(t.Context(), nil, ProcessDeploymentWorkflowParams{
		ProjectID:    uuid.New(),
		DeploymentID: uuid.New(),
	})
	require.ErrorIs(t, err, tenv.ErrNotConfigured)

	_, err = ExecuteProcessDeploymentWorkflow(t.Context(), env, ProcessDeploymentWorkflowParams{
		ProjectID:    uuid.Nil,
		DeploymentID: uuid.New(),
	})
	require.ErrorContains(t, err, "project id is required")

	_, err = ExecuteProcessDeploymentWorkflow(t.Context(), env, ProcessDeploymentWorkflowParams{
		ProjectID:    uuid.New(),
		DeploymentID: uuid.Nil,
	})
	require.ErrorContains(t, err, "deployment id is required")
}
