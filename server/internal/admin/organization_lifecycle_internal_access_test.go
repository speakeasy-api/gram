package admin

import (
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	auditrepo "github.com/speakeasy-api/gram/server/internal/audit/audittest/repo"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
)

func TestOrganizationLifecycleInternalAccessAndRecoveryHistory(t *testing.T) {
	t.Parallel()
	ctx, service, db := newTestAdminService(t)
	const org = "org_lifecycle_internal_access_placeholder"
	seedOrg(t, ctx, db, orgFixture{id: org, name: "Lifecycle Internal Access", slug: "lifecycle-internal-access"})
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "staff-placeholder")
	var current OrganizationLifecycleState
	mutate := func(req OrganizationLifecycleRequest) OrganizationLifecycleState {
		t.Helper()
		tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary; all queries use SQLc.
		require.NoError(t, err)
		defer func() { _ = tx.Rollback(ctx) }()
		req.OrganizationID, req.Actor, req.Reason = org, actor, "inactivity"
		req.ExpectedGeneration = current.Generation
		current, err = MutateOrganizationLifecycleTx(ctx, tx, service.audit, req)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
		return current
	}
	outboxCount := func() int64 {
		t.Helper()
		count, err := auditrepo.New(db).CountPublishOutboxByOrgAndEvent(ctx, auditrepo.CountPublishOutboxByOrgAndEventParams{
			OrganizationID: org, EventType: string(events.OrganizationAccessV1.EventType()),
		})
		require.NoError(t, err)
		return count
	}
	assertInternal := func() {
		t.Helper()
		internal, err := auditrepo.New(db).GetAuditLogInternalBySubject(ctx, org)
		require.NoError(t, err)
		require.True(t, internal)
		for _, action := range []audit.Action{audit.ActionOrganizationDisabled, audit.ActionOrganizationEnabled} {
			count, err := audittest.AuditLogCountByAction(ctx, db, action)
			require.NoError(t, err)
			require.Zero(t, count)
		}
	}
	baseline := outboxCount()
	mutate(OrganizationLifecycleRequest{OperationID: "eligible", Action: "eligibility", Eligible: true})
	activity := time.Now().Add(-91 * 24 * time.Hour)
	mutate(OrganizationLifecycleRequest{OperationID: "activity", Action: "activity", LastActivityAt: &activity})
	mutate(OrganizationLifecycleRequest{OperationID: "warn", Action: "warn"})
	disabled := mutate(OrganizationLifecycleRequest{OperationID: "disable", Action: "disable"})
	require.NotNil(t, disabled.DisabledAt)
	require.Equal(t, baseline, outboxCount())
	assertInternal()
	mutate(OrganizationLifecycleRequest{OperationID: "revoke", Action: "step", OutcomeKey: "revoke_credentials", Outcome: LifecycleOutcomeSucceeded})
	restored := mutate(OrganizationLifecycleRequest{OperationID: "restore", Action: "restore", FreshAuthority: true})
	require.Equal(t, "active", restored.State)
	require.Equal(t, baseline, outboxCount())
	assertInternal()
	require.NotNil(t, restored.DisabledAt)
	require.Equal(t, disabled.DisabledAt.UTC(), restored.DisabledAt.UTC())
	require.NotNil(t, restored.RestoreUntil)
	require.Equal(t, disabled.RestoreUntil.UTC(), restored.RestoreUntil.UTC())
	require.NotNil(t, restored.RetrieveUntil)
	require.Equal(t, disabled.RetrieveUntil.UTC(), restored.RetrieveUntil.UTC())
	mutate(OrganizationLifecycleRequest{OperationID: "eligible-again", Action: "eligibility", Eligible: true})
	warned := mutate(OrganizationLifecycleRequest{OperationID: "warn-again", Action: "warn"})
	tx, err := db.Begin(ctx) //nolint:glint // notestingrawsql: caller-owned transaction boundary; all queries use SQLc.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()
	access, err := SetOrganizationAccessTx(ctx, tx, service.audit, org, false, actor, nil)
	require.NoError(t, err)
	require.NotNil(t, access.DisabledAt)
	suspended, err := GetOrganizationLifecycleTx(ctx, tx, org)
	require.NoError(t, err)
	require.Equal(t, "active", suspended.State)
	require.Equal(t, warned.EpisodeID, suspended.CancelledEpisodeID)
	require.NotNil(t, suspended.DisabledAt)
	require.Equal(t, restored.DisabledAt.UTC(), suspended.DisabledAt.UTC())
	require.NotNil(t, suspended.RestoreUntil)
	require.Equal(t, restored.RestoreUntil.UTC(), suspended.RestoreUntil.UTC())
	require.NotNil(t, suspended.RetrieveUntil)
	require.Equal(t, restored.RetrieveUntil.UTC(), suspended.RetrieveUntil.UTC())
	require.NoError(t, tx.Commit(ctx))
	require.Equal(t, baseline+1, outboxCount(), "manual access changes still publish")
	count, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionOrganizationDisabled)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}
