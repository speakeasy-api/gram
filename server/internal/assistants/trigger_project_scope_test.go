package assistants

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"

	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// Admission must validate current trigger authority even when a queued task
// predates a target change, deletion, or organization suspension.
//
//nolint:paralleltest,tparallel // Legacy UUID cases share the organization disabled later in this test.
func TestEnqueueTriggerTaskValidatesCurrentTriggerAtAdmission(t *testing.T) {
	t.Parallel()

	db, err := assistantsInfra.CloneTestDatabase(t, "assistant_trigger_project_scope")
	require.NoError(t, err)
	core := newProvisioningCore(t, db)
	targetProject := newProvisioningProject(t, db, "trigger-scope-target")
	otherProject := newProvisioningProject(t, db, "trigger-scope-other")
	target, err := core.CreateAssistant(t.Context(), "org-test", targetProject, "user-1", "Scope target", "openai/gpt-4o-mini", "", nil, nil, 300, 1, StatusActive, true, nil, nil)
	require.NoError(t, err)

	createTrigger := func(projectID uuid.UUID, organizationID string) triggerrepo.TriggerInstance {
		t.Helper()
		item, err := triggerrepo.New(db).CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{
			OrganizationID: organizationID,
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
		targetRef := trigger.TargetRef
		if targetRef == "" {
			targetRef = target.ID.String()
		}
		result, err := core.EnqueueTriggerTask(t.Context(), bgtriggers.Task{
			TriggerInstanceID: trigger.ID.String(),
			DefinitionSlug:    sourceKindSlack,
			TargetKind:        bgtriggers.TargetKindAssistant,
			TargetRef:         targetRef,
			EventID:           "evt-" + correlationID,
			CorrelationID:     correlationID,
			EventJSON:         []byte(`{"team_id":"T1","channel_id":"C1","thread_id":"1.0","user_id":"U1","text":"hi"}`),
		})
		require.NoError(t, err)
		return result
	}

	foreign := enqueue(createTrigger(otherProject, "org-test"), "corr-foreign")
	require.Equal(t, uuid.Nil, foreign.AssistantID)
	require.Equal(t, uuid.Nil, foreign.ThreadID)
	require.False(t, foreign.ShouldSignal)

	deletedForeign := createTrigger(otherProject, "org-test")
	_, err = triggerrepo.New(db).DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: deletedForeign.ID, ProjectID: otherProject})
	require.NoError(t, err)
	queuedAfterDelete := enqueue(deletedForeign, "corr-deleted-foreign")
	require.Equal(t, uuid.Nil, queuedAfterDelete.AssistantID)
	require.False(t, queuedAfterDelete.ShouldSignal)

	assertDropped := func(trigger triggerrepo.TriggerInstance, correlationID string) {
		t.Helper()
		result := enqueue(trigger, correlationID)
		require.False(t, result.ShouldSignal)
		require.Equal(t, uuid.Nil, result.ThreadID)
		_, err := assistantrepo.New(db).GetAssistantThreadIDByCorrelation(t.Context(), assistantrepo.GetAssistantThreadIDByCorrelationParams{
			ProjectID: targetProject, AssistantID: target.ID, CorrelationID: correlationID,
		})
		require.ErrorIs(t, err, pgx.ErrNoRows, "dropped delivery must not create a thread or event")
	}
	require.NoError(t, testrepo.New(db).CreateOrganizationMetadataFixture(t.Context(), testrepo.CreateOrganizationMetadataFixtureParams{
		ID: "org-other", Name: "Other organization", Slug: "other-org", GramAccountType: "free",
		FreeTrialStartedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true},
		FreeTrialEndsAt:    pgtype.Timestamptz{Time: time.Now().Add(14 * 24 * time.Hour), Valid: true},
	}))
	crossOrgProject, err := projectsrepo.New(db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{
		OrganizationID: "org-other", Name: "Other project", Slug: "other-project",
	})
	require.NoError(t, err)
	assertDropped(createTrigger(crossOrgProject.ID, "org-other"), "corr-cross-org")

	missing := triggerrepo.TriggerInstance{ID: uuid.New()}
	assertDropped(missing, "corr-missing")
	deletedOwn := createTrigger(targetProject, "org-test")
	_, err = triggerrepo.New(db).DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: deletedOwn.ID, ProjectID: targetProject})
	require.NoError(t, err)
	assertDropped(deletedOwn, "corr-deleted-own")

	for _, tc := range []struct{ name, status, targetKind, targetRef string }{
		{name: "paused", status: "paused", targetKind: "assistant", targetRef: target.ID.String()},
		{name: "cancelled", status: "cancelled", targetKind: "assistant", targetRef: target.ID.String()},
		{name: "fired", status: "fired", targetKind: "assistant", targetRef: target.ID.String()},
		{name: "malformed-target", status: "active", targetKind: "assistant", targetRef: "not-a-uuid"},
		{name: "other-target", status: "active", targetKind: "assistant", targetRef: uuid.NewString()},
		{name: "other-kind", status: "active", targetKind: "tool", targetRef: target.ID.String()},
	} {
		trigger := createTrigger(targetProject, "org-test")
		_, err := triggerrepo.New(db).UpdateTriggerInstance(t.Context(), triggerrepo.UpdateTriggerInstanceParams{
			ID: trigger.ID, ProjectID: targetProject,
			Status:     pgtype.Text{String: tc.status, Valid: true},
			TargetKind: pgtype.Text{String: tc.targetKind, Valid: true},
			TargetRef:  pgtype.Text{String: tc.targetRef, Valid: true},
		})
		require.NoError(t, err)
		assertDropped(trigger, "corr-"+tc.name)
	}

	// Older triggers retain their original routing text. Admission compares
	// UUID identity without rewriting the text used by Slack bindings.
	for _, tc := range []struct{ name, targetRef string }{
		{name: "uppercase", targetRef: strings.ToUpper(target.ID.String())},
		{name: "compact", targetRef: strings.ReplaceAll(target.ID.String(), "-", "")},
		{name: "braced", targetRef: "{" + target.ID.String() + "}"},
		{name: "urn", targetRef: "urn:uuid:" + target.ID.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trigger := createTrigger(targetProject, "org-test")
			trigger, err := triggerrepo.New(db).UpdateTriggerInstance(t.Context(), triggerrepo.UpdateTriggerInstanceParams{
				ID: trigger.ID, ProjectID: targetProject,
				TargetRef: pgtype.Text{String: tc.targetRef, Valid: true},
			})
			require.NoError(t, err)
			for _, taskRef := range []string{tc.targetRef, target.ID.String()} {
				taskTrigger := trigger
				taskTrigger.TargetRef = taskRef
				result := enqueue(taskTrigger, "corr-legacy-"+tc.name+"-"+taskRef)
				require.Equal(t, target.ID, result.AssistantID)
				require.NotEqual(t, uuid.Nil, result.ThreadID)
				require.True(t, result.ShouldSignal)
				event, claimed, err := core.claimNextPendingEvent(t.Context(), targetProject, result.ThreadID)
				require.NoError(t, err)
				require.True(t, claimed)
				require.Equal(t, trigger.ID, event.TriggerInstanceID.UUID)
			}
			stored, err := triggerrepo.New(db).GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{
				ID: trigger.ID, ProjectID: targetProject,
			})
			require.NoError(t, err)
			require.Equal(t, tc.targetRef, stored.TargetRef, "preserve Slack routing text")
		})
	}

	// The task already exists in Temporal before disable, but has not reached
	// this enqueue boundary. Restoring the organization never revives its trigger.
	originalRoot, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", targetProject, target.ID, target.Name)
	require.NoError(t, err)
	queuedBeforeDisable := createTrigger(targetProject, "org-test")
	require.NoError(t, testrepo.New(db).DisableDelegationOrganizationFixture(t.Context(), "org-test"))
	require.NoError(t, triggerrepo.New(db).SuspendOrganizationTriggerInstances(t.Context(), "org-test"))
	require.NoError(t, assistantrepo.New(db).RestoreAssistantTriggerOrganizationFixture(t.Context(), "org-test"))
	assertDropped(queuedBeforeDisable, "corr-queued-before-disable")
	_, err = core.resolveDashboardTriggerInstance(t.Context(), "org-test", targetProject, target.ID, target.Name)
	require.ErrorContains(t, err, "explicitly create a replacement", "a retired task cannot repair continuation authority")

	own := enqueue(createTrigger(targetProject, "org-test"), "corr-own")
	require.Equal(t, target.ID, own.AssistantID)
	require.NotEqual(t, uuid.Nil, own.ThreadID)
	require.True(t, own.ShouldSignal)
	event, claimed, err := core.claimNextPendingEvent(t.Context(), targetProject, own.ThreadID)
	require.NoError(t, err)
	require.True(t, claimed, "fresh replacement can execute after restore")
	require.Equal(t, "evt-corr-own", event.EventID)
	freshRoot, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", targetProject, target.ID, target.Name)
	require.NoError(t, err, "fresh Slack ingress establishes continuation authority")
	require.NotEqual(t, originalRoot, freshRoot)
	continuationRoot, err := core.executionTrigger(t.Context(), assistantRecord{OrganizationID: "org-test", ProjectID: targetProject, ID: target.ID, Name: target.Name}, assistantThreadEventRecord{})
	require.NoError(t, err)
	require.Equal(t, freshRoot, continuationRoot)
	retired, err := triggerrepo.New(db).GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: originalRoot, ProjectID: targetProject})
	require.NoError(t, err)
	require.Equal(t, "suspended", retired.Status)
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
				testenv.WaitForQueryBlockedBy(t, ctx, db, testenv.BackendPID(holder), "%LockActiveAssistantTriggerForEnqueue :one%")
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
