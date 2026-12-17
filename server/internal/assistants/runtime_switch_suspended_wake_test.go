package assistants

import (
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestAssistantUnsettledEventsExcludesSuspendedWakes(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "unsettled_suspended_wake")
	require.NoError(t, err)
	projectID, assistantID, _, threadID := insertAssistantFixture(t, conn)
	queries := assistantrepo.New(conn)
	_, err = queries.CancelPendingAssistantThreadEvents(t.Context(), assistantrepo.CancelPendingAssistantThreadEventsParams{ProjectID: projectID, ThreadID: threadID, PendingStatus: eventStatusPending, CancelledStatus: eventStatusCancelled})
	require.NoError(t, err)
	triggers := triggerrepo.New(conn)
	for _, status := range []string{"active", "suspended", "fired", "cancelled", "unknown"} {
		wake, err := triggers.CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{
			OrganizationID: "org-test", ProjectID: projectID, DefinitionSlug: "wake", Name: "Wake", TargetKind: "assistant", TargetRef: assistantID.String(), TargetDisplay: "Assistant", ConfigJson: []byte(`{}`), Status: status,
		})
		require.NoError(t, err)
		busy, err := queries.AssistantHasUnsettledEvents(t.Context(), assistantrepo.AssistantHasUnsettledEventsParams{ProjectID: projectID, AssistantID: assistantID})
		require.NoError(t, err)
		require.True(t, busy.Valid)
		require.Equal(t, status == "active" || status == "unknown", busy.Bool, status)
		_, err = triggers.DeleteTriggerInstance(t.Context(), triggerrepo.DeleteTriggerInstanceParams{ID: wake.ID, ProjectID: projectID})
		require.NoError(t, err)
	}
}
