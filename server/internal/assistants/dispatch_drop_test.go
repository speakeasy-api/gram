package assistants

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/stretchr/testify/require"
)

type dispatchDropSignaler struct {
	stubWorkflowSignaler
	coordinatorCalls int
}

func (s *dispatchDropSignaler) SignalCoordinator(context.Context, uuid.UUID) error {
	s.coordinatorCalls++
	return nil
}

func TestServiceDispatchPropagatesDropAndPreservesDuplicates(t *testing.T) {
	t.Parallel()
	db, err := assistantsInfra.CloneTestDatabase(t, "service_dispatch_drop")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	core := newProvisioningCore(t, db)
	projectID := newProvisioningProject(t, db, "dispatch-drop")
	assistant, err := core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err)
	root, err := core.resolveDashboardTriggerInstance(ctx, "org-test", projectID, assistant.ID, assistant.Name)
	require.NoError(t, err)
	signaler := &dispatchDropSignaler{}
	service := &Service{core: core, signaler: signaler}
	payload := []byte(`{"text":"hello","user_id":"user-1","idempotency_key":"dispatch-request"}`)
	task := bgtriggers.Task{TargetKind: bgtriggers.TargetKindAssistant, TargetRef: assistant.ID.String(), DefinitionSlug: sourceKindDashboard,
		TriggerInstanceID: root.String(), EventID: uuid.NewString(), CorrelationID: uuid.NewString(), EventJSON: payload, RawPayload: payload}
	require.NoError(t, service.Dispatch(ctx, task))
	require.Equal(t, 1, signaler.coordinatorCalls)
	require.NoError(t, service.Dispatch(ctx, task), "accepted active-root duplicates re-signal")
	require.Equal(t, 2, signaler.coordinatorCalls)
	_, err = triggerrepo.New(db).UpdateTriggerInstance(ctx, triggerrepo.UpdateTriggerInstanceParams{ID: root, ProjectID: projectID, Status: pgtype.Text{String: "cancelled", Valid: true}})
	require.NoError(t, err)
	replacement, err := core.resolveDashboardTriggerInstance(ctx, "org-test", projectID, assistant.ID, assistant.Name)
	require.NoError(t, err)
	task.TriggerInstanceID = replacement.String()
	task.EventID = uuid.NewString()
	require.NoError(t, service.Dispatch(ctx, task), "accepted retired-root duplicates remain successful without signaling")
	require.Equal(t, 2, signaler.coordinatorCalls)
	task.TriggerInstanceID = uuid.NewString()
	require.ErrorIs(t, service.Dispatch(ctx, task), bgtriggers.ErrDispatchDropped)
	require.Equal(t, 2, signaler.coordinatorCalls, "terminal drops never signal")
}
