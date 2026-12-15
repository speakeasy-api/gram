package adminmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcrrollout"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

type recordingDCRRolloutReader struct {
	*recordingOrganizationReader
	usageInput   *gen.GetOrganizationDcrUsagePayload
	previewInput *gen.PreviewDcrAdmissionChangePayload
	usage        *gen.AdminDcrUsageReport
	preview      *gen.AdminDcrAdmissionChange
	err          error
}

func (r *recordingDCRRolloutReader) GetOrganizationDcrUsage(_ context.Context, input *gen.GetOrganizationDcrUsagePayload) (*gen.AdminDcrUsageReport, error) {
	r.usageInput = input
	return r.usage, r.err
}

func (r *recordingDCRRolloutReader) PreviewDcrAdmissionChange(_ context.Context, input *gen.PreviewDcrAdmissionChangePayload) (*gen.AdminDcrAdmissionChange, error) {
	r.previewInput = input
	return r.preview, r.err
}

func TestGetOrganizationDCRUsageBoundsTheReport(t *testing.T) {
	t.Parallel()

	groups := make([]*gen.AdminDcrClientGroup, 0, maxDCRUsageClientGroups+1)
	for i := range maxDCRUsageClientGroups + 1 {
		groups = append(groups, &gen.AdminDcrClientGroup{Kind: "dcr", Name: fmt.Sprintf("Client %d", i), Clients: 1, ActiveClients: 1, CimdCoverage: "unidentified"})
	}
	issuers := make([]*gen.AdminDcrUsageIssuer, 0, maxDCRUsageIssuers+1)
	for i := range maxDCRUsageIssuers + 1 {
		issuers = append(issuers, &gen.AdminDcrUsageIssuer{
			ID: uuid.NewString(), Slug: fmt.Sprintf("mcp-%d", i), Owner: "organization", DcrMode: "enabled", CimdMode: "open",
			Clients: &gen.AdminDcrClientCounts{Dcr: 11}, ActiveClients: &gen.AdminDcrClientCounts{Dcr: 11},
			ClientGroups: groups, Warnings: []gen.AdminDcrWarning{"cimd_disabled"},
		})
	}
	reads := &recordingDCRRolloutReader{
		recordingOrganizationReader: &recordingOrganizationReader{org: &gen.AdminOrganization{ID: "org-a"}},
		usage:                       &gen.AdminDcrUsageReport{OrganizationID: "org-a", WindowStart: "2026-11-14T00:00:00Z", Issuers: issuers},
	}

	_, body, data := callStaffReadTool(t, reads, "get_organization_dcr_usage", `{"organization_id":"org-a"}`)
	require.NotContains(t, body, `"isError":true`)
	require.Equal(t, "org-a", reads.usageInput.OrganizationID)
	var out DCRUsageReport
	require.NoError(t, json.Unmarshal(data, &out))
	require.Len(t, out.Issuers, maxDCRUsageIssuers)
	require.True(t, out.IssuersTruncated)
	require.Len(t, out.Issuers[0].ClientGroups, maxDCRUsageClientGroups)
	require.True(t, out.Issuers[0].ClientGroupsTruncated)
	require.Equal(t, 11, out.Issuers[0].Clients.DCR, "counts still cover every client")
	require.Equal(t, []string{"cimd_disabled"}, out.Issuers[0].Warnings)
}

func TestGetOrganizationDCRUsageRefusesInexactOrMismatchedOrganizations(t *testing.T) {
	t.Parallel()

	reads := &recordingDCRRolloutReader{
		recordingOrganizationReader: &recordingOrganizationReader{org: &gen.AdminOrganization{ID: "org-a"}},
		usage:                       &gen.AdminDcrUsageReport{OrganizationID: "org-b"},
	}
	_, body, _ := callStaffReadTool(t, reads, "get_organization_dcr_usage", `{"organization_id":"org-a"}`)
	require.Contains(t, body, `"isError":true`, "a report for another organization is not returned")

	_, body, _ = callStaffReadTool(t, reads, "get_organization_dcr_usage", `{"organization_id":"example-slug"}`)
	require.Contains(t, body, `"isError":true`, "a slug resolves to another ID and is refused")
}

func TestPreviewDCRAdmissionChangePassesExactTargets(t *testing.T) {
	t.Parallel()

	issuerID := uuid.NewString()
	reads := &recordingDCRRolloutReader{
		recordingOrganizationReader: &recordingOrganizationReader{org: &gen.AdminOrganization{ID: "org-a"}},
		preview: &gen.AdminDcrAdmissionChange{OrganizationID: "org-a", DcrMode: "disabled", Fingerprint: "abc", Issuers: []*gen.AdminDcrAdmissionIssuerChange{
			{ID: issuerID, Slug: "mcp", Owner: "organization", Before: "enabled", After: "disabled", Changed: true, Warnings: []gen.AdminDcrWarning{"cimd_disabled"}},
		}},
	}

	_, body, data := callStaffReadTool(t, reads, "preview_dcr_admission_change", `{"organization_id":"org-a","issuer_id":"`+issuerID+`","mode":"disabled"}`)
	require.NotContains(t, body, `"isError":true`)
	require.Equal(t, new(issuerID), reads.previewInput.IssuerID)
	require.Equal(t, gen.AdminDcrAdmissionMode("disabled"), reads.previewInput.DcrMode)
	var out DCRAdmissionChange
	require.NoError(t, json.Unmarshal(data, &out))
	require.Equal(t, "abc", out.Fingerprint)
	require.Equal(t, dcrAdmissionSideEffects, out.SideEffects)
	require.Equal(t, []string{"cimd_disabled"}, out.Issuers[0].Warnings)

	for _, args := range []string{
		`{"organization_id":"org-a","mode":"off"}`,
		`{"organization_id":"org-a","issuer_id":"mcp","mode":"disabled"}`,
		`{"organization_id":"org-a","issuer_id":"` + uuid.NewString()[:8] + `","mode":"disabled"}`,
	} {
		reads.previewInput = nil
		_, body, _ := callStaffReadTool(t, reads, "preview_dcr_admission_change", args)
		require.Contains(t, body, `"isError":true`, args)
		require.Nil(t, reads.previewInput, args)
	}

	reads.err = oops.E(oops.CodeConflict, dcrrollout.ErrNoIssuers, "%v", dcrrollout.ErrNoIssuers)
	_, body, _ = callStaffReadTool(t, reads, "preview_dcr_admission_change", `{"organization_id":"org-a","mode":"disabled"}`)
	require.Contains(t, body, "no live MCP sign-ins", "refusals the staff user can act on are passed on")

	reads.err = errors.New("database password in error")
	_, body, _ = callStaffReadTool(t, reads, "preview_dcr_admission_change", `{"organization_id":"org-a","mode":"disabled"}`)
	require.Contains(t, body, errDCRUsageUnavailable.Error())
	require.NotContains(t, body, "password")
}

func TestDCRRolloutAppearsInContext(t *testing.T) {
	t.Parallel()

	reads := &recordingDCRRolloutReader{recordingOrganizationReader: &recordingOrganizationReader{}}
	_, _, data := callStaffReadTool(t, reads, "get_admin_context", `{}`)
	var out AdminContext
	require.NoError(t, json.Unmarshal(data, &out))
	require.Contains(t, out.Workflows, "inspect an organization's Dynamic Client Registration usage per MCP sign-in, and preview a DCR admission mode change")
}

func seedDCRIssuer(t *testing.T, f writeFixture, organizationID string) uuid.UUID {
	t.Helper()
	project, err := projectsrepo.New(f.db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{Name: "DCR", Slug: "dcr-" + uuid.NewString()[:8], OrganizationID: organizationID})
	require.NoError(t, err)
	issuer, err := usersessionsrepo.New(f.db).CreateUserSessionIssuer(t.Context(), usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          project.ID,
		OrganizationID:     conv.ToPGText(organizationID),
		Slug:               "mcp",
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: (24 * time.Hour).Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	return issuer.ID
}

func previewDCRChange(t *testing.T, f writeFixture, change dcrrollout.Change) dcrrollout.Plan {
	t.Helper()
	plan, err := dcrrollout.Preview(t.Context(), f.db, aivendors.NewSnapshot(nil), change, time.Now())
	require.NoError(t, err)
	return plan
}

func TestSetDCRAdmissionModeApplies(t *testing.T) {
	t.Parallel()

	f := newWriteFixture(t, "admin_mcp_dcr_admission")
	writer := &dcrAdmissionWriter{runner: f.runner, audit: audit.NewLogger(), writes: WriteConfig{Enabled: true}}
	ctx := writeContext(t, f)
	issuerID := seedDCRIssuer(t, f, f.orgA)
	plan := previewDCRChange(t, f, dcrrollout.Change{OrganizationID: f.orgA, IssuerID: uuid.NullUUID{}, Mode: dcr.ModeDisabled})

	input := SetDCRAdmissionModeInput{OrganizationID: f.orgA, Mode: "disabled", ExpectedFingerprint: plan.Fingerprint}
	receipt, err := writer.apply(ctx, input)
	require.NoError(t, err)
	require.Len(t, receipt.Issuers, 1)
	require.Equal(t, issuerID.String(), receipt.Issuers[0].ID)
	require.Equal(t, "enabled", receipt.Issuers[0].Before)
	require.Equal(t, "disabled", receipt.Issuers[0].After)
	require.True(t, receipt.Issuers[0].Changed)
	require.Equal(t, 1, countWriteEvents(t, f.db, OperationSetDCRAdmissionMode, f.orgA, "executed"))

	entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, f.db, audit.ActionUserSessionIssuerUpdate, issuerID.String())
	require.NoError(t, err)
	require.Equal(t, "staff-subject", entry.ActorID)
	require.Equal(t, new(string(audit.SurfaceAdminMCP)), entry.ActingSurface)

	_, err = writer.apply(ctx, input)
	require.ErrorIs(t, err, ErrStaleState, "a repeat of the same call is refused")
	require.Equal(t, 1, countWriteEvents(t, f.db, OperationSetDCRAdmissionMode, f.orgA, "failed"))
}

func TestSetDCRAdmissionModeRejectsInexactOrForeignTargets(t *testing.T) {
	t.Parallel()

	f := newWriteFixture(t, "admin_mcp_dcr_admission_targets")
	writer := &dcrAdmissionWriter{runner: f.runner, audit: audit.NewLogger(), writes: WriteConfig{Enabled: true}}
	ctx := writeContext(t, f)
	issuerID := seedDCRIssuer(t, f, f.orgA)
	plan := previewDCRChange(t, f, dcrrollout.Change{OrganizationID: f.orgA, IssuerID: uuid.NullUUID{UUID: issuerID, Valid: true}, Mode: dcr.ModeDisabled})

	for _, input := range []SetDCRAdmissionModeInput{
		{OrganizationID: f.orgB, IssuerID: new(issuerID.String()), Mode: "disabled", ExpectedFingerprint: plan.Fingerprint},
		{OrganizationID: f.orgB, Mode: "disabled", ExpectedFingerprint: plan.Fingerprint},
		{OrganizationID: f.orgA, IssuerID: new("mcp"), Mode: "disabled", ExpectedFingerprint: plan.Fingerprint},
		{OrganizationID: f.orgA, IssuerID: new(""), Mode: "disabled", ExpectedFingerprint: plan.Fingerprint},
		{OrganizationID: f.orgA, IssuerID: new(issuerID.String()), Mode: "off", ExpectedFingerprint: plan.Fingerprint},
		{OrganizationID: f.orgA, IssuerID: new(issuerID.String()), Mode: "disabled"},
		{OrganizationID: " " + f.orgA, IssuerID: new(issuerID.String()), Mode: "disabled", ExpectedFingerprint: plan.Fingerprint},
	} {
		_, err := writer.apply(ctx, input)
		require.Error(t, err, input)
	}

	report, err := dcrrollout.Describe(t.Context(), f.db, aivendors.NewSnapshot(nil), f.orgA, uuid.NullUUID{}, time.Now())
	require.NoError(t, err)
	require.Len(t, report.Issuers, 1)
	require.Nil(t, report.Issuers[0].DCRModeStored, "no refused call stored a mode")
	require.Zero(t, countWriteEvents(t, f.db, OperationSetDCRAdmissionMode, f.orgA, "executed"))
}

func TestSetDCRAdmissionModeRequiresWrites(t *testing.T) {
	t.Parallel()

	f := newWriteFixture(t, "admin_mcp_dcr_admission_disabled")
	writer := &dcrAdmissionWriter{runner: f.runner, audit: audit.NewLogger(), writes: WriteConfig{}}
	_, err := writer.apply(writeContext(t, f), SetDCRAdmissionModeInput{OrganizationID: f.orgA, Mode: "disabled", ExpectedFingerprint: "x"})
	require.Error(t, err)
}

func TestParseDCRAdmissionChangeAcceptsAnyUUIDCase(t *testing.T) {
	t.Parallel()

	id := uuid.New()
	change, err := parseDCRAdmissionChange("org_a", new(strings.ToUpper(id.String())), "disabled")
	require.NoError(t, err)
	require.Equal(t, uuid.NullUUID{UUID: id, Valid: true}, change.IssuerID)

	_, err = parseDCRAdmissionChange("org_a", new(""), "disabled")
	require.Error(t, err, "an empty issuer ID is not read as every MCP sign-in")

	change, err = parseDCRAdmissionChange("org_a", nil, "disabled")
	require.NoError(t, err)
	require.False(t, change.IssuerID.Valid, "an omitted issuer ID covers every MCP sign-in")
}
