package deviceintegrations

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func newTestRemover(t *testing.T, conn *pgxpool.Pool) *Remover {
	t.Helper()
	return NewRemover(testenv.NewLogger(t), conn, nil, audit.NewLogger())
}

// seedMissingDeviceSince seeds an MDM device the MDM stopped listing at the
// given time.
func seedMissingDeviceSince(t *testing.T, ctx context.Context, conn *pgxpool.Pool, configID uuid.UUID, orgID string, externalID string, serial string, since time.Time) {
	t.Helper()
	require.NoError(t, testrepo.New(conn).InsertMdmDeviceFixture(ctx, testrepo.InsertMdmDeviceFixtureParams{
		DeviceIntegrationConfigID: configID,
		OrganizationID:            orgID,
		ExternalID:                externalID,
		UserEmail:                 "",
		UserID:                    conv.PtrToPGTextEmpty(nil),
		SerialNumber:              serial,
		MissingSince:              conv.ToPGTimestamptz(since),
	}))
}

func fleetIDsByKey(t *testing.T, ctx context.Context, store *Store, orgID string, now time.Time) map[string]repo.ListFleetDevicesRow {
	t.Helper()
	return byFleetKey(listFleet(t, ctx, store, orgID, false, now, fleetFilter{}))
}

// TestRemoveFleetDeviceTakesOnlyDevicesThatStoppedReporting covers the admin
// path: what stopped reporting goes, with one audit entry each, and what
// still reports is refused, since its next sync or poll would bring it back.
func TestRemoveFleetDeviceTakesOnlyDevicesThatStoppedReporting(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)
	cfg := mustUpsert(t, ctx, conn, store, orgID, validCreds(), validSettings(), true)
	now := time.Now().UTC()
	remover := newTestRemover(t, conn)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "user_admin")
	actorEmail := "admin@example.test"

	seedDeviceWithSerial(t, ctx, conn, cfg.Config.ID, orgID, "mdm-present", "", nil, "S-PRESENT", false)
	seedDeviceWithSerial(t, ctx, conn, cfg.Config.ID, orgID, "mdm-missing", "", nil, "S-MISSING", true)
	// A quiet serial machine: its heartbeat and its report both go.
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-QUIET", "quiet@example.test", now.Add(-25*time.Hour))
	seedStateReport(t, ctx, conn, orgID, stateReport{email: "quiet@example.test", serial: "S-QUIET", at: now.Add(-25 * time.Hour)})
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-LIVE", "live@example.test", now)
	// A quiet agent that predates serial reporting.
	seedAgentSync(t, ctx, conn, orgID, "old@example.test", now.Add(-25*time.Hour))

	before := fleetIDsByKey(t, ctx, store, orgID, now)
	require.Len(t, before, 5)
	for key, removable := range map[string]bool{
		"S-PRESENT":        false,
		"S-MISSING":        true,
		"S-QUIET":          true,
		"S-LIVE":           false,
		"old@example.test": true,
	} {
		require.Equal(t, removable, fleetRowRemovable(before[key]), key)
	}

	baseline, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionDeviceRemove)
	require.NoError(t, err)

	for _, key := range []string{"S-PRESENT", "S-LIVE"} {
		err := remover.Remove(ctx, orgID, fleetDeviceID(before[key]), actor, &actorEmail)
		require.ErrorIs(t, err, ErrDeviceStillReporting, key)
	}
	require.ErrorIs(t, remover.Remove(ctx, orgID, "agent:"+uuid.NewString(), actor, &actorEmail), ErrDeviceNotFound)
	require.ErrorIs(t, remover.Remove(ctx, orgID, "not-a-device", actor, &actorEmail), ErrDeviceNotFound)
	// The kind prefix is part of the id: an MDM row's UUID under agent: is
	// not that device.
	require.ErrorIs(t, remover.Remove(ctx, orgID, "agent:"+before["S-MISSING"].RowID.String(), actor, &actorEmail), ErrDeviceNotFound)
	// Another organization cannot reach this one's devices.
	require.ErrorIs(t, remover.Remove(ctx, "org_"+uuid.NewString(), fleetDeviceID(before["S-MISSING"]), actor, &actorEmail), ErrDeviceNotFound)

	for _, key := range []string{"S-MISSING", "S-QUIET", "old@example.test"} {
		require.NoError(t, remover.Remove(ctx, orgID, fleetDeviceID(before[key]), actor, &actorEmail), key)
	}

	after := fleetIDsByKey(t, ctx, store, orgID, now)
	require.Len(t, after, 2)
	require.Contains(t, after, "S-PRESENT")
	require.Contains(t, after, "S-LIVE")

	count, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionDeviceRemove)
	require.NoError(t, err)
	require.Equal(t, baseline+3, count, "one entry per removed device, none for refusals")

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionDeviceRemove, before["S-MISSING"].RowID.String())
	require.NoError(t, err)
	require.Equal(t, "device", record.SubjectType)
	require.Equal(t, "S-MISSING", record.SubjectDisplay)
	require.Equal(t, actor.ID, record.ActorID)
	snapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	require.Equal(t, true, snapshot["in_inventory"])
	require.Equal(t, "S-MISSING", snapshot["serial_number"])
	require.NotEmpty(t, snapshot["missing_since"])

	// A removed agent machine comes back when its agent reports again.
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-QUIET", "quiet@example.test", now)
	require.Contains(t, fleetIDsByKey(t, ctx, store, orgID, now), "S-QUIET")
}

// TestExpireStaleRemovesDevicesPastTheExpiryAge covers the sweep: only what
// stopped reporting more than DeviceExpiryAge ago goes, each with a
// device:expire entry naming the sweep, and a second run finds nothing.
func TestExpireStaleRemovesDevicesPastTheExpiryAge(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)
	cfg := mustUpsert(t, ctx, conn, store, orgID, validCreds(), validSettings(), true)
	now := time.Now().UTC()
	old := now.Add(-DeviceExpiryAge - 24*time.Hour)
	recent := now.Add(-10 * 24 * time.Hour)
	remover := newTestRemover(t, conn)

	seedMissingDeviceSince(t, ctx, conn, cfg.Config.ID, orgID, "mdm-old", "S-MDM-OLD", old)
	seedMissingDeviceSince(t, ctx, conn, cfg.Config.ID, orgID, "mdm-recent", "S-MDM-RECENT", recent)
	seedDeviceWithSerial(t, ctx, conn, cfg.Config.ID, orgID, "mdm-present", "", nil, "S-MDM-PRESENT", false)
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-AGENT-OLD", "a@example.test", old)
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-AGENT-RECENT", "b@example.test", recent)
	// An old heartbeat does not expire a machine whose report is recent.
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-AGENT-REPORTS", "c@example.test", old)
	seedStateReport(t, ctx, conn, orgID, stateReport{email: "c@example.test", serial: "S-AGENT-REPORTS", at: recent})
	seedAgentSync(t, ctx, conn, orgID, "legacy-old@example.test", old)
	seedAgentSync(t, ctx, conn, orgID, "legacy-recent@example.test", recent)

	before := fleetIDsByKey(t, ctx, store, orgID, now)
	require.Len(t, before, 8)

	baseline, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionDeviceExpire)
	require.NoError(t, err)

	removed, err := remover.ExpireStale(ctx)
	require.NoError(t, err)
	require.Equal(t, 3, removed)

	after := fleetIDsByKey(t, ctx, store, orgID, now)
	for _, gone := range []string{"S-MDM-OLD", "S-AGENT-OLD", "legacy-old@example.test"} {
		require.NotContains(t, after, gone)
	}
	for _, kept := range []string{"S-MDM-RECENT", "S-MDM-PRESENT", "S-AGENT-RECENT", "S-AGENT-REPORTS", "legacy-recent@example.test"} {
		require.Contains(t, after, kept)
	}

	count, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionDeviceExpire)
	require.NoError(t, err)
	require.Equal(t, baseline+3, count)

	record, err := audittest.LatestAuditLogByActionAndSubject(ctx, conn, audit.ActionDeviceExpire, before["S-AGENT-OLD"].RowID.String())
	require.NoError(t, err)
	require.Equal(t, string(urn.PrincipalTypeSystem), record.ActorType)
	require.Equal(t, "device-expiry", record.ActorID)
	require.Equal(t, orgID, record.OrganizationID)

	again, err := remover.ExpireStale(ctx)
	require.NoError(t, err)
	require.Zero(t, again, "a second run finds nothing left to expire")
}

// TestRemoveFleetDeviceLeavesNothingToResurface covers the evidence a row
// held back: removing a machine takes the account heartbeat it alone kept up,
// and removing a missing MDM device takes the quiet agent evidence the
// inventory row was hiding, so neither comes straight back as another row.
// A machine still heard from through any of that evidence is refused whole.
func TestRemoveFleetDeviceLeavesNothingToResurface(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)
	cfg := mustUpsert(t, ctx, conn, store, orgID, validCreds(), validSettings(), true)
	now := time.Now().UTC()
	stale := now.Add(-25 * time.Hour)
	remover := newTestRemover(t, conn)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "user_admin")

	// A normal poll writes both a machine and an account heartbeat.
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-USER", "user@example.test", stale)
	seedAgentSync(t, ctx, conn, orgID, "user@example.test", stale)
	// A retired MDM device whose agent also went quiet.
	seedDeviceWithSerial(t, ctx, conn, cfg.Config.ID, orgID, "mdm-gone", "", nil, "S-MDM-GONE", true)
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-MDM-GONE", "gone@example.test", stale)
	// An MDM device the MDM dropped while its agent kept reporting.
	seedDeviceWithSerial(t, ctx, conn, cfg.Config.ID, orgID, "mdm-live", "", nil, "S-MDM-LIVE", true)
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-MDM-LIVE", "live@example.test", now)
	// A shared machine: its heartbeat owner went quiet, another user did not.
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-SHARED", "owner@example.test", stale)
	seedStateReport(t, ctx, conn, orgID, stateReport{email: "owner@example.test", serial: "S-SHARED", at: stale})
	seedStateReport(t, ctx, conn, orgID, stateReport{email: "other@example.test", serial: "S-SHARED", at: now})
	// A machine that stopped sending its serial but still polls as its user:
	// removing the serial would surface the fresh account heartbeat instead.
	seedDeviceAgentSync(t, ctx, conn, orgID, "S-NO-SERIAL", "poll@example.test", stale)
	seedAgentSync(t, ctx, conn, orgID, "poll@example.test", now)

	before := fleetIDsByKey(t, ctx, store, orgID, now)
	require.Len(t, before, 5)
	require.Equal(t, "agent_active", before["S-SHARED"].CoverageBucket, "any user's fresh report keeps a shared machine active")
	require.False(t, fleetRowRemovable(before["S-SHARED"]))
	require.False(t, fleetRowRemovable(before["S-MDM-LIVE"]), "a missing device whose agent still reports is not offered")
	require.True(t, fleetRowRemovable(before["S-MDM-GONE"]))
	require.True(t, fleetRowRemovable(before["S-NO-SERIAL"]))

	require.NoError(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-USER"]), actor, nil))
	require.NoError(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-MDM-GONE"]), actor, nil))
	require.ErrorIs(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-MDM-LIVE"]), actor, nil), ErrDeviceStillReporting)
	require.ErrorIs(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-SHARED"]), actor, nil), ErrDeviceStillReporting)
	require.ErrorIs(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-NO-SERIAL"]), actor, nil), ErrDeviceStillReporting)
	// A second removal of the same device finds it gone, not reporting.
	require.ErrorIs(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-USER"]), actor, nil), ErrDeviceNotFound)
	require.ErrorIs(t, remover.Remove(ctx, orgID, fleetDeviceID(before["S-MDM-GONE"]), actor, nil), ErrDeviceNotFound)

	after := fleetIDsByKey(t, ctx, store, orgID, now)
	require.Len(t, after, 3)
	require.Contains(t, after, "S-MDM-LIVE")
	require.Contains(t, after, "S-SHARED")
	require.Contains(t, after, "S-NO-SERIAL", "a refused removal keeps the serial row")
	require.True(t, after["S-MDM-LIVE"].InInventory, "a refused removal deletes nothing")
}

// TestRemoveFleetDeviceKeepsAHeartbeatThatRefreshesMidRemoval holds a
// heartbeat's row lock in an ingestion-shaped write while a removal waits on
// it. Once the write commits, the delete must see the refreshed row, leave
// it, and refuse without an audit entry.
func TestRemoveFleetDeviceKeepsAHeartbeatThatRefreshesMidRemoval(t *testing.T) {
	t.Parallel()

	ctx, conn, store, orgID := newStoreTestDB(t)
	now := time.Now().UTC()
	remover := newTestRemover(t, conn)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, "user_admin")

	seedDeviceAgentSync(t, ctx, conn, orgID, "S-RACE", "race@example.test", now.Add(-25*time.Hour))
	before := fleetIDsByKey(t, ctx, store, orgID, now)
	require.True(t, fleetRowRemovable(before["S-RACE"]))

	baseline, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionDeviceRemove)
	require.NoError(t, err)

	refresh, err := conn.Begin(ctx) //nolint:glint // notestingrawsql: the held row lock is the behavior under test; reads and writes use generated SQLc methods.
	require.NoError(t, err)
	defer func() { _ = refresh.Rollback(ctx) }()
	require.NoError(t, testrepo.New(refresh).TouchDeviceAgentDeviceSyncFixture(ctx, testrepo.TouchDeviceAgentDeviceSyncFixtureParams{
		OrganizationID: orgID,
		SerialNumber:   "S-RACE",
	}))

	removal := make(chan error, 1)
	go func() { removal <- remover.Remove(ctx, orgID, fleetDeviceID(before["S-RACE"]), actor, nil) }()
	require.Eventually(t, func() bool {
		waiting, err := testrepo.New(conn).CountLockWaitsFixture(ctx)
		return err == nil && waiting > 0
	}, 10*time.Second, 20*time.Millisecond, "the removal should wait on the heartbeat's row lock")
	require.NoError(t, refresh.Commit(ctx))

	require.ErrorIs(t, <-removal, ErrDeviceStillReporting)
	after := fleetIDsByKey(t, ctx, store, orgID, now)
	require.Equal(t, "agent_active", after["S-RACE"].CoverageBucket)
	count, err := audittest.AuditLogCountByAction(ctx, conn, audit.ActionDeviceRemove)
	require.NoError(t, err)
	require.Equal(t, baseline, count)
}
