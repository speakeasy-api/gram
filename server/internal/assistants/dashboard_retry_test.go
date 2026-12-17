package assistants

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/stretchr/testify/require"
)

// Mirror the shipped dashboard definition's trigger-scoped UUID identity. The
// regression must cover existing events, not only a newly introduced ID format.
type legacyDashboardRetryIngestor struct {
	core        *ServiceCore
	assistantID uuid.UUID
	calls       int
}

func (f *legacyDashboardRetryIngestor) IngestDirect(ctx context.Context, instanceID uuid.UUID, payload []byte, _ time.Time) (*bgtriggers.Task, error) {
	f.calls++
	var ev dashboardIngestPayload
	if err := json.Unmarshal(payload, &ev); err != nil {
		return nil, fmt.Errorf("decode dashboard retry payload: %w", err)
	}
	_, err := f.core.EnqueueTriggerTask(ctx, bgtriggers.Task{
		TargetKind:        bgtriggers.TargetKindAssistant,
		TargetRef:         f.assistantID.String(),
		DefinitionSlug:    sourceKindDashboard,
		EventID:           uuid.NewSHA1(uuid.NameSpaceURL, []byte(instanceID.String()+":"+ev.IdempotencyKey)).String(),
		CorrelationID:     ev.CorrelationID,
		EventJSON:         payload,
		RawPayload:        payload,
		TriggerInstanceID: instanceID.String(),
	})
	if err != nil {
		return nil, err
	}
	return &bgtriggers.Task{}, nil
}

func TestDashboardRetryPreservesLegacyUUIDAcrossReplacement(t *testing.T) {
	t.Parallel()
	for _, cancelEvents := range []bool{false, true} {
		name := "pending"
		if cancelEvents {
			name = "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, ctx, projectID, conn := newRBACServiceWithConn(t, "dashboard_retry_"+name)
			ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			ctx = authztest.WithExactGrants(t, ctx, assistantWriteGrant(projectID))
			managed, err := svc.core.EnableManagedAssistant(ctx, "org-test", projectID, "user-test", true)
			require.NoError(t, err)
			ingestor := &legacyDashboardRetryIngestor{core: svc.core, assistantID: managed.ID}
			svc.core.SetDashboardIngestor(ingestor)
			send := func(key string) DashboardSendResult {
				t.Helper()
				result, err := svc.core.SendDashboardMessage(ctx, projectID, managed.ID, "user-test", uuid.Nil, "hello", key, nil, nil)
				require.NoError(t, err)
				require.True(t, result.Accepted)
				return result
			}
			first := send("request-key")
			queries := assistantrepo.New(conn)
			eventParams := assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: first.ThreadID}
			original, err := queries.GetLatestAssistantThreadEventByThreadID(ctx, eventParams)
			require.NoError(t, err)
			legacyID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(original.TriggerInstanceID.UUID.String()+":request-key")).String()
			require.NoError(t, testrepo.New(conn).SetLegacyDashboardEventIdentityFixture(ctx, testrepo.SetLegacyDashboardEventIdentityFixtureParams{ID: original.ID, ProjectID: projectID, EventID: legacyID}))
			original, err = queries.GetLatestAssistantThreadEventByThreadID(ctx, eventParams)
			require.NoError(t, err)
			require.Equal(t, legacyID, original.EventID)
			// Same-root retries must reuse the original chat even if its response was lost.
			beforeRetry := ingestor.calls
			require.Equal(t, first, send("request-key"))
			require.Equal(t, beforeRetry+1, ingestor.calls, "active-root retries must recover a lost coordinator signal")
			require.NoError(t, testrepo.New(conn).DisableDelegationOrganizationFixture(ctx, "org-test"))
			_, err = adminrepo.New(conn).SuspendOrganizationTriggers(ctx, "org-test")
			require.NoError(t, err)
			if cancelEvents {
				require.NoError(t, adminrepo.New(conn).CancelOrganizationAssistantEvents(ctx, "org-test"))
			}
			_, err = adminrepo.New(conn).AdminEnableOrganization(ctx, "org-test")
			require.NoError(t, err)
			// Retrying a retired request does not itself grant replacement authority.
			before := ingestor.calls
			require.Equal(t, first, send("request-key"))
			require.Equal(t, before, ingestor.calls)
			replacement := send("new-request-key")
			require.NotEqual(t, first.ChatID, replacement.ChatID)
			newEvent, err := queries.GetLatestAssistantThreadEventByThreadID(ctx, assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: replacement.ThreadID})
			require.NoError(t, err)
			require.NotEqual(t, original.TriggerInstanceID, newEvent.TriggerInstanceID)
			before = ingestor.calls
			require.Equal(t, first, send("request-key"))
			require.Equal(t, before, ingestor.calls)
			preserved, err := queries.GetLatestAssistantThreadEventByThreadID(ctx, eventParams)
			require.NoError(t, err)
			require.Equal(t, original.ID, preserved.ID)
			require.Equal(t, original.EventID, preserved.EventID)
			if cancelEvents {
				require.Equal(t, "cancelled", preserved.Status)
			}
		})
	}
}

// Ingress may return a task even when final admission drops it.
type droppedDashboardRetryIngestor struct{}

func (droppedDashboardRetryIngestor) IngestDirect(context.Context, uuid.UUID, []byte, time.Time) (*bgtriggers.Task, error) {
	return &bgtriggers.Task{}, nil
}

func TestDashboardRetryReportsDroppedAdmission(t *testing.T) {
	t.Parallel()
	svc, ctx, projectID, _ := newRBACServiceWithConn(t, "dashboard_retry_dropped")
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ctx = authztest.WithExactGrants(t, ctx, assistantWriteGrant(projectID))
	managed, err := svc.core.EnableManagedAssistant(ctx, "org-test", projectID, "user-test", true)
	require.NoError(t, err)
	svc.core.SetDashboardIngestor(droppedDashboardRetryIngestor{})
	result, err := svc.core.SendDashboardMessage(ctx, projectID, managed.ID, "user-test", uuid.Nil, "hello", "dropped-request", nil, nil)
	require.NoError(t, err)
	require.False(t, result.Accepted)
	require.Equal(t, uuid.Nil, result.ThreadID)
}

func TestDashboardRequestIdentityIsScopedToSender(t *testing.T) {
	t.Parallel()
	svc, ctx, projectID, conn := newRBACServiceWithConn(t, "dashboard_sender_isolation")
	ctx = authztest.WithExactGrants(t, ctx, assistantWriteGrant(projectID))
	managed, err := svc.core.EnableManagedAssistant(ctx, "org-test", projectID, "user-test", true)
	require.NoError(t, err)
	svc.core.SetDashboardIngestor(&legacyDashboardRetryIngestor{core: svc.core, assistantID: managed.ID})
	send := func(user string) DashboardSendResult {
		t.Helper()
		result, err := svc.core.SendDashboardMessage(ctx, projectID, managed.ID, user, uuid.Nil, "hello", "shared-client-key", nil, nil)
		require.NoError(t, err)
		require.True(t, result.Accepted)
		return result
	}
	first := send("user-test")
	second := send("another-user")
	require.NotEqual(t, first.ChatID, second.ChatID)
	require.NotEqual(t, first.ThreadID, second.ThreadID)
	require.Equal(t, first, send("user-test"))
	require.Equal(t, second, send("another-user"))
	q := assistantrepo.New(conn)
	firstEvent, err := q.GetLatestAssistantThreadEventByThreadID(ctx, assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: first.ThreadID})
	require.NoError(t, err)
	secondEvent, err := q.GetLatestAssistantThreadEventByThreadID(ctx, assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{ProjectID: projectID, AssistantThreadID: second.ThreadID})
	require.NoError(t, err)
	require.NotEqual(t, firstEvent.EventID, secondEvent.EventID)
	require.Equal(t, bgtriggers.DashboardEventID(firstEvent.TriggerInstanceID.UUID, "user-test", "shared-client-key"), firstEvent.EventID)
	require.Equal(t, bgtriggers.DashboardEventID(secondEvent.TriggerInstanceID.UUID, "another-user", "shared-client-key"), secondEvent.EventID)
	require.NoError(t, testrepo.New(conn).DisableDelegationOrganizationFixture(ctx, "org-test"))
	_, err = adminrepo.New(conn).SuspendOrganizationTriggers(ctx, "org-test")
	require.NoError(t, err)
	_, err = adminrepo.New(conn).AdminEnableOrganization(ctx, "org-test")
	require.NoError(t, err)
	require.Equal(t, first, send("user-test"))
	require.Equal(t, second, send("another-user"))
}

func TestDashboardRequestIndexAcceptsOversizedPayloadIdentity(t *testing.T) {
	t.Parallel()
	svc, ctx, projectID, conn := newRBACServiceWithConn(t, "oversized_request_identity")
	ctx = authztest.WithExactGrants(t, ctx, assistantWriteGrant(projectID))
	managed, err := svc.core.EnableManagedAssistant(ctx, "org-test", projectID, "user-test", true)
	require.NoError(t, err)
	svc.core.SetDashboardIngestor(&legacyDashboardRetryIngestor{core: svc.core, assistantID: managed.ID})
	first, err := svc.core.SendDashboardMessage(ctx, projectID, managed.ID, "user-test", uuid.Nil, "hello", "seed-key", nil, nil)
	require.NoError(t, err)
	// Raw webhook payloads can carry these fields without dashboard API limits.
	// Independent random UUIDs keep the oversized values poorly compressible.
	var sender, key strings.Builder
	for range 2048 {
		sender.WriteString(uuid.NewString())
		key.WriteString(uuid.NewString())
	}
	payload, err := json.Marshal(map[string]string{"user_id": sender.String(), "idempotency_key": key.String()})
	require.NoError(t, err)
	q := assistantrepo.New(conn)
	_, err = q.InsertAssistantThreadEvent(ctx, assistantrepo.InsertAssistantThreadEventParams{
		AssistantThreadID: first.ThreadID, AssistantID: managed.ID, ProjectID: projectID,
		EventID: uuid.NewString(), CorrelationID: uuid.NewString(), Status: "cancelled",
		NormalizedPayloadJson: []byte(`{}`), SourcePayloadJson: payload,
	})
	require.NoError(t, err, "bounded index keys must accept oversized original payload values")
	found, err := q.FindDashboardMessageRequest(ctx, assistantrepo.FindDashboardMessageRequestParams{
		ProjectID: projectID, AssistantID: managed.ID, UserID: sender.String(), IdempotencyKey: key.String(),
	})
	require.NoError(t, err)
	require.Equal(t, first.ThreadID, found.ThreadID)
	require.Equal(t, first.ChatID, found.ChatID)
}
