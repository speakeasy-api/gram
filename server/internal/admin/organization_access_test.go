package admin

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

func TestDashboardOrganizationAccessWritesRecordAdminActor(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{
		SessionID: "staff-session-placeholder", OIDCSubject: "staff-subject-placeholder",
		Name: "Test Operator", Email: "operator@example.test",
	})
	seedOrg(t, ctx, db, orgFixture{id: "org_access_actor_placeholder", name: "Access Test", slug: "access-test"})

	disabled, err := service.DisableOrganization(ctx, &gen.DisableOrganizationPayload{ID: "org_access_actor_placeholder"})
	require.NoError(t, err)
	require.NotNil(t, disabled.DisabledAt)
	entry, err := audittest.LatestAuditLogByAction(ctx, db, audit.ActionOrganizationDisabled)
	require.NoError(t, err)
	require.Equal(t, "org_access_actor_placeholder", entry.OrganizationID)
	require.Equal(t, "staff-subject-placeholder", entry.ActorID)
	require.Equal(t, "Test Operator", *entry.ActorDisplayName)

	enabled, err := service.EnableOrganization(ctx, &gen.EnableOrganizationPayload{ID: "org_access_actor_placeholder"})
	require.NoError(t, err)
	require.Nil(t, enabled.DisabledAt)
	entry, err = audittest.LatestAuditLogByAction(ctx, db, audit.ActionOrganizationEnabled)
	require.NoError(t, err)
	require.Equal(t, "org_access_actor_placeholder", entry.OrganizationID)
	require.Equal(t, "staff-subject-placeholder", entry.ActorID)
	require.Equal(t, "Test Operator", *entry.ActorDisplayName)
}

func TestOrganizationAccessRedundantWritesPreserveLifecycle(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"warning_pending", "disabled_restorable", "disabled_retrievable", "purging", "purged"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx, service, db := newTestAdminService(t)
			const org = "org_access_redundant_placeholder"
			original := time.Date(2026, time.February, 2, 3, 4, 5, 0, time.UTC)
			var disabledAt *time.Time
			if phase != "warning_pending" {
				disabledAt = &original
			}
			seedOrg(t, ctx, db, orgFixture{id: org, name: "Redundant Access", slug: "redundant-access", whitelisted: true, disabledAt: disabledAt})
			encoded, err := json.Marshal(OrganizationLifecycleState{State: phase, Generation: 4, EpisodeID: "episode-placeholder", PlannedDisableAt: &original})
			require.NoError(t, err)
			_, err = repo.New(db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: org, Generation: 4, State: encoded})
			require.NoError(t, err)

			if disabledAt == nil {
				result, err := service.EnableOrganization(ctx, &gen.EnableOrganizationPayload{ID: org})
				require.NoError(t, err)
				require.Nil(t, result.DisabledAt)
			} else {
				project := seedProject(t, ctx, db, org, "historical-execution")
				require.NoError(t, repo.New(db).AdminInsertExecutionSuspensionFixture(ctx, repo.AdminInsertExecutionSuspensionFixtureParams{ProjectID: project, OrganizationID: org}))
				_, err := service.DisableOrganization(ctx, &gen.DisableOrganizationPayload{ID: org})
				require.NoError(t, err)
				state := readOrgState(t, ctx, db, org)
				require.True(t, state.DisabledAt.Valid)
				require.WithinDuration(t, original, state.DisabledAt.Time, 0)
				require.True(t, state.Whitelisted)

				const other = "org_access_batch_placeholder"
				seedOrg(t, ctx, db, orgFixture{id: other, name: "Batch Access", slug: "batch-access", whitelisted: true})
				result, err := service.BulkDisableOrganizations(ctx, &gen.BulkDisableOrganizationsPayload{Ids: []string{other, org}})
				require.NoError(t, err)
				require.ElementsMatch(t, []string{org, other}, result.DisabledIds)
				require.Empty(t, result.MissingIds)
				state = readOrgState(t, ctx, db, org)
				require.WithinDuration(t, original, state.DisabledAt.Time, 0)
				require.False(t, state.Whitelisted)
				otherState := readOrgState(t, ctx, db, other)
				require.True(t, otherState.DisabledAt.Valid)
				require.False(t, otherState.Whitelisted)
				count, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionOrganizationWhitelistUpdated)
				require.NoError(t, err)
				require.EqualValues(t, 2, count)
				execution, err := repo.New(db).AdminGetExecutionSuspensionFixture(ctx, project)
				require.NoError(t, err)
				require.Equal(t, []string{"completed", "failed", "cancelled", "cancelled"}, execution.Statuses)
				require.Equal(t, []string{"suspended", "suspended", "suspended", "suspended"}, execution.TriggerStatuses)
				count, err = audittest.AuditLogCountByAction(ctx, db, audit.ActionTriggerInstanceUpdate)
				require.NoError(t, err)
				require.EqualValues(t, 4, count, "repeated disables reconcile execution exactly once")
			}
			after, err := repo.New(db).GetOrganizationLifecycle(ctx, org)
			require.NoError(t, err)
			require.EqualValues(t, 4, after.Generation)
			require.JSONEq(t, string(encoded), string(after.State))
			count, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionOrganizationEnabled)
			require.NoError(t, err)
			require.Zero(t, count)
			count, err = audittest.AuditLogCountByAction(ctx, db, audit.ActionOrganizationDisabled)
			require.NoError(t, err)
			if disabledAt == nil {
				require.Zero(t, count)
			} else {
				require.EqualValues(t, 1, count)
			}
		})
	}
}
