package activities_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/events"

	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestOrganizationDisableWritersSuspendExecutionAtomically(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"membership-cap", "workos"} {
		for _, rejectAudit := range []bool{false, true} {
			name := writer
			if rejectAudit {
				name += "-audit-failure"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				conn := newOrgEventsTestConn(t, "execution_"+strings.ReplaceAll(name, "-", "_"))
				const orgID = "org_execution_example"
				const workosID = "org_workos_execution_example"
				seedWorkOSOrganization(t, ctx, conn, orgID, workosID)
				project, err := projectsrepo.New(conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
					Name: "Execution example", Slug: "execution-example", OrganizationID: orgID,
				})
				require.NoError(t, err)
				require.NoError(t, adminrepo.New(conn).AdminInsertExecutionSuspensionFixture(ctx, adminrepo.AdminInsertExecutionSuspensionFixtureParams{ProjectID: project.ID, OrganizationID: orgID}))
				var event events.Event
				actor := "workos"
				parentAction := audit.ActionOrganizationDisabled
				if writer == "membership-cap" {
					seedWorkOSOrganization(t, ctx, conn, "org_execution_first", "org_workos_execution_first")
					seedWorkOSUser(t, ctx, conn, "user_execution_example", "user_workos_execution_example")
					require.NoError(t, deliverMembershipCreated(t, ctx, conn, "org_workos_execution_first", "user_workos_execution_example", "FIRST"))
					event = membershipCreatedEvent(t, workosID, "user_workos_execution_example", "SECOND")
					actor = "organization-cap"
					parentAction = audit.ActionOrganizationDisabledByMembershipCap
				} else {
					event = events.Event{
						ID: "event_execution_delete", Event: "organization.deleted", CreatedAt: time.Now(),
						Data: []byte(`{"id":"` + workosID + `","object":"organization","external_id":"` + orgID + `","updated_at":"2026-05-07T12:00:00Z"}`),
					}
				}
				baseline, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionTriggerInstanceUpdate)
				require.NoError(t, err)
				if rejectAudit {
					require.NoError(t, audittest.RejectAction(ctx, conn, audit.ActionTriggerInstanceUpdate))
				}
				err = deliverEvent(ctx, testenv.NewLogger(t), conn, workosID, event)
				if rejectAudit {
					require.Error(t, err)
					require.False(t, organizationDisabled(t, ctx, conn, orgID))
				} else {
					require.NoError(t, err)
					require.NoError(t, deliverEvent(ctx, testenv.NewLogger(t), conn, workosID, event))
					require.True(t, organizationDisabled(t, ctx, conn, orgID))
					count, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionTriggerInstanceUpdate)
					require.NoError(t, err)
					require.Equal(t, baseline+4, count)
					entry, err := audittest.LatestAuditLogByAction(ctx, conn, audit.ActionTriggerInstanceUpdate)
					require.NoError(t, err)
					require.Equal(t, actor, entry.ActorID)
					require.Equal(t, "system", entry.ActorType)
					require.Equal(t, string(audit.SurfaceSystem), *entry.ActingSurface)
					parent, err := audittest.LatestAuditLogByAction(ctx, conn, parentAction)
					require.NoError(t, err)
					require.Equal(t, orgID, parent.SubjectID)
					require.Equal(t, actor, parent.ActorID)
				}
				snapshot, err := adminrepo.New(conn).AdminGetExecutionSuspensionFixture(ctx, project.ID)
				require.NoError(t, err)
				if rejectAudit {
					require.Equal(t, []string{"completed", "failed", "pending", "processing"}, snapshot.Statuses)
					require.Equal(t, []string{"active", "cancelled", "fired", "paused"}, snapshot.TriggerStatuses)
				} else {
					require.Equal(t, []string{"completed", "failed", "cancelled", "cancelled"}, snapshot.Statuses)
					require.Equal(t, []string{"suspended", "suspended", "suspended", "suspended"}, snapshot.TriggerStatuses)
				}
				require.EqualValues(t, 4, snapshot.RetainedEvents)
			})
		}
	}
}
