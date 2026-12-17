package assistants

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/stretchr/testify/require"
)

func TestDashboardConcurrentAdmissionUsesOriginalThread(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "dashboard_concurrent_admission")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	core := newProvisioningCore(t, conn)
	projectID := newProvisioningProject(t, conn, "dashboard-concurrent")
	assistant, err := core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err)
	root, err := core.resolveDashboardTriggerInstance(ctx, "org-test", projectID, assistant.ID, assistant.Name)
	require.NoError(t, err)
	type outcome struct {
		result EnqueueResult
		err    error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			payload := []byte(`{"text":"hello","user_id":"user-1","idempotency_key":"same-request"}`)
			result, err := core.EnqueueTriggerTask(ctx, bgtriggers.Task{
				TargetKind: bgtriggers.TargetKindAssistant, TargetRef: assistant.ID.String(),
				DefinitionSlug: sourceKindDashboard, TriggerInstanceID: root.String(),
				// Distinct event IDs force the stable request identity, not the event UUID,
				// to settle the race between two independently constructed deliveries.
				EventID: uuid.NewString(), CorrelationID: uuid.NewString(), EventJSON: payload, RawPayload: payload,
			})
			results <- outcome{result: result, err: err}
		}()
	}
	close(start)
	var first uuid.UUID
	for range 2 {
		select {
		case result := <-results:
			require.NoError(t, result.err)
			require.NotEqual(t, uuid.Nil, result.result.ThreadID)
			if first == uuid.Nil {
				first = result.result.ThreadID
			} else {
				require.Equal(t, first, result.result.ThreadID)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
