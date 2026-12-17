package assistants

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	bgtriggers "github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestDashboardAdapterThreadContext(t *testing.T) {
	t.Parallel()

	got, err := dashboardAdapter{}.ThreadContext([]byte(`{"user_id":"user-1"}`))
	require.NoError(t, err)
	require.Contains(t, got, "Speakeasy dashboard")
	require.Contains(t, got, "user-1")
}

func TestDashboardAdapterDecodeTurn(t *testing.T) {
	t.Parallel()

	got, err := dashboardAdapter{}.DecodeTurn(assistantThreadEventRecord{
		EventID:               "evt-1",
		NormalizedPayloadJSON: []byte(`{"text":"what are my top errors?","user_id":"user-1"}`),
	})
	require.NoError(t, err)
	require.Contains(t, got, "evt-1")
	require.Contains(t, got, "user-1")
	require.Contains(t, got, "what are my top errors?")
	// No event timestamp → no Timestamp line (zero value is omitted).
	require.NotContains(t, got, "Timestamp:")
}

func TestDashboardAdapterDecodeTurnStampsTimestamp(t *testing.T) {
	t.Parallel()

	event := assistantThreadEventRecord{
		EventID:               "evt-1",
		CreatedAt:             time.Date(2026, time.June, 6, 23, 36, 22, 0, time.UTC),
		NormalizedPayloadJSON: []byte(`{"text":"what are my top errors?","user_id":"user-1"}`),
	}

	got, err := dashboardAdapter{}.DecodeTurn(event)
	require.NoError(t, err)
	require.Contains(t, got, "Timestamp: 2026-06-06T23:36:22Z")

	// Re-decoding the same event must be byte-identical: the capture matcher
	// compares stored content against replayed content, so a non-deterministic
	// decode would open a spurious new generation on every retry/replay.
	again, err := dashboardAdapter{}.DecodeTurn(event)
	require.NoError(t, err)
	require.Equal(t, got, again)
}

// A non-UTC event clock is normalized to UTC in the stamp.
func TestDashboardAdapterDecodeTurnStampsTimestampInUTC(t *testing.T) {
	t.Parallel()

	loc := time.FixedZone("west", -3*60*60)
	event := assistantThreadEventRecord{
		EventID:               "evt-1",
		CreatedAt:             time.Date(2026, time.June, 6, 23, 36, 22, 0, loc),
		NormalizedPayloadJSON: []byte(`{"text":"hi"}`),
	}

	got, err := dashboardAdapter{}.DecodeTurn(event)
	require.NoError(t, err)
	require.Contains(t, got, "Timestamp: 2026-06-07T02:36:22Z")
}

// Dashboard messages reach the assistant through the trigger dispatch path, so
// enabling the managed assistant must stand up a direct-ingress trigger instance
// pointing at it, and disabling must tear it down.
func TestManagedAssistantDashboardTriggerLifecycle(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_dashboard_trigger")
	require.NoError(t, err)
	ctx := t.Context()

	core := newProvisioningCore(t, conn)
	projectID := newProvisioningProject(t, conn, "dash-trigger")

	managed, err := core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err)

	target := triggerrepo.ListActiveTriggerInstancesByTargetParams{
		ProjectID:      projectID,
		DefinitionSlug: sourceKindDashboard,
		TargetKind:     bgtriggers.TargetKindAssistant,
		TargetRef:      managed.ID.String(),
	}

	instances, err := triggerrepo.New(conn).ListActiveTriggerInstancesByTarget(ctx, target)
	require.NoError(t, err)
	require.Len(t, instances, 1, "enable provisions one dashboard trigger instance")
	require.Equal(t, bgtriggers.KindDirect, mustDefinitionKind(t, instances[0].DefinitionSlug))

	require.NoError(t, core.DisableManagedAssistant(ctx, projectID, urn.NewPrincipal(urn.PrincipalTypeUser, "test-user"), nil))

	instances, err = triggerrepo.New(conn).ListActiveTriggerInstancesByTarget(ctx, target)
	require.NoError(t, err)
	require.Empty(t, instances, "disable tears the dashboard trigger instance down")
}

// Managed assistants provisioned before dashboard ingress existed have no
// dashboard trigger. The enable fast path is idempotent, so re-enabling heals a
// missing trigger rather than returning early without one.
func TestEnableManagedAssistantHealsMissingDashboardTrigger(t *testing.T) {
	t.Parallel()

	conn, err := assistantsInfra.CloneTestDatabase(t, "assistants_dashboard_trigger_heal")
	require.NoError(t, err)
	ctx := t.Context()

	core := newProvisioningCore(t, conn)
	projectID := newProvisioningProject(t, conn, "dash-heal")

	managed, err := core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err)

	target := triggerrepo.ListActiveTriggerInstancesByTargetParams{
		ProjectID:      projectID,
		DefinitionSlug: sourceKindDashboard,
		TargetKind:     bgtriggers.TargetKindAssistant,
		TargetRef:      managed.ID.String(),
	}

	instances, err := triggerrepo.New(conn).ListActiveTriggerInstancesByTarget(ctx, target)
	require.NoError(t, err)
	require.Len(t, instances, 1)

	// Simulate the pre-ingress state by tearing the trigger down out of band.
	_, err = triggerrepo.New(conn).DeleteTriggerInstance(ctx, triggerrepo.DeleteTriggerInstanceParams{
		ID:        instances[0].ID,
		ProjectID: projectID,
	})
	require.NoError(t, err)

	instances, err = triggerrepo.New(conn).ListActiveTriggerInstancesByTarget(ctx, target)
	require.NoError(t, err)
	require.Empty(t, instances)

	healed, err := core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err)
	require.Equal(t, managed.ID, healed.ID, "re-enable returns the existing managed assistant")

	instances, err = triggerrepo.New(conn).ListActiveTriggerInstancesByTarget(ctx, target)
	require.NoError(t, err)
	require.Len(t, instances, 1, "re-enable re-provisions the dashboard trigger")
}

func mustDefinitionKind(t *testing.T, slug string) bgtriggers.Kind {
	t.Helper()
	def, ok := bgtriggers.GetDefinition(slug)
	require.True(t, ok, "definition %q registered", slug)
	return def.Kind
}

// buildAssistantEventPayload maps a dispatched dashboard Task to the assistant
// thread event shape: dashboard source kind, a source ref carrying the user id,
// and the message as the normalized payload.
func TestBuildAssistantEventPayloadDashboard(t *testing.T) {
	t.Parallel()

	payload := []byte(`{"text":"what are my top errors?","user_id":"user-1"}`)
	kind, sourceRef, normalized, source, err := buildAssistantEventPayload(bgtriggers.Task{
		DefinitionSlug: sourceKindDashboard,
		EventJSON:      payload,
		RawPayload:     payload,
	})
	require.NoError(t, err)
	require.Equal(t, sourceKindDashboard, kind)
	require.JSONEq(t, `{"user_id":"user-1"}`, string(sourceRef))
	require.Equal(t, payload, normalized)
	require.JSONEq(t, string(payload), string(source))
}

func TestDashboardIngressBackgroundRepairRequiresExplicitRestoration(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "dashboard_suspended_authority")
	require.NoError(t, err)
	ctx := t.Context()
	core := newProvisioningCore(t, conn)
	projectID := newProvisioningProject(t, conn, "dash-suspended")
	managed, err := core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err)
	original, err := core.resolveDashboardTriggerInstance(ctx, "org-test", projectID, managed.ID, managed.Name)
	require.NoError(t, err)
	_, err = adminrepo.New(conn).SuspendOrganizationTriggers(ctx, "org-test")
	require.NoError(t, err)
	_, err = core.resolveDashboardTriggerInstance(ctx, "org-test", projectID, managed.ID, managed.Name)
	require.ErrorContains(t, err, "explicitly create a replacement")
	instances, err := triggerrepo.New(conn).ListTriggerInstances(ctx, projectID)
	require.NoError(t, err)
	require.Len(t, instances, 1)
	require.Equal(t, "suspended", instances[0].Status)
	_, err = core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.NoError(t, err, "explicit configuration can provision a fresh root")
	resolved, err := core.resolveDashboardTriggerInstance(ctx, "org-test", projectID, managed.ID, managed.Name)
	require.NoError(t, err)
	require.NotEqual(t, original, resolved)

}

func TestManagedIngressProvisioningWaitsForOrganizationAdmission(t *testing.T) {
	t.Parallel()
	conn, err := assistantsInfra.CloneTestDatabase(t, "managed_ingress_admission")
	require.NoError(t, err)
	projectID := newProvisioningProject(t, conn, "dash-disabled")
	core := newProvisioningCore(t, conn)
	tx := testenv.BeginTx(t, t.Context(), conn)
	require.NoError(t, testrepo.New(tx).DisableDelegationOrganizationFixture(t.Context(), "org-test"))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = core.EnableManagedAssistant(ctx, "org-test", projectID, "user-1", true)
	require.Error(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	_, err = core.EnableManagedAssistant(t.Context(), "org-test", projectID, "user-1", true)
	require.ErrorIs(t, err, errOrganizationExecutionDisabled)
	instances, err := triggerrepo.New(conn).ListTriggerInstances(t.Context(), projectID)
	require.NoError(t, err)
	require.Empty(t, instances)
}
