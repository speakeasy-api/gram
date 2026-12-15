package dcrrollout_test

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcrrollout"
)

func findIssuer(t *testing.T, report dcrrollout.Report, id uuid.UUID) dcrrollout.Issuer {
	t.Helper()
	for _, issuer := range report.Issuers {
		if issuer.ID == id {
			return issuer
		}
	}
	require.FailNow(t, "issuer not in report", id.String())
	return dcrrollout.Issuer{}
}

func findGroup(t *testing.T, issuer dcrrollout.Issuer, kind dcrrollout.ClientKind, name string) dcrrollout.ClientGroup {
	t.Helper()
	for _, group := range issuer.ClientGroups {
		if group.Kind == kind && group.Name == name {
			return group
		}
	}
	require.FailNow(t, "client group not in report", "%s %s", kind, name)
	return dcrrollout.ClientGroup{}
}

func TestDescribeClassifiesClientsAndActivity(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")

	recent, old, yesterday := daysAgo(f.now, 2), daysAgo(f.now, 40), daysAgo(f.now, 1)

	active := f.client(t, issuerID, "Covered Agent")
	f.session(t, active, recent, nil)
	inactive := f.client(t, issuerID, "Covered Agent")
	f.registeredAt(t, inactive, daysAgo(f.now, 50), false)
	f.session(t, inactive, old, nil)
	reused := f.client(t, issuerID, "Uncatalogued Agent")
	f.registeredAt(t, reused, daysAgo(f.now, 60), false)
	f.session(t, reused, old, &yesterday)
	deleted := f.client(t, issuerID, "Covered Agent")
	f.registeredAt(t, deleted, daysAgo(f.now, 5), true)
	f.client(t, issuerID, "Never Signed In")

	operator := f.operatorClient(t, issuerID, f.projectID, "Internal Bot")
	f.session(t, operator, recent, nil)
	cimdClient := f.cimdClient(t, issuerID, coveredURL, "Covered Agent")
	f.session(t, cimdClient, recent, nil)
	inspect := f.inspectClient(t, issuerID)
	f.session(t, inspect, recent, nil)

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	require.Equal(t, f.now.Add(-dcrrollout.ActivityWindow), report.WindowStart)
	require.False(t, report.IssuersTruncated)
	require.False(t, report.ClientsTruncated)

	issuer := findIssuer(t, report, issuerID)
	require.Equal(t, dcrrollout.OwnerProject, issuer.Owner)
	require.Equal(t, uuid.NullUUID{UUID: f.projectID, Valid: true}, issuer.ProjectID)
	require.NotEmpty(t, issuer.ProjectName)
	require.Equal(t, dcrrollout.ClientCounts{DCR: 4, Operator: 1, CIMD: 1, FirstParty: 1}, issuer.Clients, "the deleted client is not live")
	require.Equal(t, dcrrollout.ClientCounts{DCR: 2, Operator: 1, CIMD: 1, FirstParty: 1}, issuer.ActiveClients, "a session used inside the window counts even when it was created before it")
	require.Equal(t, 3, issuer.DCRRegistrations, "registrations in the window count deleted clients and leave out the operator, CIMD and Inspect clients")
	require.NotNil(t, issuer.LastActivityAt)
	require.WithinDuration(t, yesterday, *issuer.LastActivityAt, 0)

	covered := findGroup(t, issuer, dcrrollout.ClientKindDCR, "Covered Agent")
	require.Equal(t, 2, covered.Clients)
	require.Equal(t, 1, covered.ActiveClients)
	require.Equal(t, "covered", covered.ProductID)
	require.Equal(t, dcrrollout.CIMDCoverageCatalog, covered.Coverage)

	never := findGroup(t, issuer, dcrrollout.ClientKindDCR, "Never Signed In")
	require.Nil(t, never.LastActivityAt)
	require.Equal(t, dcrrollout.CIMDCoverageUnidentified, never.Coverage)

	operatorGroup := findGroup(t, issuer, dcrrollout.ClientKindOperator, "Internal Bot")
	require.Equal(t, dcrrollout.CIMDCoverageNotApplicable, operatorGroup.Coverage)
	require.Empty(t, operatorGroup.ProductID)
	findGroup(t, issuer, dcrrollout.ClientKindCIMD, "Covered Agent")
	findGroup(t, issuer, dcrrollout.ClientKindFirstParty, "Speakeasy Dashboard Inspect")

	require.Equal(t, dcrrollout.ClientKindDCR, issuer.ClientGroups[0].Kind, "groups are ordered most active first")
	require.Equal(t, 1, issuer.ClientGroups[0].ActiveClients)
}

func TestDescribeCoversProjectAndOrganizationIssuersOnly(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	projectIssuer := f.projectIssuer(t, f.projectID, "mcp")
	organizationIssuer := f.organizationIssuer(t, "default")

	other := fixture{conn: f.conn, organizationID: createOrganization(t, f.conn), projectID: uuid.Nil, now: f.now}
	other.projectID = createProject(t, f.conn, other.organizationID)
	foreignIssuer := other.projectIssuer(t, other.projectID, "foreign")
	f.client(t, foreignIssuer, "Covered Agent")

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	require.Len(t, report.Issuers, 2)
	ids := []uuid.UUID{report.Issuers[0].ID, report.Issuers[1].ID}
	require.ElementsMatch(t, []uuid.UUID{projectIssuer, organizationIssuer}, ids)

	org := findIssuer(t, report, organizationIssuer)
	require.Equal(t, dcrrollout.OwnerOrganization, org.Owner)
	require.False(t, org.ProjectID.Valid)
	require.Empty(t, org.ClientGroups)
	require.Nil(t, org.DCRModeStored)
	require.Equal(t, dcr.ModeEnabled, org.DCRMode, "an unset mode resolves to enabled")
	require.True(t, org.DCRModeRecognized)
}

func TestDescribeReportsStoredAndResolvedModes(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.setDCRMode(t, issuerID, conv.ToPGText("sometimes"))

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	issuer := findIssuer(t, report, issuerID)
	require.Equal(t, new("sometimes"), issuer.DCRModeStored)
	require.Equal(t, dcr.ModeEnabled, issuer.DCRMode, "an unrecognized DCR mode fails open")
	require.False(t, issuer.DCRModeRecognized)
	require.Equal(t, new(string(admission.ModeOpen)), issuer.CIMDModeStored, "new issuers store open explicitly")
	require.Equal(t, admission.ModeOpen, issuer.CIMDMode)
	require.Equal(t, []dcrrollout.Warning{dcrrollout.WarningDCRModeUnrecognized}, issuer.Warnings)
}

func TestDescribeWarnsWhenCIMDIsDisabled(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.setCIMDMode(t, issuerID, f.projectID, string(admission.ModeDisabled))

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	require.Equal(t, []dcrrollout.Warning{dcrrollout.WarningCIMDDisabled}, findIssuer(t, report, issuerID).Warnings)
}

func TestDescribeWarnsOnPresetsCatalogGap(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	recent := daysAgo(f.now, 1)

	gap := f.projectIssuer(t, f.projectID, "gap")
	f.setCIMDMode(t, gap, f.projectID, string(admission.ModePresets))
	f.customCIMDURL(t, gap, f.projectID, customURL)
	for _, name := range []string{"Covered Agent", "Custom Agent", "Uncatalogued Agent", "Mystery Agent"} {
		f.session(t, f.client(t, gap, name), recent, nil)
	}

	covered := f.projectIssuer(t, f.projectID, "covered")
	f.setCIMDMode(t, covered, f.projectID, string(admission.ModePresets))
	f.session(t, f.client(t, covered, "Covered Agent"), recent, nil)
	f.client(t, covered, "Uncatalogued Agent")

	open := f.projectIssuer(t, f.projectID, "open")
	f.session(t, f.client(t, open, "Uncatalogued Agent"), recent, nil)

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)

	gapIssuer := findIssuer(t, report, gap)
	require.Equal(t, []dcrrollout.Warning{dcrrollout.WarningPresetsCatalogGap}, gapIssuer.Warnings)
	require.Equal(t, 1, gapIssuer.CustomCIMDClients)
	require.Equal(t, dcrrollout.CIMDCoverageCatalog, findGroup(t, gapIssuer, dcrrollout.ClientKindDCR, "Covered Agent").Coverage)
	require.Equal(t, dcrrollout.CIMDCoverageCustomURL, findGroup(t, gapIssuer, dcrrollout.ClientKindDCR, "Custom Agent").Coverage)
	uncatalogued := findGroup(t, gapIssuer, dcrrollout.ClientKindDCR, "Uncatalogued Agent")
	require.Equal(t, dcrrollout.CIMDCoverageNotInCatalog, uncatalogued.Coverage)
	require.Equal(t, "uncatalogued", uncatalogued.ProductID)
	require.Equal(t, dcrrollout.CIMDCoverageUnidentified, findGroup(t, gapIssuer, dcrrollout.ClientKindDCR, "Mystery Agent").Coverage)

	require.Empty(t, findIssuer(t, report, covered).Warnings, "an inactive uncovered client does not block the switch")
	require.Empty(t, findIssuer(t, report, open).Warnings, "open admission accepts any CIMD client")
}

func TestDescribeWithoutIssuers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	require.Empty(t, report.Issuers)
	require.Equal(t, f.organizationID, report.OrganizationID)
}

func TestDescribeLeavesOutDeletedIssuers(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.setDCRMode(t, issuerID, pgtype.Text{})
	deletedProject := createProject(t, f.conn, f.organizationID)
	f.projectIssuer(t, deletedProject, "gone")
	softDeleteProject(t, f, deletedProject)

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	require.Len(t, report.Issuers, 1)
	require.Equal(t, issuerID, report.Issuers[0].ID)
}

func TestDescribeCutsLongClientNames(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	f.client(t, issuerID, strings.Repeat("a", 10_000))

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	groups := findIssuer(t, report, issuerID).ClientGroups
	require.Len(t, groups, 1)
	require.Equal(t, dcrrollout.MaxClientNameLength+1, utf8.RuneCountInString(groups[0].Name))
	require.True(t, strings.HasSuffix(groups[0].Name, "…"))
}

func TestDescribeCapsGroupsPerIssuerButKeepsCountsAndWarnings(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	recent := daysAgo(f.now, 1)

	issuerID := f.projectIssuer(t, f.projectID, "busy")
	f.setCIMDMode(t, issuerID, f.projectID, string(admission.ModePresets))
	// More covered active groups than one issuer lists, each with two
	// clients so they all sort ahead of the uncovered group below.
	for i := range dcrrollout.MaxClientGroupsPerIssuer + 5 {
		name := fmt.Sprintf("Covered Agent %03d", i)
		f.session(t, f.client(t, issuerID, name), recent, nil)
		f.session(t, f.client(t, issuerID, name), recent, nil)
	}
	// One active client whose product has no CIMD alternative, ranked past
	// the listing cap.
	f.session(t, f.client(t, issuerID, "Uncatalogued Agent"), recent, nil)

	other := f.projectIssuer(t, f.projectID, "quiet")
	f.client(t, other, "Covered Agent")

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	require.False(t, report.ClientsTruncated)

	busy := findIssuer(t, report, issuerID)
	require.Len(t, busy.ClientGroups, dcrrollout.MaxClientGroupsPerIssuer)
	require.True(t, busy.ClientGroupsTruncated)
	total := 2*(dcrrollout.MaxClientGroupsPerIssuer+5) + 1
	require.Equal(t, total, busy.Clients.DCR, "counts cover groups past the listing cap")
	require.Equal(t, total, busy.ActiveClients.DCR)
	require.Contains(t, busy.Warnings, dcrrollout.WarningPresetsCatalogGap, "an uncovered active client past the cap still warns")

	quiet := findIssuer(t, report, other)
	require.Equal(t, 1, quiet.Clients.DCR, "another issuer's groups are unaffected by the busy one")
	require.Len(t, quiet.ClientGroups, 1)
}

func TestDescribeOneIssuer(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.projectIssuer(t, f.projectID, "first")
	target := f.organizationIssuer(t, "second")

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{UUID: target, Valid: true}, f.now)
	require.NoError(t, err)
	require.Len(t, report.Issuers, 1)
	require.Equal(t, target, report.Issuers[0].ID)
}

func TestDescribeKeepsNamesSharingTheirCutPrefixApart(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	issuerID := f.projectIssuer(t, f.projectID, "mcp")
	prefix := strings.Repeat("a", dcrrollout.MaxClientNameLength)
	f.client(t, issuerID, prefix+"-first")
	f.client(t, issuerID, prefix+"-second")
	f.client(t, issuerID, prefix+"-second")

	report, err := dcrrollout.Describe(t.Context(), f.conn, testCatalog(), f.organizationID, uuid.NullUUID{}, f.now)
	require.NoError(t, err)
	groups := findIssuer(t, report, issuerID).ClientGroups
	require.Len(t, groups, 2, "names differing past the cut stay separate groups")
	require.Equal(t, 2, groups[0].Clients)
	require.Equal(t, 1, groups[1].Clients)
	require.Equal(t, groups[0].Name, groups[1].Name, "both show the same cut name")
}
