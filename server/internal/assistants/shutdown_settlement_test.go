package assistants

import (
	"context"
	"errors"
	"testing"
	"time"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/stretchr/testify/require"
)

func TestRunnerAdmissionFailureDoesNotClassifyRuntimeUnhealthy(t *testing.T) {
	t.Parallel()
	for _, refusal := range []error{errRuntimeAuthorityRetired, errOrganizationExecutionDisabled, errors.New("database unavailable")} {
		t.Run(refusal.Error(), func(t *testing.T) {
			t.Parallel()
			client := runnerClient{}
			err := client.turn(t.Context(), "unused", assistantRuntimeRecord{}, runTurnRequest{
				AdmitSubmission: func(context.Context, func(context.Context) error) error { return refusal },
			}, time.Second)
			require.ErrorIs(t, err, refusal)
			require.NotErrorIs(t, err, ErrRuntimeUnhealthy)
		})
	}
}

func TestFailureSettlementPreservesCancelledAndNewerAttempts(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "failure_settlement")
	require.NoError(t, err)
	projectID, _, _, threadID := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	event, claimed, err := core.claimNextPendingEvent(t.Context(), projectID, threadID)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NoError(t, core.failEvent(t.Context(), projectID, event.ID, event.Attempts-1, errors.New("stale attempt")))
	queries := assistantrepo.New(conn)
	current, err := queries.GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	require.Equal(t, eventStatusProcessing, current.Status)
	require.NoError(t, adminrepo.New(conn).CancelOrganizationAssistantEvents(t.Context(), "org-test"))
	require.NoError(t, core.failEvent(t.Context(), projectID, event.ID, event.Attempts, errors.New("late failure")))
	current, err = queries.GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	require.Equal(t, eventStatusCancelled, current.Status)
	require.Equal(t, "organization execution suspended", current.LastError.String)
}

func TestDisabledThreadActivityStopsBeforeRuntimeEnsure(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "disabled_activity")
	require.NoError(t, err)
	projectID, _, _, threadID := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	// No runtime exists: reaching load/provision would fail rather than silently stop.
	core.runtime = nil
	require.NoError(t, testrepo.New(conn).DisableDelegationOrganizationFixture(t.Context(), "org-test"))
	result, err := core.ProcessThreadEvents(t.Context(), projectID, threadID)
	require.NoError(t, err)
	require.False(t, result.RuntimeActive)
	require.False(t, result.RetryAdmission)
	require.False(t, result.ProcessedAnyEvent)
}

func TestRuntimeReservationPreflightRejectsRetiredAuthority(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "reservation_preflight")
	require.NoError(t, err)
	projectID, assistantID, _, threadID := insertAssistantFixture(t, conn)
	runtimeID := insertActiveV2RuntimeRow(t, conn, projectID, assistantID, threadID, runtimeBackendLocal, runtimeStateStarting, `{}`)
	runtime := testRuntimeRecord(runtimeBackendLocal)
	runtime.ID, runtime.ProjectID, runtime.AssistantID = runtimeID, projectID, assistantID
	runtime.RuntimeVersion = 2
	core := newProvisioningCore(t, conn)
	require.NoError(t, core.checkRuntimeReservation(t.Context(), runtime))
	require.NoError(t, assistantrepo.New(conn).RetireAssistantRuntimesForSwitch(t.Context(), assistantrepo.RetireAssistantRuntimesForSwitchParams{ProjectID: projectID, AssistantID: assistantID}))
	require.ErrorIs(t, core.checkRuntimeReservation(t.Context(), runtime), errRuntimeAuthorityRetired)
}

func TestFailureSettlementAcceptsCurrentAttempt(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "failure_current_attempt")
	require.NoError(t, err)
	projectID, _, _, threadID := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	event, claimed, err := core.claimNextPendingEvent(t.Context(), projectID, threadID)
	require.NoError(t, err)
	require.True(t, claimed)
	require.NoError(t, core.failEvent(t.Context(), projectID, event.ID, event.Attempts, errors.New("terminal failure")))
	current, err := assistantrepo.New(conn).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	require.Equal(t, eventStatusFailed, current.Status)
	require.Equal(t, "terminal failure", current.LastError.String)
}
