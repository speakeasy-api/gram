package adminmcp

import (
	"encoding/json"
	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/stretchr/testify/require"
	"net/http"
	"testing"
)

func TestOrganizationEmailSuppressionRequiresAuthority(t *testing.T) {
	t.Parallel()
	writer := &organizationEmailSuppressionWriter{}
	_, err := writer.apply(t.Context(), OrganizationEmailSuppressionInput{})
	require.ErrorIs(t, err, ErrWriteDisabled)
	writer.writes = WriteConfig{Enabled: true}
	_, err = writer.apply(t.Context(), OrganizationEmailSuppressionInput{})
	require.ErrorIs(t, err, ErrWriteIdentity)
	_, err = writer.apply(writePrincipalContext(t, []string{ScopeRead}), OrganizationEmailSuppressionInput{})
	require.ErrorIs(t, err, ErrWriteScope)
}

func TestOrganizationEmailSuppressionWritesAndAudits(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_email_suppression")
	writer := &organizationEmailSuppressionWriter{runner: f.runner, writes: WriteConfig{Enabled: true}, requireEnabled: func() error { return nil }}
	ctx := writeContext(t, f)
	for _, suppressed := range []bool{true, true, false} {
		receipt, err := writer.apply(ctx, OrganizationEmailSuppressionInput{OrganizationID: f.orgA, Suppressed: suppressed})
		require.NoError(t, err)
		require.Equal(t, suppressed, receipt.After.ManualAt != nil)
		require.Equal(t, f.orgA, receipt.After.OrganizationID)
	}
	other, err := admin.ReadOrganizationEmailSuppression(ctx, f.db, f.orgB, false)
	require.NoError(t, err)
	require.Nil(t, other.ManualAt)
	require.Equal(t, 3, countWriteEvents(t, f.db, OperationSetOrganizationEmailSuppression, f.orgA, "executed"))
	count, err := audittest.AuditLogCountByAction(ctx, f.db, audit.Action("organization:non_marketing_email_suppression_updated"))
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
}

func TestOrganizationEmailSuppressionAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	f := newWriteFixture(t, "admin_mcp_email_suppression_rollback")
	writer := &organizationEmailSuppressionWriter{runner: f.runner, writes: WriteConfig{Enabled: true}, requireEnabled: func() error { return nil }}
	ctx := writeContext(t, f)
	require.NoError(t, audittest.RejectAction(ctx, f.db, audit.Action("organization:non_marketing_email_suppression_updated")))
	_, err := writer.apply(ctx, OrganizationEmailSuppressionInput{OrganizationID: f.orgA, Suppressed: true})
	require.Error(t, err)
	state, err := admin.ReadOrganizationEmailSuppression(ctx, f.db, f.orgA, false)
	require.NoError(t, err)
	require.Nil(t, state.ManualAt)
	require.Equal(t, 0, countWriteEvents(t, f.db, OperationSetOrganizationEmailSuppression, f.orgA, "executed"))
	require.Equal(t, 1, countWriteEvents(t, f.db, OperationSetOrganizationEmailSuppression, f.orgA, "failed"))
}

func TestOrganizationEmailSuppressionSummarySeparatesCauses(t *testing.T) {
	t.Parallel()
	reads := &recordingOrganizationReader{org: &gen.AdminOrganization{
		ID: "org-email-example", Name: "Example", Slug: "example",
		NonMarketingEmailSuppressedAt:            new("2026-01-01T00:00:00Z"),
		NonMarketingEmailAutomaticallySuppressed: new(true),
	}}
	status, _, data := callStaffReadTool(t, reads, "get_organization_summary", `{"organization_id":"org-email-example"}`)
	require.Equal(t, http.StatusOK, status)
	var summary OrganizationSummary
	require.NoError(t, json.Unmarshal(data, &summary))
	require.Equal(t, reads.org.NonMarketingEmailSuppressedAt, summary.NonMarketingEmailSuppressedAt)
	require.Equal(t, reads.org.NonMarketingEmailAutomaticallySuppressed, summary.NonMarketingEmailAutomaticallySuppressed)
}

func TestOrganizationEmailSuppressionRolloutGate(t *testing.T) {
	t.Parallel()
	ctx := writePrincipalContext(t, []string{ScopeRead, ScopeWrite})
	svc := &admin.Service{}
	writer := &organizationEmailSuppressionWriter{writes: WriteConfig{Enabled: true}, requireEnabled: svc.RequireEmailSuppressionWrites}
	for _, suppressed := range []bool{true, false} {
		// No runner is configured: even an authorized caller must be denied before DB work.
		_, err := writer.apply(ctx, OrganizationEmailSuppressionInput{OrganizationID: "org_placeholder", Suppressed: suppressed})
		require.ErrorContains(t, err, "manual email suppression writes are disabled")
	}
	writer.requireEnabled = nil
	_, err := writer.apply(ctx, OrganizationEmailSuppressionInput{OrganizationID: "org_placeholder", Suppressed: true})
	require.ErrorIs(t, err, ErrWriteDisabled)
}
