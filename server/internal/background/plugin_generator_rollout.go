package background

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	bgactivities "github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
)

const (
	pluginGeneratorRolloutScheduleID = "v1:plugin-generator-rollout-schedule"
	pluginGeneratorRolloutWorkflowID = pluginGeneratorRolloutScheduleID + "/scheduled"
	// This sweep is the safety net, not the primary trigger: plugin and plugin
	// membership changes signal a per-project publish directly (see
	// plugin_publish.go), so the cadence here only bounds how long a change with
	// no per-project signal takes to propagate — a hooks generator-version bump
	// or a hooks rollout pin change in the admin dashboard, which applies to
	// every project of one or all organizations at once. It is also how long a
	// rollout pin change waits to reach customers. At 10s this workflow
	// dominated the Temporal action bill for work that was a no-op on almost
	// every tick.
	//
	// The fingerprint check keeps unchanged projects from doing any GitHub/key
	// work, so each tick is cheap apart from the per-project scan (resolve +
	// in-memory generate + fingerprint compare). SKIP overlap (below) gives us
	// the "trigger every interval unless one is already running" behaviour
	// without a separate triggering workflow: a run that outlasts the interval
	// just defers the next tick.
	pluginGeneratorRolloutInterval = 1 * time.Hour

	// Allow lateness up to one interval minus 1s; skip older missed ticks.
	pluginGeneratorRolloutCatchupWindow = pluginGeneratorRolloutInterval - time.Second

	pluginGeneratorRolloutDefaultBatchSize = int32(100)
	pluginGeneratorRolloutConcurrency      = 5

	// pluginGeneratorRolloutRepairChangeID versions the orphaned-key repair
	// activity that now runs at the start of a fresh sweep. In-flight
	// executions started before this change have ListPluginPublishCandidates
	// as their first recorded command; GetVersion returns DefaultVersion on
	// those replays so they keep that sequence.
	pluginGeneratorRolloutRepairChangeID = "plugin-rollout-repair-orphaned-creators"

	// pluginGeneratorRolloutRepairVersion is the current command sequence:
	// repair once on a fresh sweep, then list candidates.
	pluginGeneratorRolloutRepairVersion = 1
)

type PluginGeneratorRolloutInput struct {
	BatchSize     int32
	CommitMessage string

	// AfterProjectID and Carried hold the pagination cursor and running tallies
	// that survive a continue-as-new. They are zero on a fresh (scheduled) run
	// and are repopulated when the workflow continues itself, so a large rollout
	// resumes from where it left off instead of restarting at the first page.
	AfterProjectID *uuid.UUID
	Carried        PluginGeneratorRolloutResult
}

type PluginGeneratorRolloutResult struct {
	Scanned   int
	Published int
	Skipped   int
	// Conflicted counts candidates that hit a permanent, non-retryable
	// github-repo conflict (see ErrTypeGitHubRepoConflict) — kept separate
	// from Skipped so a project stuck on this doesn't blend into ordinary
	// unchanged-fingerprint skips and go unnoticed. logSummary always
	// reports a non-zero count here.
	Conflicted int
	// Rejected counts candidates whose organization has no member left to
	// attribute the publish to (see ErrTypePluginActorNotMember), was
	// disabled after the candidates were listed (see
	// ErrTypeOrganizationDisabled), or has a plugin server with no usable
	// address, such as a private-only server without a private network (see
	// ErrTypePluginServerAddressUnresolved). Nothing a retry can fix, so this
	// is a warning, not a failure.
	Rejected int
	Failed   int
}

func ExecutePluginGeneratorRolloutWorkflow(ctx context.Context, env *tenv.Environment, input PluginGeneratorRolloutInput) (client.WorkflowRun, error) {
	return env.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                    fmt.Sprintf("v1:plugin-generator-rollout/%d", time.Now().UTC().Unix()),
		TaskQueue:             string(env.Queue()),
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		WorkflowRunTimeout:    6 * time.Hour,
	}, PluginGeneratorRolloutWorkflow, input)
}

func PluginGeneratorRolloutWorkflow(ctx workflow.Context, input PluginGeneratorRolloutInput) (*PluginGeneratorRolloutResult, error) {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 10 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    3,
			InitialInterval:    30 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    5 * time.Minute,
		},
	})

	batchSize := input.BatchSize
	if batchSize <= 0 {
		batchSize = pluginGeneratorRolloutDefaultBatchSize
	}
	commitMessage := input.CommitMessage
	if commitMessage == "" {
		commitMessage = "Update plugin packages"
	}

	var a *Activities
	result := &PluginGeneratorRolloutResult{
		Scanned:    input.Carried.Scanned,
		Published:  input.Carried.Published,
		Skipped:    input.Carried.Skipped,
		Conflicted: input.Carried.Conflicted,
		Rejected:   input.Carried.Rejected,
		Failed:     input.Carried.Failed,
	}

	// At a frequent cadence most runs publish nothing (the fingerprint skips
	// unchanged projects), so only log when real work happened — a propagation,
	// a failure, or a conflict worth seeing — rather than emitting a line every
	// tick. Conflicted must gate this log same as Failed: a conflicted candidate
	// never becomes Published on its own (see ErrGitHubRepoConflict), so silence
	// here would mean it's stuck forever with no signal.
	logSummary := func() {
		if result.Published > 0 || result.Failed > 0 || result.Conflicted > 0 || result.Rejected > 0 {
			workflow.GetLogger(ctx).Info("plugin generator rollout complete",
				"scanned", result.Scanned,
				"published", result.Published,
				"skipped", result.Skipped,
				"conflicted", result.Conflicted,
				"rejected", result.Rejected,
				"failed", result.Failed,
			)
		}
	}

	if workflow.GetVersion(ctx, pluginGeneratorRolloutRepairChangeID, workflow.DefaultVersion, pluginGeneratorRolloutRepairVersion) == pluginGeneratorRolloutRepairVersion && input.AfterProjectID == nil {
		if err := workflow.ExecuteActivity(ctx, a.RepairOrphanedAPIKeyCreators).Get(ctx, nil); err != nil {
			return nil, fmt.Errorf("repair orphaned api key creators: %w", err)
		}
	}

	after := input.AfterProjectID
	for {
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() {
			next := input
			next.AfterProjectID = after
			next.Carried = *result
			return nil, workflow.NewContinueAsNewError(ctx, PluginGeneratorRolloutWorkflow, next)
		}

		var candidates bgactivities.ListPluginPublishCandidatesResult
		if err := workflow.ExecuteActivity(ctx, a.ListPluginPublishCandidates, bgactivities.ListPluginPublishCandidatesInput{
			AfterProjectID: after,
			Limit:          batchSize,
		}).Get(ctx, &candidates); err != nil {
			return nil, fmt.Errorf("list plugin publish candidates: %w", err)
		}

		if len(candidates.Candidates) == 0 {
			logSummary()
			return result, nil
		}

		result.Scanned += len(candidates.Candidates)
		after = &candidates.Candidates[len(candidates.Candidates)-1].ProjectID

		for start := 0; start < len(candidates.Candidates); start += pluginGeneratorRolloutConcurrency {
			end := min(start+pluginGeneratorRolloutConcurrency, len(candidates.Candidates))

			futures := make([]workflow.Future, 0, end-start)
			// projectIDs[i] is the project futures[i] publishes, so a
			// rejection's warning says whose configuration needs fixing.
			projectIDs := make([]string, 0, end-start)
			for _, candidate := range candidates.Candidates[start:end] {
				if !plugins.UsableAPIKeyCreatorID(candidate.CreatedByUserID) {
					result.Skipped++
					workflow.GetLogger(ctx).Warn("plugin project publish skipped: no real actor",
						"project_id", candidate.ProjectID.String(),
						"created_by_user_id", candidate.CreatedByUserID,
					)
					continue
				}
				projectIDs = append(projectIDs, candidate.ProjectID.String())
				futures = append(futures, workflow.ExecuteActivity(ctx, a.PublishPluginProject, plugins.PublishProjectInput{
					ProjectID:            candidate.ProjectID,
					CreatedByUserID:      candidate.CreatedByUserID,
					CommitMessage:        commitMessage,
					SkipIfUnchanged:      true,
					IncludePausedPlugins: false,
				}))
			}

			for i, future := range futures {
				var publishResult plugins.PublishProjectResult
				err := future.Get(ctx, &publishResult)
				recordPluginProjectPublishOutcome(ctx, publishResult, err)
				if err != nil {
					var appErr *temporal.ApplicationError
					if errors.As(err, &appErr) && appErr.Type() == bgactivities.ErrTypeGitHubRepoConflict {
						result.Conflicted++
						workflow.GetLogger(ctx).Warn("plugin project publish blocked: github repo conflict", "error", err)
						continue
					}
					if errors.As(err, &appErr) && appErr.Type() == bgactivities.ErrTypePluginActorNotMember {
						result.Rejected++
						workflow.GetLogger(ctx).Warn("plugin project publish skipped: no organization member to publish as", "error", err)
						continue
					}
					if errors.As(err, &appErr) && appErr.Type() == bgactivities.ErrTypeOrganizationDisabled {
						result.Rejected++
						workflow.GetLogger(ctx).Warn("plugin project publish skipped: organization is disabled", "error", err)
						continue
					}
					if errors.As(err, &appErr) && appErr.Type() == bgactivities.ErrTypePluginServerAddressUnresolved {
						result.Rejected++
						workflow.GetLogger(ctx).Warn("plugin project publish skipped: plugin server has no usable address", "project_id", projectIDs[i], "error", err)
						continue
					}
					result.Failed++
					workflow.GetLogger(ctx).Error("plugin project publish failed", "error", err)
					continue
				}
				if publishResult.Skipped {
					result.Skipped++
					continue
				}
				result.Published++
			}
		}

		if len(candidates.Candidates) < int(batchSize) {
			logSummary()
			return result, nil
		}
	}
}

func AddPluginGeneratorRolloutSchedule(ctx context.Context, temporalEnv *tenv.Environment) error {
	sc := temporalEnv.Client().ScheduleClient()

	spec := client.ScheduleSpec{
		Intervals: []client.ScheduleIntervalSpec{{Every: pluginGeneratorRolloutInterval}},
	}
	action := &client.ScheduleWorkflowAction{
		ID:                 pluginGeneratorRolloutWorkflowID,
		Workflow:           PluginGeneratorRolloutWorkflow,
		Args:               []any{PluginGeneratorRolloutInput{BatchSize: 0, CommitMessage: "", AfterProjectID: nil, Carried: PluginGeneratorRolloutResult{Scanned: 0, Published: 0, Skipped: 0, Conflicted: 0, Rejected: 0, Failed: 0}}},
		TaskQueue:          string(temporalEnv.Queue()),
		WorkflowRunTimeout: 6 * time.Hour,
	}

	_, err := sc.Create(ctx, client.ScheduleOptions{
		CatchupWindow: pluginGeneratorRolloutCatchupWindow,
		ID:            pluginGeneratorRolloutScheduleID,
		Overlap:       enums.SCHEDULE_OVERLAP_POLICY_SKIP,
		Spec:          spec,
		Action:        action,
	})
	switch {
	case errors.Is(err, temporal.ErrScheduleAlreadyRunning):
		if err := sc.GetHandle(ctx, pluginGeneratorRolloutScheduleID).Update(ctx, client.ScheduleUpdateOptions{
			DoUpdate: func(input client.ScheduleUpdateInput) (*client.ScheduleUpdate, error) {
				input.Description.Schedule.Spec = &spec
				input.Description.Schedule.Action = action
				setScheduleCatchup(&input.Description.Schedule, pluginGeneratorRolloutCatchupWindow)
				return &client.ScheduleUpdate{
					Schedule:              &input.Description.Schedule,
					TypedSearchAttributes: nil,
				}, nil
			},
		}); err != nil {
			return fmt.Errorf("update existing plugin generator rollout schedule: %w", err)
		}
	case err != nil:
		return fmt.Errorf("create plugin generator rollout schedule: %w", err)
	}

	return nil
}
