package triggers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	webhooksv1 "github.com/speakeasy-api/gram/infra/gen/gram/webhooks/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/admin"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

func TestOrganizationSuspensionEventsRetryAfterRestore(t *testing.T) {
	t.Parallel()
	for name, failBeforeRestore := range map[string]bool{"first delivery after restore": false, "failed cleanup then restore": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newIdentityFixture(t)
			ctx := t.Context()
			const org = "org-trigger-test"
			q := triggerrepo.New(f.db)
			create := func(slug string) triggerrepo.TriggerInstance {
				row, err := q.CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{OrganizationID: org, ProjectID: f.projectID, DefinitionSlug: slug, Name: "Suspension event fixture", TargetKind: triggers.TargetKindNoop, TargetRef: uuid.NewString(), TargetDisplay: "Fixture", ConfigJson: []byte(`{}`), Status: triggers.StatusActive})
				require.NoError(t, err)
				return row
			}
			cron := create(triggers.DefinitionSlugCron)
			wake := create(triggers.DefinitionSlugWake)
			deletedCron := create(triggers.DefinitionSlugCron)
			deletedWake := create(triggers.DefinitionSlugWake)
			for _, row := range []triggerrepo.TriggerInstance{deletedCron, deletedWake} {
				_, err := q.DeleteTriggerInstance(ctx, triggerrepo.DeleteTriggerInstanceParams{ID: row.ID, ProjectID: f.projectID})
				require.NoError(t, err)
			}
			access, err := adminrepo.New(f.db).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: org, Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
			require.NoError(t, err)
			// Disable writers commit this terminal mutation with the fence and audit event.
			// Remote cleanup must never repeat the mutation.
			require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, org))
			disabledAt := access.DisabledAt.Time
			snapshot, err := json.Marshal(audit.OrganizationAccessSnapshot{DisabledAt: &disabledAt})
			require.NoError(t, err)
			payload := events.AuditLogCreatedPayloadV1{OrganizationID: org, SubjectID: org, SubjectType: "organization", Action: string(audit.ActionOrganizationDisabled), AfterSnapshot: snapshot}
			event := func() *webhooksv1.Event {
				raw, err := json.Marshal(payload)
				require.NoError(t, err)
				eventType := string(events.OrganizationAccessV1.EventType())
				orgID := org
				return webhooksv1.Event_builder{OrganizationId: &orgID, EventType: &eventType, Payload: raw}.Build()
			}
			scheduleID := func(row triggerrepo.TriggerInstance) string {
				return "v1:trigger-cron-workflow/schedule:" + row.ID.String()
			}
			schedules := &suspensionScheduleClient{fail: true, beforeCleanup: func() {}, liveSchedules: map[string]bool{scheduleID(cron): true, scheduleID(deletedCron): true}}
			temporalClient := &suspensionTemporalClient{fail: true, schedules: schedules, beforeCleanup: func() {}, liveWakes: map[string]bool{triggers.TriggerWakeWorkflowID(wake.ID): true, triggers.TriggerWakeWorkflowID(deletedWake.ID): true}}
			handler := triggers.NewOrganizationSuspensionHandler(testenv.NewLogger(t), f.db, tenv.NewEnvironment(temporalClient, "test", "test"))
			if failBeforeRestore {
				require.ErrorIs(t, handler.Handle(ctx, event(), gcp.MessageMetadata{}), errSuspensionUnavailable)
				require.Len(t, schedules.liveSchedules, 2)
				require.Len(t, temporalClient.liveWakes, 2)
			}
			_, err = adminrepo.New(f.db).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: org, Enabled: true, ExpectedDisabledAt: access.DisabledAt})
			require.NoError(t, err)
			replacementCron := create(triggers.DefinitionSlugCron)
			replacementWake := create(triggers.DefinitionSlugWake)
			freshWebhook := create(triggers.DefinitionSlugGithub)
			schedules.liveSchedules[scheduleID(replacementCron)] = true
			temporalClient.liveWakes[triggers.TriggerWakeWorkflowID(replacementWake.ID)] = true
			schedules.fail = false
			temporalClient.fail = false
			for attempt := range 2 {
				schedules.deleted = nil
				temporalClient.wakes = nil
				require.NoError(t, handler.Handle(ctx, event(), gcp.MessageMetadata{}))
				if attempt == 0 {
					require.ElementsMatch(t, []string{scheduleID(cron), scheduleID(deletedCron)}, schedules.deleted)
					require.ElementsMatch(t, []string{triggers.TriggerWakeWorkflowID(wake.ID), triggers.TriggerWakeWorkflowID(deletedWake.ID)}, temporalClient.wakes)
				} else {
					require.Empty(t, schedules.deleted, "completed cleanup must not repeat")
					require.Empty(t, temporalClient.wakes)
				}
				require.Equal(t, map[string]bool{scheduleID(replacementCron): true}, schedules.liveSchedules)
				require.Equal(t, map[string]bool{triggers.TriggerWakeWorkflowID(replacementWake.ID): true}, temporalClient.liveWakes)
				for _, row := range []triggerrepo.TriggerInstance{replacementCron, replacementWake, freshWebhook} {
					got, err := q.GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: row.ID, ProjectID: f.projectID})
					require.NoError(t, err)
					require.Equal(t, triggers.StatusActive, got.Status)
					require.Equal(t, row.UpdatedAt, got.UpdatedAt, "cleanup must not re-mutate live configuration")
				}
			}
			// A later disable episode also cannot discard cleanup of earlier IDs.
			_, err = adminrepo.New(f.db).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: org, Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
			require.NoError(t, err)
			require.NoError(t, q.SuspendOrganizationTriggerInstances(ctx, org))
			require.NoError(t, handler.Handle(ctx, event(), gcp.MessageMetadata{}))
			require.Empty(t, schedules.liveSchedules)
			require.Empty(t, temporalClient.liveWakes)

			schedules.deleted = nil
			temporalClient.wakes = nil
			payload.OrganizationID = "different-organization"
			require.NoError(t, handler.Handle(ctx, event(), gcp.MessageMetadata{}))
			payload.OrganizationID = org
			payload.Action = string(audit.ActionOrganizationEnabled)
			require.NoError(t, handler.Handle(ctx, event(), gcp.MessageMetadata{}))
			require.Empty(t, schedules.deleted, "invalid or unrelated events must not touch schedules")
			require.Empty(t, temporalClient.wakes)
		})
	}
}

// Historical schedules must get a durable wakeup even when access was already disabled.
func TestRepeatedDisablePublishesSuspensionCleanup(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	ctx := t.Context()
	const org = "org-trigger-test"
	_, err := adminrepo.New(f.db).SetOrganizationAccess(ctx, adminrepo.SetOrganizationAccessParams{ID: org, Enabled: false, ExpectedDisabledAt: pgtype.Timestamptz{}})
	require.NoError(t, err)
	cron, err := triggerrepo.New(f.db).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{OrganizationID: org, ProjectID: f.projectID, DefinitionSlug: triggers.DefinitionSlugCron, Name: "Historical schedule", TargetKind: triggers.TargetKindNoop, TargetRef: uuid.NewString(), TargetDisplay: "Fixture", ConfigJson: []byte(`{}`), Status: triggers.StatusActive})
	require.NoError(t, err)
	for range 2 {
		tx := testenv.BeginTx(t, ctx, f.db)
		_, err = admin.SetOrganizationAccessTx(ctx, tx, audit.NewLogger(), org, false, urn.NewPrincipal(urn.PrincipalTypeSystem, "test"), nil)
		if err != nil {
			_ = tx.Rollback(ctx)
		}
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
	}
	q := auditrepo.New(f.db)
	count, err := q.CountPublishOutboxByOrgAndEvent(ctx, auditrepo.CountPublishOutboxByOrgAndEventParams{OrganizationID: org, EventType: string(events.OrganizationAccessV1.EventType())})
	require.NoError(t, err)
	require.Zero(t, count, "unchanged access must not publish another organization-disable audit")
	count, err = q.CountPublishOutboxByOrgAndEvent(ctx, auditrepo.CountPublishOutboxByOrgAndEventParams{OrganizationID: org, EventType: string(events.TriggerInstanceV1.EventType())})
	require.NoError(t, err)
	require.EqualValues(t, 1, count, "changed identity emits exactly one durable suspension audit")
	raw, err := q.GetLatestOutboxPayloadByOrg(ctx, auditrepo.GetLatestOutboxPayloadByOrgParams{OrganizationID: org, EventType: string(events.TriggerInstanceV1.EventType())})
	require.NoError(t, err)
	event := new(webhooksv1.Event)
	require.NoError(t, proto.Unmarshal(raw, event))
	scheduleID := "v1:trigger-cron-workflow/schedule:" + cron.ID.String()
	schedules := &suspensionScheduleClient{beforeCleanup: func() {}, liveSchedules: map[string]bool{scheduleID: true}}
	temporalClient := &suspensionTemporalClient{schedules: schedules, beforeCleanup: func() {}, liveWakes: map[string]bool{}}
	handler := triggers.NewOrganizationSuspensionHandler(testenv.NewLogger(t), f.db, tenv.NewEnvironment(temporalClient, "test", "test"))
	for range 2 {
		require.NoError(t, handler.Handle(ctx, event, gcp.MessageMetadata{}))
	}
	require.Empty(t, schedules.liveSchedules)
	require.Equal(t, []string{scheduleID}, schedules.deleted, "receipt prevents duplicate remote cleanup")
}

func TestPendingSuspensionReconciliationWithoutAuditDelivery(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	cron := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusSuspended, `{}`)
	schedules := &suspensionScheduleClient{beforeCleanup: func() {}, liveSchedules: map[string]bool{"v1:trigger-cron-workflow/schedule:" + cron.ID.String(): true}}
	handler := triggers.NewOrganizationSuspensionHandler(testenv.NewLogger(t), f.db, tenv.NewEnvironment(&suspensionTemporalClient{schedules: schedules}, "test", "test"))
	cursor, err := handler.ReconcileSuspensions(t.Context(), "")
	require.NoError(t, err)
	require.Equal(t, "org-trigger-test", cursor)
	require.Empty(t, schedules.liveSchedules)
	got, err := triggerrepo.New(f.db).GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: cron.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.True(t, got.SuspensionCleanupCompletedAt.Valid)
	cursor, err = handler.ReconcileSuspensions(t.Context(), cursor)
	require.NoError(t, err)
	require.Empty(t, cursor)
	schedules.deleted = nil
	// The first receipt cannot rule out an earlier timed-out create arriving late.
	scheduleID := "v1:trigger-cron-workflow/schedule:" + cron.ID.String()
	schedules.liveSchedules[scheduleID] = true
	active := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusActive, `{}`)
	activeID := "v1:trigger-cron-workflow/schedule:" + active.ID.String()
	schedules.liveSchedules[activeID] = true
	_, err = handler.ReconcileSuspensions(t.Context(), cursor)
	require.NoError(t, err)
	require.Equal(t, []string{scheduleID}, schedules.deleted)
	require.Equal(t, map[string]bool{activeID: true}, schedules.liveSchedules,
		"late creation is removed without touching the active replacement")
}

// A v4 pivot is almost always above clustered production v7 IDs. Continuation
// must use IDs actually attempted, not randomness in the UUID address space.
func TestPendingSuspensionReconciliationAdvancesPastUnhealthyUUIDv7Prefix(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	q := triggerrepo.New(f.db)
	schedules := &suspensionScheduleClient{beforeCleanup: func() {}, stalledIDs: make(map[string]bool)}
	// Eighteen two-second attempts exceed the production per-organization
	// thirty-second budget. Shorten each test delivery instead of waiting 36s.
	const unhealthyCount = 18
	var retired []triggerrepo.TriggerInstance
	for range unhealthyCount + 1 {
		row := f.seedTrigger(t, triggers.DefinitionSlugCron, triggers.StatusSuspended, `{}`)
		require.Equal(t, uuid.Version(7), row.ID.Version())
		retired = append(retired, row)
	}
	// Rows generated within the same millisecond need not sort by insertion
	// order. Define the unhealthy prefix by the actual SQL UUID ordering.
	slices.SortFunc(retired, func(a, b triggerrepo.TriggerInstance) int { return bytes.Compare(a.ID[:], b.ID[:]) })
	healthy := retired[unhealthyCount]
	retired = retired[:unhealthyCount]
	for _, row := range retired {
		schedules.stalledIDs["v1:trigger-cron-workflow/schedule:"+row.ID.String()] = true
	}

	healthySchedule := "v1:trigger-cron-workflow/schedule:" + healthy.ID.String()
	schedules.liveSchedules = map[string]bool{healthySchedule: true}
	handler := triggers.NewOrganizationSuspensionHandler(testenv.NewLogger(t), f.db, tenv.NewEnvironment(&suspensionTemporalClient{schedules: schedules}, "test", "test"))
	cursor := ""
	for range 2 * (unhealthyCount + 1) {
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		next, err := handler.ReconcileSuspensions(ctx, cursor)
		cancel()
		if err != nil {
			require.ErrorIs(t, err, context.DeadlineExceeded)
		}
		cursor = next
		if !schedules.liveSchedules[healthySchedule] {
			break
		}
	}
	require.False(t, schedules.liveSchedules[healthySchedule], "later healthy v7 IDs must make progress across bounded sweeps")
	got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: healthy.ID, ProjectID: f.projectID})
	require.NoError(t, err)
	require.True(t, got.SuspensionCleanupCompletedAt.Valid)
	for _, row := range retired {
		got, err := q.GetTriggerInstanceByID(t.Context(), triggerrepo.GetTriggerInstanceByIDParams{ID: row.ID, ProjectID: f.projectID})
		require.NoError(t, err)
		require.False(t, got.SuspensionCleanupCompletedAt.Valid, "unhealthy identities remain durably pending")
	}
	// Completion of the suffix wraps to the real oldest pending ID; failed work
	// is retried, not silently abandoned after the continuation passes it.
	schedules.deleted = nil
	for range 4 {
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		next, err := handler.ReconcileSuspensions(ctx, cursor)
		cancel()
		if err != nil {
			require.ErrorIs(t, err, context.DeadlineExceeded)
		}
		cursor = next
	}
	require.Contains(t, schedules.deleted, "v1:trigger-cron-workflow/schedule:"+retired[0].ID.String())
	require.NotContains(t, schedules.deleted, healthySchedule, "completed receipt must suppress repeat cleanup")
}
