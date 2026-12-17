package adminmcp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestOrganizationEnableCannotBypassLifecycleRestoration(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_lifecycle_restore_guard")
	ctx := writeContext(t, f)
	cutoff := time.Now().Add(-time.Hour)
	encoded, err := json.Marshal(admin.OrganizationLifecycleState{State: "warning_pending", Generation: 1, Eligible: true, EpisodeID: "synthetic-episode", PlannedDisableAt: &cutoff})
	require.NoError(t, err)
	_, err = repo.New(f.db).SaveOrganizationLifecycle(ctx, repo.SaveOrganizationLifecycleParams{OrganizationID: f.orgA, Generation: 1, State: encoded})
	require.NoError(t, err)
	tx, err := f.db.Begin(ctx) //nolint:glint // notestingrawsql: transaction boundary for lifecycle SQLc queries.
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	disabled, err := admin.MutateOrganizationLifecycleTx(ctx, tx, audit.NewLogger(), admin.OrganizationLifecycleRequest{OrganizationID: f.orgA, ExpectedGeneration: 1, OperationID: "synthetic-disable", Action: "disable", Reason: "inactivity", Actor: urn.NewPrincipal(urn.PrincipalTypeUser, "staff-subject")})
	require.NoError(t, err)
	require.NoError(t, tx.Commit(ctx))
	writer := newOrganizationAccessWriter(f, OperationEnableOrganization)
	_, err = writer.apply(ctx, OrganizationAccessInput{OrganizationID: f.orgA})
	require.ErrorIs(t, err, admin.ErrLifecycleTransition)
	require.Equal(t, disabled.DisabledAt, organizationAccessState(t, f, f.orgA).DisabledAt)
	require.Nil(t, organizationAccessState(t, f, f.orgB).DisabledAt)
	require.Zero(t, auditCount(t, f, audit.ActionOrganizationEnabled))
}

func newOrganizationAccessWriter(f writeFixture, operation WriteOperation) *organizationAccessWriter {
	writes := WriteConfig{Enabled: true}
	return &organizationAccessWriter{runner: f.runner, audit: audit.NewLogger(), writes: writes, operation: operation}
}

func organizationAccessState(t *testing.T, f writeFixture, organizationID string) admin.OrganizationAccessState {
	t.Helper()
	tx, err := f.db.Begin(t.Context()) //nolint:glint // notestingrawsql: transaction boundary for the shared access mutator's SQLc queries
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	state, err := admin.LockOrganizationAccessTx(t.Context(), tx, organizationID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit(t.Context()))
	return state
}

func TestOrganizationAccessDisablesExactTarget(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_organization_access")
	writer := newOrganizationAccessWriter(f, OperationDisableOrganization)
	ctx := writeContext(t, f)

	_, err := writer.apply(ctx, OrganizationAccessInput{OrganizationID: "synthetic-a"})
	require.ErrorIs(t, err, ErrStaleState, "a slug is not a canonical target")
	_, err = writer.apply(ctx, OrganizationAccessInput{OrganizationID: ""})
	require.Error(t, err)

	receipt, err := writer.apply(ctx, OrganizationAccessInput{OrganizationID: f.orgA})
	require.NoError(t, err)
	require.Equal(t, f.orgA, receipt.OrganizationID)
	require.Equal(t, "Synthetic A", receipt.Name)
	require.True(t, receipt.EnabledBefore)
	require.False(t, receipt.EnabledAfter)
	require.NotNil(t, receipt.DisabledAt)
	require.Equal(t, organizationDisableSideEffects, receipt.SideEffects)
	require.Contains(t, receipt.SideEffects, "cancels pending assistant work and permanently suspends trigger identities")
	require.NotNil(t, organizationAccessState(t, f, f.orgA).DisabledAt)
	require.Nil(t, organizationAccessState(t, f, f.orgB).DisabledAt, "a write cannot change an organization outside its exact target")

	entry, err := audittest.LatestAuditLogByAction(t.Context(), f.db, audit.ActionOrganizationDisabled)
	require.NoError(t, err)
	require.Equal(t, f.orgA, entry.OrganizationID)
	require.Equal(t, "staff-subject", entry.ActorID)
	require.Equal(t, string(audit.SurfaceAdminMCP), *entry.ActingSurface)
	require.Equal(t, "test-client", *entry.ActingClientID)

	_, err = writer.apply(ctx, OrganizationAccessInput{OrganizationID: f.orgA})
	require.NoError(t, err, "a retry reconciles execution without duplicating tenant access audits")
	require.Equal(t, int64(1), auditCount(t, f, audit.ActionOrganizationDisabled))
	require.Equal(t, 2, countWriteEvents(t, f.db, OperationDisableOrganization, f.orgA, writeEventExecuted))
	require.Zero(t, countWriteEvents(t, f.db, OperationDisableOrganization, f.orgA, writeEventFailed))
}

func TestOrganizationEnableClearsDisabledAt(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_organization_enable")
	_, err := repo.New(f.db).AdminDisableOrganization(t.Context(), f.orgA)
	require.NoError(t, err)
	writer := newOrganizationAccessWriter(f, OperationEnableOrganization)
	receipt, err := writer.apply(writeContext(t, f), OrganizationAccessInput{OrganizationID: f.orgA})
	require.NoError(t, err)
	require.False(t, receipt.EnabledBefore)
	require.True(t, receipt.EnabledAfter)
	require.Equal(t, organizationEnableSideEffects, receipt.SideEffects)
	require.Contains(t, receipt.SideEffects, "does not replay canceled assistant work or reactivate permanently suspended trigger identities")
	require.Nil(t, organizationAccessState(t, f, f.orgA).DisabledAt)
	require.Equal(t, int64(1), auditCount(t, f, audit.ActionOrganizationEnabled))
}

func TestOrganizationAccessAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_organization_access_rollback")
	writer := newOrganizationAccessWriter(f, OperationDisableOrganization)
	ctx := writeContext(t, f)
	require.NoError(t, audittest.RejectAction(t.Context(), f.db, audit.ActionOrganizationDisabled))
	_, err := writer.apply(ctx, OrganizationAccessInput{OrganizationID: f.orgA})
	require.Error(t, err)
	require.Nil(t, organizationAccessState(t, f, f.orgA).DisabledAt, "audit failure must roll back access state")
	require.Zero(t, countWriteEvents(t, f.db, OperationDisableOrganization, f.orgA, writeEventExecuted))
	require.Equal(t, 1, countWriteEvents(t, f.db, OperationDisableOrganization, f.orgA, writeEventFailed))
}

func TestOrganizationAccessConfirmationDescribesSideEffects(t *testing.T) {
	t.Parallel()
	for _, operation := range []WriteOperation{OperationDisableOrganization, OperationEnableOrganization} {
		t.Run(string(operation), func(t *testing.T) {
			t.Parallel()
			writer := newOrganizationAccessWriter(writeFixture{}, operation)
			server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			writer.register(server)
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			_, err := server.Connect(t.Context(), serverTransport, nil)
			require.NoError(t, err)
			session, err := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil).Connect(t.Context(), clientTransport, nil)
			require.NoError(t, err)
			t.Cleanup(func() { _ = session.Close() })
			result, err := session.ListTools(t.Context(), nil)
			require.NoError(t, err)
			require.Len(t, result.Tools, 1)
			tool := result.Tools[0]
			require.Equal(t, string(operation), tool.Name)
			require.Contains(t, tool.Description, "one exact canonical organization ID")
			require.Contains(t, tool.Description, writer.sideEffects())
			require.Contains(t, tool.Description, "explicit reconfiguration with new trigger IDs")
			require.Contains(t, tool.Description, "a new authorized dashboard message may provision fresh managed authority")
			require.Contains(t, tool.Description, "Include these side effects when requesting confirmation.")
			require.Contains(t, tool.Description, writeConfirmationNotice)
			require.NotNil(t, tool.Annotations.DestructiveHint)
			require.True(t, *tool.Annotations.DestructiveHint)
			if operation == OperationDisableOrganization {
				require.Contains(t, tool.Description, "cancels pending assistant work and permanently suspends trigger identities")
				require.Contains(t, tool.Description, "Re-enabling does not replay canceled work or reactivate suspended triggers")
			} else {
				require.Contains(t, tool.Description, "does not replay canceled assistant work or reactivate permanently suspended trigger identities")
			}
		})
	}
}

func TestOrganizationAccessRepairsHistoricalDisable(t *testing.T) {
	t.Parallel()
	for _, operation := range []WriteOperation{OperationDisableOrganization, OperationEnableOrganization} {
		t.Run(string(operation), func(t *testing.T) {
			t.Parallel()
			f := newWriteFixture(t, "admin_mcp_historical_access")
			ctx := writeContext(t, f)
			_, err := repo.New(f.db).AdminDisableOrganization(ctx, f.orgA)
			require.NoError(t, err)
			before := organizationAccessState(t, f, f.orgA)
			project, err := projectsrepo.New(f.db).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Historical", Slug: "historical", OrganizationID: f.orgA})
			require.NoError(t, err)
			require.NoError(t, repo.New(f.db).AdminInsertExecutionSuspensionFixture(ctx, repo.AdminInsertExecutionSuspensionFixtureParams{ProjectID: project.ID, OrganizationID: f.orgA}))
			writer := newOrganizationAccessWriter(f, operation)
			receipt, err := writer.apply(ctx, OrganizationAccessInput{OrganizationID: f.orgA})
			require.NoError(t, err)
			require.False(t, receipt.EnabledBefore)
			require.Equal(t, operation == OperationEnableOrganization, receipt.EnabledAfter)
			if operation == OperationDisableOrganization {
				require.Equal(t, before.DisabledAt, receipt.DisabledAt)
				_, err = writer.apply(ctx, OrganizationAccessInput{OrganizationID: f.orgA})
				require.NoError(t, err)
			}
			snapshot, err := repo.New(f.db).AdminGetExecutionSuspensionFixture(ctx, project.ID)
			require.NoError(t, err)
			require.Equal(t, []string{"completed", "failed", "cancelled", "cancelled"}, snapshot.Statuses)
			require.Equal(t, []string{"suspended", "suspended", "suspended", "suspended"}, snapshot.TriggerStatuses)
			require.EqualValues(t, 4, snapshot.RetainedEvents)
			require.EqualValues(t, 4, auditCount(t, f, audit.ActionTriggerInstanceUpdate))
			require.Zero(t, auditCount(t, f, audit.ActionOrganizationDisabled))
			entry, err := audittest.LatestAuditLogByAction(ctx, f.db, audit.ActionTriggerInstanceUpdate)
			require.NoError(t, err)
			require.Equal(t, "staff-subject", entry.ActorID)
			require.Equal(t, string(audit.SurfaceAdminMCP), *entry.ActingSurface)
		})
	}
}
