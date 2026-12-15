package admin

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/platformswitches"
)

// Staff creation is exempt from the self-serve switch. While the switch is
// engaged an organization row inserted from WorkOS starts disabled; the staff
// create inserts through the same upsert, and must come out enabled.
func TestCreateOrganization_StaffCreateIsEnabledWhileSelfServeOff(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZADMINSELFSERVEOFF"
	fake := newFakeWorkOS(workosOrgID)
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, fake)

	_, err := platformswitches.Set(ctx, conn, platformswitches.KeySelfServeDisabled, true, "staff@speakeasy.com")
	require.NoError(t, err)

	res, err := svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "switchoff.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})
	require.NoError(t, err)
	require.Nil(t, res.DisabledAt, "a staff-created organization must be enabled while self-serve is off")

	row, err := orgrepo.New(conn).GetOrganizationMetadata(ctx, res.ID)
	require.NoError(t, err)
	require.False(t, row.DisabledAt.Valid)

	// The sync's later delivery of the same organization must not disable it.
	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZSWOFFA", "organization.created", workosOrgID, "Switch Off Co", ""))
	row, err = orgrepo.New(conn).GetOrganizationMetadata(ctx, res.ID)
	require.NoError(t, err)
	require.False(t, row.DisabledAt.Valid, "the sync must not disable an organization staff already created")
}

// A disable that is not the self-serve quarantine, such as a WorkOS
// organization.deleted the sync applied before the staff upsert, must survive
// the staff create, even with self-serve on.
func TestCreateOrganization_KeepsLifecycleDisableAppliedBeforeStaffUpsert(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZDELETEDBEFOREADMIN"
	fake := newFakeWorkOS(workosOrgID)
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, fake)

	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZDELA", "organization.created", workosOrgID, "Deleted Co", ""))
	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZDELB", "organization.deleted", workosOrgID, "Deleted Co", ""))

	derivedID := orgid.FromWorkOSID(workosOrgID)
	before, err := orgrepo.New(conn).GetOrganizationMetadata(ctx, derivedID)
	require.NoError(t, err)
	require.True(t, before.DisabledAt.Valid, "the delete event must have disabled the row")

	_, _ = svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "deleted.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})

	after, err := orgrepo.New(conn).GetOrganizationMetadata(ctx, derivedID)
	require.NoError(t, err)
	require.True(t, after.DisabledAt.Valid, "a WorkOS lifecycle disable must not be cleared by the staff create")
}

// Both events reach the sync during a pause: organization.created quarantines
// the row, then organization.deleted disables it. The delete must replace the
// quarantine, so a staff create afterwards cannot clear it.
func TestCreateOrganization_KeepsDeleteAppliedToQuarantinedRow(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZDELETEDWHILEPAUSED"
	fake := newFakeWorkOS(workosOrgID)
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, fake)

	_, err := platformswitches.Set(ctx, conn, platformswitches.KeySelfServeDisabled, true, "staff@speakeasy.com")
	require.NoError(t, err)

	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZPDELA", "organization.created", workosOrgID, "Paused Deleted Co", ""))
	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZPDELB", "organization.deleted", workosOrgID, "Paused Deleted Co", ""))

	derivedID := orgid.FromWorkOSID(workosOrgID)
	_, _ = svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "pauseddeleted.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})

	after, err := orgrepo.New(conn).GetOrganizationMetadata(ctx, derivedID)
	require.NoError(t, err)
	require.True(t, after.DisabledAt.Valid, "a WorkOS delete applied during the pause must survive the staff create")
}

// The other ordering: WorkOS's organization.created reaches the sync first, so
// the sync inserts the row, disabled because self-serve is off. The staff
// create then lands on that row and must re-enable it.
func TestCreateOrganization_StaffCreateReenablesRowTheSyncDisabled(t *testing.T) {
	t.Parallel()

	const workosOrgID = "org_01HZSYNCFIRSTSWITCHOFF"
	fake := newFakeWorkOS(workosOrgID)
	ctx, svc, conn := newTestAdminServiceWithWorkOS(t, fake)

	_, err := platformswitches.Set(ctx, conn, platformswitches.KeySelfServeDisabled, true, "staff@speakeasy.com")
	require.NoError(t, err)

	runOrganizationWebhook(t, ctx, conn, workosOrgID, organizationEvent("event_01HZSWOFFB", "organization.created", workosOrgID, "Sync First Co", ""))

	derivedID := orgid.FromWorkOSID(workosOrgID)
	seeded, err := orgrepo.New(conn).GetOrganizationMetadata(ctx, derivedID)
	require.NoError(t, err)
	require.True(t, seeded.DisabledAt.Valid, "while self-serve is off, the sync inserts the row disabled")

	res, err := svc.CreateOrganization(ctx, &gen.CreateOrganizationPayload{URL: "syncfirst.example.com", OwnershipConfirmed: true, AdminSessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, derivedID, res.ID)
	require.Nil(t, res.DisabledAt, "the staff create must re-enable the row the sync inserted for it")
}
