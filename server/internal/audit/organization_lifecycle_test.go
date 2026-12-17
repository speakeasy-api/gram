package audit_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

func TestOrganizationLifecycleInternalAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	orgID := uuid.NewString()
	_, err = orgrepo.New(conn).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{ID: orgID, Name: "Synthetic Org", Slug: "synthetic-" + orgID[:8]})
	require.NoError(t, err)
	baseline, err := auditrepo.New(conn).CountPublishOutboxByOrg(ctx, orgID)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	restoreUntil, retrieveUntil := now.Add(15*24*time.Hour), now.Add(30*24*time.Hour)
	before := &audit.OrganizationLifecycleSnapshot{State: "warning_pending", Generation: 1, Eligible: true}
	after := &audit.OrganizationLifecycleSnapshot{State: "disabled_restorable", Reason: "inactivity", Generation: 2, OperationID: "operation-test", Eligible: true, DisabledAt: &now, RestoreUntil: &restoreUntil, RetrieveUntil: &retrieveUntil}
	event := audit.LogOrganizationLifecycleEvent{OrganizationID: orgID, Actor: urn.NewPrincipal(urn.PrincipalTypeUser, "synthetic-staff"), OrganizationName: "Synthetic Org", OrganizationSlug: "synthetic-" + orgID[:8], Reason: "inactivity", OperationID: "operation-test", OrganizationSnapshotBefore: before, OrganizationSnapshotAfter: after}
	logger := audit.NewLogger()
	tx, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary for the audit SQLc writer.
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	require.NoError(t, logger.LogOrganizationLifecycleChanged(ctx, tx, event))
	internal, err := auditrepo.New(tx).GetAuditLogInternalBySubject(ctx, orgID)
	require.NoError(t, err)
	require.True(t, internal)
	row, err := audittest.LatestAuditLogByAction(ctx, tx, audit.ActionOrganizationLifecycleChanged)
	require.NoError(t, err)
	require.Equal(t, event.Actor.ID, row.ActorID)
	var snapshot audit.OrganizationLifecycleSnapshot
	require.NoError(t, json.Unmarshal(row.AfterSnapshot, &snapshot))
	require.Equal(t, *after, snapshot)
	require.JSONEq(t, `{"reason":"inactivity","operation_id":"operation-test"}`, string(row.Metadata))
	count, err := auditrepo.New(tx).CountPublishOutboxByOrg(ctx, orgID)
	require.NoError(t, err)
	require.Equal(t, baseline, count)
	require.NoError(t, tx.Rollback(ctx))
	count, err = auditrepo.New(conn).CountAuditLogsByAction(ctx, string(audit.ActionOrganizationLifecycleChanged))
	require.NoError(t, err)
	require.Zero(t, count, "audit must roll back with lifecycle mutation")
	require.NoError(t, logger.LogOrganizationLifecycleChanged(ctx, conn, event))
	internal, err = auditrepo.New(conn).GetAuditLogInternalBySubject(ctx, orgID)
	require.NoError(t, err)
	require.True(t, internal)
	count, err = auditrepo.New(conn).CountPublishOutboxByOrg(ctx, orgID)
	require.NoError(t, err)
	require.Equal(t, baseline, count, "internal lifecycle audit must never publish to any outbox consumer")
}
