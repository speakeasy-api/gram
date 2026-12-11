package assistants

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// A trigger stored before targets were checked at write time can name an
// assistant from another project. Dispatch must drop its events instead of
// starting turns on that assistant.
func TestEnqueueTriggerTaskDropsTriggerFromAnotherProject(t *testing.T) {
	t.Parallel()

	db, err := assistantsInfra.CloneTestDatabase(t, "assistant_trigger_project_scope")
	require.NoError(t, err)
	core := newProvisioningCore(t, db)
	targetProject := newProvisioningProject(t, db, "trigger-scope-target")
	otherProject := newProvisioningProject(t, db, "trigger-scope-other")
	target, err := core.CreateAssistant(t.Context(), "org-test", targetProject, "user-1", "Scope target", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)

	createTrigger := func(projectID uuid.UUID) triggerrepo.TriggerInstance {
		t.Helper()
		item, err := triggerrepo.New(db).CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{
			OrganizationID: "org-test",
			ProjectID:      projectID,
			DefinitionSlug: bgtriggers.DefinitionSlugSlack,
			Name:           "Scope trigger",
			EnvironmentID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			AuthClientID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			TargetKind:     bgtriggers.TargetKindAssistant,
			TargetRef:      target.ID.String(),
			TargetDisplay:  "Scope target",
			ConfigJson:     []byte(`{}`),
			Status:         bgtriggers.StatusActive,
		})
		require.NoError(t, err)
		return item
	}
	enqueue := func(trigger triggerrepo.TriggerInstance, correlationID string) EnqueueResult {
		t.Helper()
		result, err := core.EnqueueTriggerTask(t.Context(), bgtriggers.Task{
			TriggerInstanceID: trigger.ID.String(),
			DefinitionSlug:    sourceKindSlack,
			TargetKind:        bgtriggers.TargetKindAssistant,
			TargetRef:         target.ID.String(),
			EventID:           "evt-" + correlationID,
			CorrelationID:     correlationID,
			EventJSON:         []byte(`{"team_id":"T1","channel_id":"C1","thread_id":"1.0","user_id":"U1","text":"hi"}`),
		})
		require.NoError(t, err)
		return result
	}

	foreign := enqueue(createTrigger(otherProject), "corr-foreign")
	require.Equal(t, uuid.Nil, foreign.AssistantID)
	require.Equal(t, uuid.Nil, foreign.ThreadID)
	require.False(t, foreign.ShouldSignal)

	deletedForeign := createTrigger(otherProject)
	_, err = triggerrepo.New(db).DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: deletedForeign.ID, ProjectID: otherProject})
	require.NoError(t, err)
	queuedAfterDelete := enqueue(deletedForeign, "corr-deleted-foreign")
	require.Equal(t, uuid.Nil, queuedAfterDelete.AssistantID)
	require.False(t, queuedAfterDelete.ShouldSignal)

	own := enqueue(createTrigger(targetProject), "corr-own")
	require.Equal(t, target.ID, own.AssistantID)
	require.NotEqual(t, uuid.Nil, own.ThreadID)
}

//nolint:paralleltest,tparallel // Run one contention case at a time so the lock observer can acquire a connection.
func TestWakeEnqueueAndFailureCleanupAgreeOnTerminalState(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "assistant_wake_finalization")
	require.NoError(t, err)
	core := newProvisioningCore(t, db)
	projectID := newProvisioningProject(t, db, "wake-finalization")
	target, err := core.CreateAssistant(t.Context(), "org-test", projectID, "user-1", "Wake target", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)
	app := bgtriggers.NewApp(core.logger, db, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	triggers := triggerrepo.New(db)

	for _, tc := range []struct {
		name         string
		enqueueFirst bool
		wantStatus   string
	}{
		{name: "enqueue wins", enqueueFirst: true, wantStatus: bgtriggers.StatusFired},
		{name: "cleanup wins", enqueueFirst: false, wantStatus: bgtriggers.StatusCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wake, err := triggers.CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{
				OrganizationID: "org-test", ProjectID: projectID, DefinitionSlug: bgtriggers.DefinitionSlugWake,
				Name: "Scheduled wake", EnvironmentID: uuid.NullUUID{}, AuthClientID: uuid.NullUUID{},
				TargetKind: bgtriggers.TargetKindAssistant, TargetRef: target.ID.String(), TargetDisplay: "Wake target",
				ConfigJson: []byte(`{}`), Status: bgtriggers.StatusActive,
			})
			require.NoError(t, err)
			ctx := t.Context()
			holder := testenv.BeginTx(t, ctx, db)
			if tc.enqueueFirst {
				_, err := triggerrepo.New(holder).LockActiveWake(ctx, wake.ID)
				require.NoError(t, err)
				// Stage the enqueue without committing so cleanup must wait before
				// checking for the event.
				queries := assistantrepo.New(holder)
				chatID := uuid.New()
				require.NoError(t, queries.UpsertAssistantChat(ctx, assistantrepo.UpsertAssistantChatParams{
					ChatID: chatID, ProjectID: projectID, OrganizationID: wake.OrganizationID,
					UserID: pgtype.Text{}, Title: pgtype.Text{}, SessionSurface: pgtype.Text{},
				}))
				threadID, err := queries.UpsertAssistantThread(ctx, assistantrepo.UpsertAssistantThreadParams{
					AssistantID: target.ID, ProjectID: projectID, CorrelationID: wake.ID.String(), ChatID: chatID,
					SourceKind: sourceKindWake, SourceRefJson: []byte(`{}`),
				})
				require.NoError(t, err)
				_, err = queries.InsertAssistantThreadEvent(ctx, assistantrepo.InsertAssistantThreadEventParams{
					AssistantThreadID: threadID, AssistantID: target.ID, ProjectID: projectID,
					TriggerInstanceID: uuid.NullUUID{UUID: wake.ID, Valid: true}, EventID: wake.ID.String(), CorrelationID: wake.ID.String(),
					Status: eventStatusPending, NormalizedPayloadJson: []byte(`{}`), SourcePayloadJson: []byte(`{}`),
				})
				require.NoError(t, err)
				done := make(chan error, 1)
				go func() { done <- app.FinalizeFailedWake(ctx, wake.ID.String()) }()
				testenv.WaitForQueryBlockedBy(t, ctx, db, testenv.BackendPID(holder), "%LockActiveWake :one%")
				require.NoError(t, holder.Commit(ctx))
				require.NoError(t, <-done)
			} else {
				_, err := triggerrepo.New(holder).SetTriggerInstanceStatus(ctx, triggerrepo.SetTriggerInstanceStatusParams{
					ID: wake.ID, ProjectID: projectID, Status: bgtriggers.StatusCancelled,
				})
				require.NoError(t, err)
				type enqueueOutcome struct {
					result EnqueueResult
					err    error
				}
				done := make(chan enqueueOutcome, 1)
				go func() {
					result, err := core.EnqueueTriggerTask(ctx, bgtriggers.Task{
						TriggerInstanceID: wake.ID.String(), DefinitionSlug: sourceKindWake, TargetKind: bgtriggers.TargetKindAssistant,
						TargetRef: target.ID.String(), EventID: wake.ID.String(), CorrelationID: wake.ID.String(), EventJSON: []byte(`{}`),
					})
					done <- enqueueOutcome{result: result, err: err}
				}()
				testenv.WaitForQueryBlockedBy(t, ctx, db, testenv.BackendPID(holder), "%LockActiveWake :one%")
				require.NoError(t, holder.Commit(ctx))
				outcome := <-done
				require.NoError(t, outcome.err)
				require.False(t, outcome.result.ShouldSignal)
			}

			stored, err := app.GetInstance(t.Context(), projectID, wake.ID)
			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, stored.Status)
			enqueued, err := assistantrepo.New(db).HasAssistantThreadEventForTrigger(t.Context(), wake.ID)
			require.NoError(t, err)
			require.Equal(t, tc.enqueueFirst, enqueued)
		})
	}
}
