package adminmcp

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/client"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
)

type stubCustomDomainLifecycle struct {
	terminated        []uuid.UUID
	reconciled        []uuid.UUID
	failNextReconcile bool
}

func (s *stubCustomDomainLifecycle) TerminateCustomDomainRegistration(_ context.Context, _ string, _ string, customDomainID uuid.UUID, _ string) error {
	s.terminated = append(s.terminated, customDomainID)
	return nil
}

func (s *stubCustomDomainLifecycle) ExecuteCustomDomainReconcile(_ context.Context, customDomainID uuid.UUID) (client.WorkflowRun, error) {
	if s.failNextReconcile {
		s.failNextReconcile = false
		return nil, errors.New("temporal unavailable")
	}
	s.reconciled = append(s.reconciled, customDomainID)
	return nil, nil
}

func seedCustomDomainForMCPTest(t *testing.T, f writeFixture, orgID, domain string, verified bool) customdomainsrepo.CustomDomain {
	t.Helper()

	repo := customdomainsrepo.New(f.db)
	created, err := repo.CreateCustomDomain(t.Context(), customdomainsrepo.CreateCustomDomainParams{
		OrganizationID:  orgID,
		Domain:          domain,
		IngressName:     pgtype.Text{},
		CertSecretName:  pgtype.Text{},
		ProvisionerKind: "ingress",
		IpAllowlist:     []string{},
	})
	require.NoError(t, err)
	if verified {
		created, err = repo.UpdateCustomDomain(t.Context(), customdomainsrepo.UpdateCustomDomainParams{
			ID:              created.ID,
			Verified:        true,
			Activated:       true,
			IngressName:     pgtype.Text{String: "ing-" + created.ID.String()[:8], Valid: true},
			CertSecretName:  pgtype.Text{String: "tls-" + created.ID.String()[:8], Valid: true},
			ProvisionerKind: "ingress",
		})
		require.NoError(t, err)
	}
	return created
}

func TestDeleteCustomDomainWriteTool_DeletesPendingClaimRedispatchesRetryAndRejectsCrossTenant(t *testing.T) {
	t.Parallel()

	f := newWriteFixture(t, "admin_mcp_delete_custom_domain")
	lifecycle := &stubCustomDomainLifecycle{}
	writer := &customDomainDeleteWriter{
		runner:    f.runner,
		audit:     audit.NewLogger(),
		lifecycle: lifecycle,
		writes:    WriteConfig{Enabled: true},
	}
	ctx := writeContext(t, f)

	rowA := seedCustomDomainForMCPTest(t, f, f.orgA, "pending-a.example.com", false)
	rowB := seedCustomDomainForMCPTest(t, f, f.orgB, "pending-b.example.com", false)

	// Cross-tenant target mismatch must be refused as stale state.
	_, err := writer.apply(ctx, DeleteCustomDomainInput{
		OrganizationID: f.orgB,
		CustomDomainID: rowA.ID.String(),
	})
	require.ErrorIs(t, err, ErrStaleState)

	// Exact target succeeds.
	receipt, err := writer.apply(ctx, DeleteCustomDomainInput{
		OrganizationID: f.orgA,
		CustomDomainID: rowA.ID.String(),
	})
	require.NoError(t, err)
	require.Equal(t, f.orgA, receipt.OrganizationID)
	require.Equal(t, rowA.ID.String(), receipt.CustomDomainID)
	require.Equal(t, "pending-a.example.com", receipt.Domain)
	require.False(t, receipt.VerifiedBefore)
	require.False(t, receipt.ActivatedBefore)
	require.True(t, receipt.ReconcileDispatched)
	require.Equal(t, []uuid.UUID{rowA.ID}, lifecycle.terminated)
	require.Equal(t, []uuid.UUID{rowA.ID}, lifecycle.reconciled)

	_, err = customdomainsrepo.New(f.db).GetCustomDomainByID(t.Context(), rowA.ID)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	// Organization B's competing pending claim is untouched.
	gotB, err := customdomainsrepo.New(f.db).GetCustomDomainByID(t.Context(), rowB.ID)
	require.NoError(t, err)
	require.Equal(t, f.orgB, gotB.OrganizationID)

	entry, err := audittest.LatestAuditLogByAction(t.Context(), f.db, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, f.orgA, entry.OrganizationID)
	afterDelete, err := audittest.AuditLogCountByAction(t.Context(), f.db, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, string(audit.SurfaceAdminMCP), *entry.ActingSurface)
	require.Equal(t, "test-client", *entry.ActingClientID)

	// Retrying the same deletion redispatches cleanup without deleting again.
	retry, err := writer.apply(ctx, DeleteCustomDomainInput{
		OrganizationID: f.orgA,
		CustomDomainID: rowA.ID.String(),
	})
	require.NoError(t, err)
	require.True(t, retry.ReconcileDispatched)
	require.Equal(t, []uuid.UUID{rowA.ID, rowA.ID}, lifecycle.reconciled)
	afterRetry, err := audittest.AuditLogCountByAction(t.Context(), f.db, audit.ActionCustomDomainsDelete)
	require.NoError(t, err)
	require.Equal(t, afterDelete, afterRetry, "a retry writes no second delete audit event")

	// Without a reconcile lifecycle, a retry of a deleted domain is stale.
	noLifecycle := &customDomainDeleteWriter{
		runner: f.runner,
		audit:  audit.NewLogger(),
		writes: WriteConfig{Enabled: true},
	}
	_, err = noLifecycle.apply(ctx, DeleteCustomDomainInput{
		OrganizationID: f.orgA,
		CustomDomainID: rowA.ID.String(),
	})
	require.ErrorIs(t, err, ErrStaleState)
}

func TestDeleteCustomDomainWriteTool_VerifiedDomainRequiresLifecycleAndDispatchesReconcile(t *testing.T) {
	t.Parallel()

	f := newWriteFixture(t, "admin_mcp_delete_verified_custom_domain")
	ctx := writeContext(t, f)
	row := seedCustomDomainForMCPTest(t, f, f.orgA, "verified-a.example.com", true)

	withoutLifecycle := &customDomainDeleteWriter{
		runner:    f.runner,
		audit:     audit.NewLogger(),
		lifecycle: nil,
		writes:    WriteConfig{Enabled: true},
	}
	_, err := withoutLifecycle.apply(ctx, DeleteCustomDomainInput{
		OrganizationID: f.orgA,
		CustomDomainID: row.ID.String(),
	})
	require.ErrorContains(t, err, "cleanup reconciliation is unavailable")

	got, err := customdomainsrepo.New(f.db).GetCustomDomainByID(t.Context(), row.ID)
	require.NoError(t, err)
	require.Equal(t, row.ID, got.ID)

	lifecycle := &stubCustomDomainLifecycle{}
	withLifecycle := &customDomainDeleteWriter{
		runner:    f.runner,
		audit:     audit.NewLogger(),
		lifecycle: lifecycle,
		writes:    WriteConfig{Enabled: true},
	}
	receipt, err := withLifecycle.apply(ctx, DeleteCustomDomainInput{
		OrganizationID: f.orgA,
		CustomDomainID: row.ID.String(),
	})
	require.NoError(t, err)
	require.True(t, receipt.VerifiedBefore)
	require.True(t, receipt.ActivatedBefore)
	require.True(t, receipt.ReconcileDispatched)
	require.Equal(t, []uuid.UUID{row.ID}, lifecycle.terminated)
	require.Equal(t, []uuid.UUID{row.ID}, lifecycle.reconciled)
}

func TestDeleteCustomDomainWriteTool_RetryAfterDispatchFailureRedispatches(t *testing.T) {
	t.Parallel()

	f := newWriteFixture(t, "admin_mcp_delete_retry_dispatch")
	ctx := writeContext(t, f)
	row := seedCustomDomainForMCPTest(t, f, f.orgA, "retry-mcp.example.com", true)

	lifecycle := &stubCustomDomainLifecycle{failNextReconcile: true}
	writer := &customDomainDeleteWriter{
		runner:    f.runner,
		audit:     audit.NewLogger(),
		lifecycle: lifecycle,
		writes:    WriteConfig{Enabled: true},
	}

	input := DeleteCustomDomainInput{
		OrganizationID: f.orgA,
		CustomDomainID: row.ID.String(),
	}
	_, err := writer.apply(ctx, input)
	require.ErrorContains(t, err, "cleanup reconciliation did not start")
	require.Empty(t, lifecycle.reconciled)

	receipt, err := writer.apply(ctx, input)
	require.NoError(t, err)
	require.True(t, receipt.ReconcileDispatched)
	require.Equal(t, []uuid.UUID{row.ID}, lifecycle.reconciled)
	require.Equal(t, int64(1), auditCount(t, f, audit.ActionCustomDomainsDelete))
}
