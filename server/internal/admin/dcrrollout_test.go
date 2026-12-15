package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func TestDcrAdmission_ReportPreviewApply(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	ctx = contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{SessionID: "admin-session", OIDCSubject: "staff-subject", Name: "Staff Member"})
	seedOrg(t, ctx, conn, orgFixture{id: "org_dcr", name: "DCR", slug: "dcr-org"})
	projectID := seedProject(t, ctx, conn, "org_dcr", "default")

	projectIssuer, err := usersessionsrepo.New(conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          projectID,
		OrganizationID:     conv.ToPGText("org_dcr"),
		Slug:               "mcp",
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: (24 * time.Hour).Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	organizationIssuer, err := testrepo.New(conn).InsertOrganizationTierUserSessionIssuerFixture(ctx, testrepo.InsertOrganizationTierUserSessionIssuerFixtureParams{
		OrganizationID:     conv.ToPGText("org_dcr"),
		Slug:               "default",
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: (24 * time.Hour).Microseconds(), Valid: true},
	})
	require.NoError(t, err)
	_, err = usersessionsrepo.New(conn).CreateUserSessionClient(ctx, usersessionsrepo.CreateUserSessionClientParams{
		ClientID:                "client_registered",
		ClientName:              "Registered Agent",
		RedirectUris:            []string{"https://client.example.test/callback"},
		TokenEndpointAuthMethod: oauthwire.AuthMethodNone,
		UserSessionIssuerID:     projectIssuer.ID,
	})
	require.NoError(t, err)

	report, err := svc.GetOrganizationDcrUsage(ctx, &gen.GetOrganizationDcrUsagePayload{OrganizationID: "org_dcr"})
	require.NoError(t, err)
	require.Len(t, report.Issuers, 2)
	for _, issuer := range report.Issuers {
		require.Equal(t, gen.AdminDcrAdmissionMode("enabled"), issuer.DcrMode)
		if issuer.ID == projectIssuer.ID.String() {
			require.Equal(t, gen.AdminDcrIssuerOwner("project"), issuer.Owner)
			require.Equal(t, new(projectID.String()), issuer.ProjectID)
			require.Equal(t, 1, issuer.Clients.Dcr)
			require.Equal(t, 1, issuer.DcrRegistrationsInWindow)
			require.Len(t, issuer.ClientGroups, 1)
			require.Equal(t, "Registered Agent", issuer.ClientGroups[0].Name)
			require.Equal(t, gen.AdminDcrCimdCoverage("unidentified"), issuer.ClientGroups[0].CimdCoverage)
		} else {
			require.Equal(t, organizationIssuer.String(), issuer.ID)
			require.Equal(t, gen.AdminDcrIssuerOwner("organization"), issuer.Owner)
			require.Nil(t, issuer.ProjectID)
		}
	}

	preview, err := svc.PreviewDcrAdmissionChange(ctx, &gen.PreviewDcrAdmissionChangePayload{OrganizationID: "org_dcr", DcrMode: gen.AdminDcrAdmissionMode("disabled")})
	require.NoError(t, err)
	require.Len(t, preview.Issuers, 2)
	require.NotEmpty(t, preview.Fingerprint)

	applied, err := svc.SetDcrAdmissionMode(ctx, &gen.SetDcrAdmissionModePayload{OrganizationID: "org_dcr", DcrMode: gen.AdminDcrAdmissionMode("disabled"), ExpectedFingerprint: preview.Fingerprint})
	require.NoError(t, err)
	for _, issuer := range applied.Issuers {
		require.Equal(t, gen.AdminDcrAdmissionMode("enabled"), issuer.Before)
		require.Equal(t, gen.AdminDcrAdmissionMode("disabled"), issuer.After)
		require.True(t, issuer.Changed)
	}

	entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionUserSessionIssuerUpdate, projectIssuer.ID.String())
	require.NoError(t, err)
	require.Equal(t, "staff-subject", entry.ActorID)
	require.Equal(t, new(string(audit.SurfaceAdmin)), entry.ActingSurface, "the admin session marks the entry as staff activity")

	_, err = svc.SetDcrAdmissionMode(ctx, &gen.SetDcrAdmissionModePayload{OrganizationID: "org_dcr", DcrMode: gen.AdminDcrAdmissionMode("disabled"), ExpectedFingerprint: preview.Fingerprint})
	requireOopsCode(t, err, oops.CodeConflict)

	reversal, err := svc.PreviewDcrAdmissionChange(ctx, &gen.PreviewDcrAdmissionChangePayload{OrganizationID: "org_dcr", IssuerID: new(projectIssuer.ID.String()), DcrMode: gen.AdminDcrAdmissionMode("enabled")})
	require.NoError(t, err)
	require.Len(t, reversal.Issuers, 1)
	_, err = svc.SetDcrAdmissionMode(ctx, &gen.SetDcrAdmissionModePayload{OrganizationID: "org_dcr", IssuerID: new(projectIssuer.ID.String()), DcrMode: gen.AdminDcrAdmissionMode("enabled"), ExpectedFingerprint: reversal.Fingerprint})
	require.NoError(t, err)

	report, err = svc.GetOrganizationDcrUsage(ctx, &gen.GetOrganizationDcrUsagePayload{OrganizationID: "org_dcr"})
	require.NoError(t, err)
	for _, issuer := range report.Issuers {
		if issuer.ID == projectIssuer.ID.String() {
			require.Equal(t, new("enabled"), issuer.DcrModeStored)
		} else {
			require.Equal(t, new("disabled"), issuer.DcrModeStored)
		}
	}
}

func TestDcrAdmission_RefusesUnknownTargets(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_dcr", name: "DCR", slug: "dcr-org"})

	_, err := svc.GetOrganizationDcrUsage(ctx, &gen.GetOrganizationDcrUsagePayload{OrganizationID: "dcr-org"})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = svc.GetOrganizationDcrUsage(ctx, &gen.GetOrganizationDcrUsagePayload{OrganizationID: "org_missing"})
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = svc.PreviewDcrAdmissionChange(ctx, &gen.PreviewDcrAdmissionChangePayload{OrganizationID: "org_dcr", DcrMode: gen.AdminDcrAdmissionMode("disabled")})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = svc.PreviewDcrAdmissionChange(ctx, &gen.PreviewDcrAdmissionChangePayload{OrganizationID: "org_dcr", IssuerID: new("00000000-0000-0000-0000-000000000001"), DcrMode: gen.AdminDcrAdmissionMode("disabled")})
	requireOopsCode(t, err, oops.CodeNotFound)
	_, err = svc.PreviewDcrAdmissionChange(ctx, &gen.PreviewDcrAdmissionChangePayload{OrganizationID: "org_dcr", IssuerID: new("not-a-uuid"), DcrMode: gen.AdminDcrAdmissionMode("disabled")})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = svc.SetDcrAdmissionMode(ctx, &gen.SetDcrAdmissionModePayload{OrganizationID: "org_dcr", DcrMode: gen.AdminDcrAdmissionMode("off"), ExpectedFingerprint: "x"})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestDcrAdmission_RejectsAnEmptyIssuerIDBeforeDecoding(t *testing.T) {
	t.Parallel()

	_, svc, _ := newTestAdminService(t)
	reached := false
	handler := svc.rejectEmptyDCRIssuerID(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/organization.dcrAdmissionPreview?organization_id=org_dcr&issuer_id=&dcr_mode=disabled", nil))
	require.False(t, reached, "an empty issuer_id is not widened to every MCP sign-in")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code)

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/admin/organization.dcrAdmissionPreview?organization_id=org_dcr&dcr_mode=disabled", nil))
	require.True(t, reached, "an omitted issuer_id covers every MCP sign-in")
}
