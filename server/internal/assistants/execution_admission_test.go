package assistants

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestOrganizationExecutionAdmissionDisableWins(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "execution_disable_wins")
	require.NoError(t, err)
	projectID, assistantID, _, threadID := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	tx := testenv.BeginTx(t, t.Context(), conn)
	defer func() { _ = tx.Rollback(t.Context()) }()
	err = testrepo.New(tx).DisableDelegationOrganizationFixture(t.Context(), "org-test")
	require.NoError(t, err)
	// A contender cannot use the formerly enabled committed snapshot while the
	// disabling transaction holds the canonical row lock.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	called := false
	err = core.admitExecutionSubmission(projectID, nil, time.Second)(ctx, func(context.Context) error { called = true; return nil })
	require.Error(t, err)
	require.False(t, called)
	require.NoError(t, tx.Commit(t.Context()))
	err = core.admitExecutionSubmission(projectID, nil, time.Second)(t.Context(), func(context.Context) error { called = true; return nil })
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	require.False(t, called)
	result, err := core.EnqueueTriggerTask(t.Context(), bgtriggers.Task{
		TargetKind: bgtriggers.TargetKindAssistant, TargetRef: assistantID.String(),
		DefinitionSlug: sourceKindGithub, EventID: "disabled-event", CorrelationID: "disabled-thread", EventJSON: []byte(`{"event_type":"issues"}`),
	})
	require.NoError(t, err)
	require.True(t, result.Dropped)
	require.False(t, result.ShouldSignal)
	service := &Service{core: core}
	inserted, err := service.enqueueMCPAuthEvent(t.Context(), projectID, assistantID, threadID, "disabled-flow", mcpAuthEventPayload{})
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	require.False(t, inserted)
	_, err = core.EnsureWarmupThread(t.Context(), assistantID)
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	_, claimed, err := core.claimNextPendingEvent(t.Context(), projectID, threadID)
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	require.False(t, claimed)
	runtimeID := insertActiveV2RuntimeRow(t, conn, projectID, assistantID, threadID, runtimeBackendLocal, runtimeStateActive, `{}`)
	runtime := testRuntimeRecord(runtimeBackendLocal)
	runtime.ID, runtime.ProjectID, runtime.AssistantID = runtimeID, projectID, assistantID
	runtime.RuntimeVersion = 2
	_, claimed, err = core.claimRuntimeEvent(t.Context(), runtime, threadID)
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	require.False(t, claimed)
	event, err := assistantrepo.New(conn).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	require.Equal(t, eventStatusPending, event.Status)
	require.Zero(t, event.Attempts)
}

func TestOrganizationExecutionAdmissionSubmissionWinsAndReleasesOnFailure(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "execution_submission_wins")
	require.NoError(t, err)
	projectID, _, _, _ := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	transportFailure := errors.New("transport failed")
	err = core.admitExecutionSubmission(projectID, nil, time.Second)(t.Context(), func(context.Context) error {
		tx := testenv.BeginTx(t, t.Context(), conn)
		defer func() { _ = tx.Rollback(t.Context()) }()
		// NOWAIT proves the lock is held while the transport is invoked, without
		// relying on goroutine scheduling or a sleep to observe the race.
		_, err = assistantrepo.New(tx).LockAssistantOrganizationExecutionNowaitFixture(t.Context(), projectID)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		require.Equal(t, "55P03", pgErr.Code)
		return transportFailure
	})
	require.ErrorIs(t, err, transportFailure)
	err = testrepo.New(conn).DisableDelegationOrganizationFixture(t.Context(), "org-test")
	require.NoError(t, err)
	err = core.admitExecutionSubmission(uuid.New(), nil, time.Second)(t.Context(), func(context.Context) error { t.Fatal("missing project admitted"); return nil })
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
}

func TestRunnerTurnAdmissionRejectsBeforeHTTP(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	doer, host, port := testRunner(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	backend := newTestGKEBackend(t, newGKEFakeDynamic(), doer, port)
	err := backend.RunTurn(t.Context(), gkeRecord(t, backend, uuid.New(), host), runTurnRequest{
		ThreadID:        uuid.New(),
		AdmitSubmission: func(context.Context, func(context.Context) error) error { return errOrganizationExecutionDisabled },
	})
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	require.Zero(t, requests.Load())
}

func TestOrganizationExecutionAdmissionRejectsSuspendedClaimAfterRestore(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "execution_stale_claim")
	require.NoError(t, err)
	projectID, _, _, threadID := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	event, claimed, err := core.claimNextPendingEvent(t.Context(), projectID, threadID)
	require.NoError(t, err)
	require.True(t, claimed)
	// The disable transaction terminalizes this claim. A later restoration
	// leaves it cancelled even though organization access is enabled again.
	err = assistantrepo.New(conn).CancelAssistantExecutionClaimFixture(t.Context(), assistantrepo.CancelAssistantExecutionClaimFixtureParams{EventID: event.ID, ProjectID: projectID})
	require.NoError(t, err)
	err = core.admitExecutionSubmission(projectID, &event, time.Second)(t.Context(), func(context.Context) error { t.Fatal("suspended claim replayed"); return nil })
	require.ErrorIs(t, err, errRuntimeAuthorityRetired)
	require.NoError(t, core.resetEventToPending(t.Context(), projectID, event.ID, errRuntimeAuthorityRetired))
	persisted, err := assistantrepo.New(conn).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: threadID})
	require.NoError(t, err)
	require.Equal(t, eventStatusCancelled, persisted.Status, "retry must not resurrect suspension-cancelled work")
}

func TestOrganizationExecutionAdmissionBoundsTransportAndReleasesLock(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "execution_admission_timeout")
	require.NoError(t, err)
	projectID, _, _, _ := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	err = core.admitExecutionSubmission(projectID, nil, 50*time.Millisecond)(t.Context(), func(startCtx context.Context) error {
		_, bounded := startCtx.Deadline()
		require.True(t, bounded)
		<-startCtx.Done()
		return startCtx.Err()
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	tx := testenv.BeginTx(t, t.Context(), conn)
	defer func() { _ = tx.Rollback(t.Context()) }()
	_, err = assistantrepo.New(tx).LockAssistantOrganizationExecutionNowaitFixture(t.Context(), projectID)
	require.NoError(t, err, "timed-out transport must release admission")
	require.Equal(t, 30*time.Second, executionAdmissionTimeout)
}

func TestRunnerTurnAdmissionDeadlineReachesHTTP(t *testing.T) {
	t.Parallel()
	doer, host, port := testRunner(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			w.WriteHeader(http.StatusOK)
		}
	})
	backend := newTestGKEBackend(t, newGKEFakeDynamic(), doer, port)
	err := backend.RunTurn(t.Context(), gkeRecord(t, backend, uuid.New(), host), runTurnRequest{
		ThreadID: uuid.New(),
		AdmitSubmission: func(ctx context.Context, send func(context.Context) error) error {
			ctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			return send(ctx)
		},
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// The inactivity boundary governs submission, not execution of work the runtime
// already accepted. Model a runtime queue separately from the server-side queue.
func TestOrganizationExecutionAdmissionAllowsAcceptedRuntimeWorkAfterDisable(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "execution_accepted_before_disable")
	require.NoError(t, err)
	projectID, assistantID, _, _ := insertAssistantFixture(t, conn)
	core := newProvisioningCore(t, conn)
	accepted := make(chan struct{}, 1)
	var requests atomic.Int32
	doer, host, port := testRunner(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		accepted <- struct{}{}
		w.WriteHeader(http.StatusOK)
	})
	backend := newTestGKEBackend(t, newGKEFakeDynamic(), doer, port)
	runtime := gkeRecord(t, backend, assistantID, host)
	request := runTurnRequest{
		ThreadID:        uuid.New(),
		AdmitSubmission: core.admitExecutionSubmission(projectID, nil, time.Second),
	}
	require.NoError(t, backend.RunTurn(t.Context(), runtime, request))
	// Successful acknowledgement releases the lock; disable does not wait for the
	// separate runtime queue to execute or attempt to withdraw already accepted work.
	require.NoError(t, testrepo.New(conn).DisableDelegationOrganizationFixture(t.Context(), "org-test"))
	select {
	case <-accepted:
		// The runtime can now process its previously accepted turn.
	default:
		t.Fatal("runtime did not retain the accepted turn")
	}
	err = backend.RunTurn(t.Context(), runtime, request)
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	require.EqualValues(t, 1, requests.Load())
}
