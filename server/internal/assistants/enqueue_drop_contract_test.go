package assistants

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/stretchr/testify/require"
)

func TestEnqueueDropContractUnavailableRuntime(t *testing.T) {
	t.Parallel()
	svc, _, _ := newDisabledRuntimeService(t)
	result, err := svc.core.EnqueueTriggerTask(t.Context(), bgtriggers.Task{TargetRef: uuid.NewString()})
	require.NoError(t, err)
	require.True(t, result.Dropped)
	require.False(t, result.ShouldSignal)
}

func TestEnqueueDropContractTerminalTasks(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing-assistant", "paused-assistant", "missing-trigger", "deleted-trigger", "inactive-trigger", "retargeted-trigger", "terminal-wake"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			db, err := assistantsInfra.CloneTestDatabase(t, "enqueue_drop_"+strings.ReplaceAll(scenario, "-", "_"))
			require.NoError(t, err)
			core := newProvisioningCore(t, db)
			projectID := newProvisioningProject(t, db, "enqueue-drop")
			status := StatusActive
			if scenario == "paused-assistant" {
				status = StatusPaused
			}
			target, err := core.CreateAssistant(t.Context(), "org-test", projectID, "user-1", "Drop target", "openai/gpt-4o-mini", "", nil, nil, 300, 1, status, true, nil, nil)
			require.NoError(t, err)
			slug := bgtriggers.DefinitionSlugSlack
			if scenario == "terminal-wake" {
				slug = bgtriggers.DefinitionSlugWake
			}
			trigger, err := triggerrepo.New(db).CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{
				OrganizationID: "org-test", ProjectID: projectID, DefinitionSlug: slug, Name: "Drop trigger",
				TargetKind: bgtriggers.TargetKindAssistant, TargetRef: target.ID.String(), TargetDisplay: "Drop target",
				ConfigJson: []byte(`{}`), Status: bgtriggers.StatusActive,
			})
			require.NoError(t, err)
			task := bgtriggers.Task{TargetRef: target.ID.String(), TargetKind: bgtriggers.TargetKindAssistant,
				TriggerInstanceID: trigger.ID.String(), DefinitionSlug: slug, EventID: uuid.NewString(), CorrelationID: uuid.NewString(),
				EventJSON: []byte(`{"team_id":"T1","channel_id":"C1","thread_id":"1.0","user_id":"U1","text":"hi"}`),
			}
			switch scenario {
			case "missing-assistant":
				task.TargetRef = uuid.NewString()
			case "missing-trigger":
				task.TriggerInstanceID = uuid.NewString()
			case "deleted-trigger":
				_, err = triggerrepo.New(db).DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: trigger.ID, ProjectID: projectID})
			case "inactive-trigger", "terminal-wake":
				_, err = triggerrepo.New(db).UpdateTriggerInstance(t.Context(), triggerrepo.UpdateTriggerInstanceParams{ID: trigger.ID, ProjectID: projectID, Status: pgtype.Text{String: "cancelled", Valid: true}})
			case "retargeted-trigger":
				_, err = triggerrepo.New(db).UpdateTriggerInstance(t.Context(), triggerrepo.UpdateTriggerInstanceParams{ID: trigger.ID, ProjectID: projectID, TargetRef: pgtype.Text{String: uuid.NewString(), Valid: true}})
			}
			require.NoError(t, err)
			result, err := core.EnqueueTriggerTask(t.Context(), task)
			require.NoError(t, err)
			require.True(t, result.Dropped)
			require.False(t, result.ShouldSignal)
			require.Equal(t, uuid.Nil, result.ThreadID)
			_, err = assistantrepo.New(db).GetAssistantThreadIDByCorrelation(t.Context(), assistantrepo.GetAssistantThreadIDByCorrelationParams{ProjectID: projectID, AssistantID: target.ID, CorrelationID: task.CorrelationID})
			require.ErrorIs(t, err, pgx.ErrNoRows)
		})
	}
}

func TestEnqueueDropContractAcceptedDuplicate(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "enqueue_drop_duplicate")
	require.NoError(t, err)
	core := newProvisioningCore(t, db)
	projectID := newProvisioningProject(t, db, "enqueue-duplicate")
	assistant, err := core.EnableManagedAssistant(t.Context(), "org-test", projectID, "user-1", true)
	require.NoError(t, err)
	root, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", projectID, assistant.ID, assistant.Name)
	require.NoError(t, err)
	payload := []byte(`{"text":"hello","user_id":"user-1","idempotency_key":"same-request"}`)
	task := bgtriggers.Task{TargetKind: bgtriggers.TargetKindAssistant, TargetRef: assistant.ID.String(),
		DefinitionSlug: sourceKindDashboard, TriggerInstanceID: root.String(), EventID: uuid.NewString(), CorrelationID: uuid.NewString(), EventJSON: payload, RawPayload: payload}
	first, err := core.EnqueueTriggerTask(t.Context(), task)
	require.NoError(t, err)
	require.False(t, first.Dropped)
	require.True(t, first.ShouldSignal)
	// A prior accepted request remains accepted even after its root is retired.
	_, err = triggerrepo.New(db).UpdateTriggerInstance(t.Context(), triggerrepo.UpdateTriggerInstanceParams{ID: root, ProjectID: projectID, Status: pgtype.Text{String: "cancelled", Valid: true}})
	require.NoError(t, err)
	replacement, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", projectID, assistant.ID, assistant.Name)
	require.NoError(t, err)
	task.TriggerInstanceID = replacement.String()
	task.EventID = uuid.NewString()
	task.CorrelationID = uuid.NewString()
	duplicate, err := core.EnqueueTriggerTask(t.Context(), task)
	require.NoError(t, err)
	require.False(t, duplicate.Dropped)
	require.False(t, duplicate.ShouldSignal)
	require.Equal(t, first.ThreadID, duplicate.ThreadID)
}
