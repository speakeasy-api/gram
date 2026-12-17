package assistants

import (
	"github.com/jackc/pgx/v5"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/stretchr/testify/require"
)

func seedMCPAuthOrigin(t *testing.T, conn *pgxpool.Pool, projectID, assistantID, threadID uuid.UUID) (uuid.UUID, uuid.UUID) {
	t.Helper()
	core := newProvisioningCore(t, conn)
	assistant, err := core.GetAssistant(t.Context(), projectID, assistantID)
	require.NoError(t, err)
	root, err := core.resolveDashboardTriggerInstance(t.Context(), assistant.OrganizationID, projectID, assistantID, assistant.Name)
	require.NoError(t, err)
	event, err := assistantrepo.New(conn).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	return event.ID, root
}

func TestMCPAuthOriginRequiresFreshBindingAfterRestoration(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "oauth_fresh_restored")
	require.NoError(t, err)
	projectID, assistantID, _, threadID := insertAssistantFixture(t, conn)
	eventID, oldRoot := seedMCPAuthOrigin(t, conn, projectID, assistantID, threadID)
	core := newProvisioningCore(t, conn)
	service := &Service{core: core}
	require.NoError(t, service.checkMCPAuthOrigin(t.Context(), projectID, assistantID, threadID, eventID, oldRoot))
	_, err = adminrepo.New(conn).SuspendOrganizationTriggers(t.Context(), "org-test")
	require.NoError(t, err)
	require.NoError(t, adminrepo.New(conn).CancelOrganizationAssistantEvents(t.Context(), "org-test"))
	require.NoError(t, pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) error {
		return core.ensureDashboardTrigger(t.Context(), tx, "org-test", projectID, assistantID, "Restored", true)
	}))
	newRoot, err := core.resolveDashboardTriggerInstance(t.Context(), "org-test", projectID, assistantID, "Restored")
	require.NoError(t, err)
	require.NotEqual(t, oldRoot, newRoot)
	require.ErrorIs(t, service.checkMCPAuthOrigin(t.Context(), projectID, assistantID, threadID, eventID, oldRoot), errRuntimeAuthorityRetired)
	// Even substituting a current root cannot revive the cancelled origin event.
	require.ErrorIs(t, service.checkMCPAuthOrigin(t.Context(), projectID, assistantID, threadID, eventID, newRoot), errRuntimeAuthorityRetired)
	queries := assistantrepo.New(conn)
	freshEvent, err := queries.InsertAssistantThreadEvent(t.Context(), assistantrepo.InsertAssistantThreadEventParams{
		AssistantThreadID: threadID, AssistantID: assistantID, ProjectID: projectID,
		TriggerInstanceID: uuid.NullUUID{UUID: newRoot, Valid: true}, EventID: uuid.NewString(), CorrelationID: "fresh-origin",
		Status: eventStatusPending, NormalizedPayloadJson: []byte(`{}`), SourcePayloadJson: []byte(`{}`),
	})
	require.NoError(t, err)
	payload := mcpAuthEventPayload{OriginEventID: freshEvent, OriginTriggerID: newRoot, GramEventKind: mcpAuthEventKind}
	inserted, err := service.enqueueMCPAuthEvent(t.Context(), projectID, assistantID, threadID, "fresh-flow", payload)
	require.NoError(t, err)
	require.True(t, inserted)
	latest, err := queries.GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	require.Equal(t, newRoot, latest.TriggerInstanceID.UUID)
	require.ErrorIs(t, service.checkMCPAuthOrigin(t.Context(), projectID, assistantID, uuid.New(), freshEvent, newRoot), errRuntimeAuthorityRetired)
}
