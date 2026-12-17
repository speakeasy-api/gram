package admin

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

func TestOrganizationExecutionSuspensionRetainsDataAndDoesNotReplay(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{
		SessionID: "staff-session-placeholder", OIDCSubject: "staff-subject-placeholder",
		Name: "Test Operator", Email: "operator@example.test",
	})
	type fixture struct {
		org     string
		project uuid.UUID
	}
	fixtures := []fixture{{org: "org_suspension_example"}, {org: "org_other_example"}}
	for i := range fixtures {
		f := &fixtures[i]
		seedOrg(t, ctx, db, orgFixture{id: f.org, name: f.org, slug: f.org})
		f.project = seedProject(t, ctx, db, f.org, "execution")
		err := repo.New(db).AdminInsertExecutionSuspensionFixture(ctx, repo.AdminInsertExecutionSuspensionFixtureParams{ProjectID: f.project, OrganizationID: f.org})
		require.NoError(t, err)
	}
	baseline, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionTriggerInstanceUpdate)
	require.NoError(t, err)
	target := fixtures[0]
	for range 2 {
		_, err := service.DisableOrganization(ctx, &gen.DisableOrganizationPayload{ID: target.org})
		require.NoError(t, err)
	}
	count, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionTriggerInstanceUpdate)
	require.NoError(t, err)
	require.Equal(t, baseline+4, count, "one audit per changed identity, none on retry")
	entry, err := audittest.LatestAuditLogByAction(ctx, db, audit.ActionTriggerInstanceUpdate)
	require.NoError(t, err)
	require.Equal(t, "staff-subject-placeholder", entry.ActorID)
	require.Equal(t, "Test Operator", *entry.ActorDisplayName)
	before, err := audittest.DecodeAuditData(entry.BeforeSnapshot)
	require.NoError(t, err)
	after, err := audittest.DecodeAuditData(entry.AfterSnapshot)
	require.NoError(t, err)
	require.NotEqual(t, "suspended", before["Status"])
	require.Equal(t, "suspended", after["Status"])
	_, err = service.EnableOrganization(ctx, &gen.EnableOrganizationPayload{ID: target.org})
	require.NoError(t, err)
	for i, f := range fixtures {
		snapshot, err := repo.New(db).AdminGetExecutionSuspensionFixture(ctx, f.project)
		require.NoError(t, err)
		if i == 0 {
			require.Equal(t, []string{"completed", "failed", "cancelled", "cancelled"}, snapshot.Statuses)
			require.Equal(t, []string{"suspended", "suspended", "suspended", "suspended"}, snapshot.TriggerStatuses)
		} else {
			require.Equal(t, []string{"completed", "failed", "pending", "processing"}, snapshot.Statuses)
			require.Equal(t, []string{"active", "cancelled", "fired", "paused"}, snapshot.TriggerStatuses)
		}
		require.EqualValues(t, 4, snapshot.RetainedEvents)
	}
}

func TestOrganizationExecutionSuspensionAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const orgID = "org_suspension_rollback"
	seedOrg(t, ctx, db, orgFixture{id: orgID, name: "Rollback", slug: "rollback"})
	projectID := seedProject(t, ctx, db, orgID, "rollback")
	require.NoError(t, repo.New(db).AdminInsertExecutionSuspensionFixture(ctx, repo.AdminInsertExecutionSuspensionFixtureParams{ProjectID: projectID, OrganizationID: orgID}))
	require.NoError(t, audittest.RejectAction(ctx, db, audit.ActionTriggerInstanceUpdate))
	_, err := service.DisableOrganization(ctx, &gen.DisableOrganizationPayload{ID: orgID})
	require.Error(t, err)
	snapshot, err := repo.New(db).AdminGetExecutionSuspensionFixture(ctx, projectID)
	require.NoError(t, err)
	require.Equal(t, []string{"completed", "failed", "pending", "processing"}, snapshot.Statuses)
	require.Equal(t, []string{"active", "cancelled", "fired", "paused"}, snapshot.TriggerStatuses)
	state, err := repo.New(db).LockOrganizationAccess(ctx, orgID)
	require.NoError(t, err)
	require.False(t, state.DisabledAt.Valid)
}

func TestOrganizationExecutionHistoricalDisableRestore(t *testing.T) {
	t.Parallel()
	for _, rejectAudit := range []bool{false, true} {
		t.Run(fmt.Sprint("reject_audit=", rejectAudit), func(t *testing.T) {
			t.Parallel()
			ctx, service, db := newTestAdminService(t)
			ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{
				SessionID: "staff-session-placeholder", OIDCSubject: "staff-subject-placeholder",
				Name: "Test Operator", Email: "operator@example.test",
			})
			const orgID = "org_historical_disable"
			disabledAt := time.Now().Add(-24 * time.Hour)
			seedOrg(t, ctx, db, orgFixture{id: orgID, name: "Historical", slug: "historical", disabledAt: &disabledAt})
			projectID := seedProject(t, ctx, db, orgID, "historical")
			require.NoError(t, repo.New(db).AdminInsertExecutionSuspensionFixture(ctx, repo.AdminInsertExecutionSuspensionFixtureParams{ProjectID: projectID, OrganizationID: orgID}))
			if rejectAudit {
				require.NoError(t, audittest.RejectAction(ctx, db, audit.ActionTriggerInstanceUpdate))
			}
			_, err := service.EnableOrganization(ctx, &gen.EnableOrganizationPayload{ID: orgID})
			if rejectAudit {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			snapshot, err := repo.New(db).AdminGetExecutionSuspensionFixture(ctx, projectID)
			require.NoError(t, err)
			state, err := repo.New(db).LockOrganizationAccess(ctx, orgID)
			require.NoError(t, err)
			require.Equal(t, rejectAudit, state.DisabledAt.Valid)
			require.EqualValues(t, 4, snapshot.RetainedEvents)
			if rejectAudit {
				require.Equal(t, []string{"completed", "failed", "pending", "processing"}, snapshot.Statuses)
				require.Equal(t, []string{"active", "cancelled", "fired", "paused"}, snapshot.TriggerStatuses)
			} else {
				require.Equal(t, []string{"completed", "failed", "cancelled", "cancelled"}, snapshot.Statuses)
				require.Equal(t, []string{"suspended", "suspended", "suspended", "suspended"}, snapshot.TriggerStatuses)
				entry, err := audittest.LatestAuditLogByAction(ctx, db, audit.ActionTriggerInstanceUpdate)
				require.NoError(t, err)
				require.Equal(t, "staff-subject-placeholder", entry.ActorID)
				require.Equal(t, "Test Operator", *entry.ActorDisplayName)
			}
		})
	}
}

func TestOrganizationExecutionPreservesTerminalWakeOutcomes(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const orgID = "org_wake_history"
	seedOrg(t, ctx, db, orgFixture{id: orgID, name: "Wake history", slug: "wake-history"})
	projectID := seedProject(t, ctx, db, orgID, "wakes")
	wakes := make(map[string]triggerrepo.TriggerInstance)
	for _, status := range []string{"active", "fired", "cancelled"} {
		row, err := triggerrepo.New(db).CreateTriggerInstance(ctx, triggerrepo.CreateTriggerInstanceParams{
			OrganizationID: orgID, ProjectID: projectID, DefinitionSlug: "wake", Name: status,
			TargetKind: "assistant", TargetRef: uuid.NewString(), TargetDisplay: "Example", ConfigJson: []byte(`{}`), Status: status,
		})
		require.NoError(t, err)
		wakes[status] = row
	}
	_, err := service.DisableOrganization(ctx, &gen.DisableOrganizationPayload{ID: orgID})
	require.NoError(t, err)
	_, err = service.EnableOrganization(ctx, &gen.EnableOrganizationPayload{ID: orgID})
	require.NoError(t, err)
	for status, before := range wakes {
		after, err := triggerrepo.New(db).GetTriggerInstanceByID(ctx, triggerrepo.GetTriggerInstanceByIDParams{ID: before.ID, ProjectID: projectID})
		require.NoError(t, err)
		if status == "active" {
			require.Equal(t, "suspended", after.Status)
		} else {
			require.Equal(t, before, after)
		}
	}
	count, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionTriggerInstanceUpdate)
	require.NoError(t, err)
	require.EqualValues(t, 1, count, "only the outstanding wake is changed and audited")
}
