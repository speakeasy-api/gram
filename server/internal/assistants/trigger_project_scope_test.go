package assistants

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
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
