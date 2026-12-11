package deviceintegrations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceintegrations/repo"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// DeviceExpiryAge is how long a device must have stopped reporting before the
// expiry sweep removes it: an MDM device missing from the inventory, or an
// agent-only machine whose agent went quiet. Long enough that a laptop left
// in a drawer for a quarter survives.
const DeviceExpiryAge = 90 * 24 * time.Hour

// expiryPageSize bounds each page the sweep reads from one organization's
// fleet.
const expiryPageSize = 200

var (
	ErrDeviceNotFound       = errors.New("device not found")
	ErrDeviceStillReporting = errors.New("device is still reporting")
)

// expiryActor is the principal the sweep's audit entries name.
var expiryActor = urn.NewSystemPrincipal("device-expiry")

// fleetRowRemovable reports whether a fleet device stopped reporting: an MDM
// device the MDM no longer lists and whose own agent is quiet, or an
// agent-only machine whose agent went quiet. Anything else would come
// straight back on its next sync or poll. The fleet query decides it.
func fleetRowRemovable(row repo.ListFleetDevicesRow) bool {
	return row.Removable
}

// Remover deletes devices that stopped reporting from an organization's
// fleet, recording an audit entry for each. It does no authorization: the
// management API authorizes before calling it, and the expiry sweep acts as
// a system principal.
type Remover struct {
	logger   *slog.Logger
	db       *pgxpool.Pool
	repo     *repo.Queries
	features feature.Provider
	audit    *audit.Logger
}

func NewRemover(logger *slog.Logger, db *pgxpool.Pool, features feature.Provider, auditLogger *audit.Logger) *Remover {
	return &Remover{
		logger:   logger.With(attr.SlogComponent("deviceintegrations.remover")),
		db:       db,
		repo:     repo.New(db),
		features: features,
		audit:    auditLogger,
	}
}

// Remove deletes one device an admin chose by its fleet device id. It
// returns ErrDeviceNotFound when the organization's fleet has no such device,
// and ErrDeviceStillReporting when the device is not removable or reported
// again before it could be removed.
func (r *Remover) Remove(ctx context.Context, organizationID string, deviceID string, actor urn.Principal, actorDisplayName *string) error {
	rowID, err := parseFleetDeviceID(deviceID)
	if err != nil {
		return ErrDeviceNotFound
	}

	activeCutoff := time.Now().UTC().Add(-activeWindow)
	rows, err := r.repo.ListFleetDevices(ctx, repo.ListFleetDevicesParams{
		Provider:       pgtype.Text{String: "", Valid: false},
		InInventory:    pgtype.Bool{Bool: false, Valid: false},
		CursorID:       uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Bucket:         pgtype.Text{String: "", Valid: false},
		PolicyState:    pgtype.Text{String: "", Valid: false},
		RowID:          uuid.NullUUID{UUID: rowID, Valid: true},
		StaleBefore:    pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false},
		UserIds:        nil,
		UserEmails:     nil,
		PageLimit:      2,
		DeviceLevel:    deviceLevelCoverage(ctx, r.logger, r.db, r.features, organizationID),
		ActiveCutoff:   conv.ToPGTimestamptz(activeCutoff),
		OrganizationID: organizationID,
	})
	if err != nil {
		return fmt.Errorf("look up fleet device: %w", err)
	}

	// An MDM row and an agent-only row cannot share a UUID in practice, but
	// the id's kind prefix is what names the device, so match on all of it.
	var found *repo.ListFleetDevicesRow
	for i := range rows {
		if fleetDeviceID(rows[i]) == deviceID {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		return ErrDeviceNotFound
	}
	if !fleetRowRemovable(*found) {
		return ErrDeviceStillReporting
	}

	return r.removeAndLog(ctx, organizationID, *found, activeCutoff, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: 0, Valid: false}, func(ctx context.Context, dbtx repo.DBTX, event audit.LogDeviceRemoveEvent) error {
		event.Actor = actor
		event.ActorDisplayName = actorDisplayName
		return r.audit.LogDeviceRemove(ctx, dbtx, event)
	})
}

// ExpireStale removes every device, across every organization, that stopped
// reporting more than DeviceExpiryAge ago, skipping any heard from since. Each device commits on its own, so
// a retry only repeats what is still there. It returns how many it removed.
func (r *Remover) ExpireStale(ctx context.Context) (int, error) {
	staleBefore := time.Now().UTC().Add(-DeviceExpiryAge)
	organizationIDs, err := r.repo.ListOrganizationsWithStaleDevices(ctx, conv.ToPGTimestamptz(staleBefore))
	if err != nil {
		return 0, fmt.Errorf("list organizations with stale devices: %w", err)
	}

	var errs []error
	total := 0
	for _, organizationID := range organizationIDs {
		n, err := r.expireOrganization(ctx, organizationID, staleBefore)
		total += n
		if err != nil {
			errs = append(errs, fmt.Errorf("expire devices for organization %s: %w", organizationID, err))
		}
	}
	return total, errors.Join(errs...)
}

func (r *Remover) expireOrganization(ctx context.Context, organizationID string, staleBefore time.Time) (int, error) {
	deviceLevel := deviceLevelCoverage(ctx, r.logger, r.db, r.features, organizationID)
	activeCutoff := time.Now().UTC().Add(-activeWindow)

	removed := 0
	cursor := uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	for {
		rows, err := r.repo.ListFleetDevices(ctx, repo.ListFleetDevicesParams{
			Provider:       pgtype.Text{String: "", Valid: false},
			InInventory:    pgtype.Bool{Bool: false, Valid: false},
			CursorID:       cursor,
			Bucket:         pgtype.Text{String: "", Valid: false},
			PolicyState:    pgtype.Text{String: "", Valid: false},
			RowID:          uuid.NullUUID{UUID: uuid.Nil, Valid: false},
			StaleBefore:    conv.ToPGTimestamptz(staleBefore),
			UserIds:        nil,
			UserEmails:     nil,
			PageLimit:      expiryPageSize,
			DeviceLevel:    deviceLevel,
			ActiveCutoff:   conv.ToPGTimestamptz(activeCutoff),
			OrganizationID: organizationID,
		})
		if err != nil {
			return removed, fmt.Errorf("list stale fleet devices: %w", err)
		}

		for _, row := range rows {
			err := r.removeAndLog(ctx, organizationID, row, staleBefore, conv.ToPGTimestamptz(staleBefore), func(ctx context.Context, dbtx repo.DBTX, event audit.LogDeviceRemoveEvent) error {
				event.Actor = expiryActor
				event.ActorDisplayName = nil
				return r.audit.LogDeviceExpire(ctx, dbtx, audit.LogDeviceExpireEvent(event))
			})
			switch {
			case err == nil:
				removed++
			case errors.Is(err, ErrDeviceNotFound), errors.Is(err, ErrDeviceStillReporting):
				// Gone already, or heard from since the page was read.
			default:
				return removed, err
			}
		}

		if len(rows) < expiryPageSize {
			return removed, nil
		}
		cursor = uuid.NullUUID{UUID: rows[len(rows)-1].RowID, Valid: true}
	}
}

// removeAndLog deletes one fleet row and records its audit entry in the same
// transaction. Each delete takes only rows quiet since quietSince, and the
// transaction rolls back with ErrDeviceStillReporting when what is left would
// still put the device in the fleet: a fresh heartbeat or report, or an MDM
// inventory that lists the machine again. ErrDeviceNotFound means another
// removal got there first.
func (r *Remover) removeAndLog(
	ctx context.Context,
	organizationID string,
	row repo.ListFleetDevicesRow,
	quietSince time.Time,
	missingBefore pgtype.Timestamptz,
	logEvent func(context.Context, repo.DBTX, audit.LogDeviceRemoveEvent) error,
) error {
	dbtx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin device removal: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	q := r.repo.WithTx(dbtx)
	quiet := conv.ToPGTimestamptz(quietSince)
	serial := ""
	if row.SerialNumber.Valid {
		serial = row.SerialNumber.String
	}

	switch {
	case row.InInventory:
		deleted, err := q.DeleteMissingMdmDevice(ctx, repo.DeleteMissingMdmDeviceParams{
			ID:             row.RowID,
			OrganizationID: organizationID,
			MissingBefore:  missingBefore,
		})
		if err != nil {
			return fmt.Errorf("delete missing mdm device: %w", err)
		}
		if deleted == 0 {
			found, err := q.MdmDeviceExists(ctx, repo.MdmDeviceExistsParams{ID: row.RowID, OrganizationID: organizationID})
			if err != nil {
				return fmt.Errorf("check mdm device: %w", err)
			}
			if found {
				return ErrDeviceStillReporting
			}
			return ErrDeviceNotFound
		}
		// The inventory row held the machine's agent evidence back from the
		// fleet; take it too, or the machine reappears as agent-only.
		if serial != "" {
			if _, err := r.deleteSerialEvidence(ctx, q, organizationID, serial, quiet); err != nil {
				return err
			}
			left, err := q.CountSerialEvidence(ctx, repo.CountSerialEvidenceParams{OrganizationID: organizationID, SerialNumber: serial})
			if err != nil {
				return fmt.Errorf("count serial evidence: %w", err)
			}
			if left.InventoryRows == 0 && left.AgentRows > 0 {
				return ErrDeviceStillReporting
			}
		}
	case serial != "":
		deleted, err := r.deleteSerialEvidence(ctx, q, organizationID, serial, quiet)
		if err != nil {
			return err
		}
		left, err := q.CountSerialEvidence(ctx, repo.CountSerialEvidenceParams{OrganizationID: organizationID, SerialNumber: serial})
		if err != nil {
			return fmt.Errorf("count serial evidence: %w", err)
		}
		if left.AgentRows > 0 || left.InventoryRows > 0 {
			return ErrDeviceStillReporting
		}
		if deleted == 0 {
			return ErrDeviceNotFound
		}
	case row.UserEmail.Valid && row.UserEmail.String != "":
		deleted, err := q.DeleteQuietAgentUser(ctx, repo.DeleteQuietAgentUserParams{
			OrganizationID: organizationID,
			Email:          row.UserEmail.String,
			QuietSince:     quiet,
		})
		if err != nil {
			return fmt.Errorf("delete agent user: %w", err)
		}
		left, err := q.CountUserEvidence(ctx, repo.CountUserEvidenceParams{OrganizationID: organizationID, Email: row.UserEmail.String})
		if err != nil {
			return fmt.Errorf("count user evidence: %w", err)
		}
		if left > 0 {
			return ErrDeviceStillReporting
		}
		if deleted == 0 {
			return ErrDeviceNotFound
		}
	default:
		return ErrDeviceNotFound
	}

	if err := logEvent(ctx, dbtx, audit.LogDeviceRemoveEvent{
		OrganizationID:    organizationID,
		Actor:             expiryActor,
		ActorDisplayName:  nil,
		ActorSlug:         nil,
		DeviceURN:         urn.NewDevice(row.RowID),
		DeviceDisplayName: fleetDeviceDisplayName(row),
		DeviceSnapshot:    fleetDeviceSnapshot(row),
	}); err != nil {
		return fmt.Errorf("log device removal: %w", err)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return fmt.Errorf("commit device removal: %w", err)
	}
	return nil
}

// deleteSerialEvidence deletes a machine's quiet heartbeat and reports, then
// the account heartbeats of users it leaves with no agent evidence. It
// returns how many heartbeat and report rows it deleted, or
// ErrDeviceStillReporting when a fresh account heartbeat would surface as a
// serial-less device in the machine's place.
func (r *Remover) deleteSerialEvidence(ctx context.Context, q *repo.Queries, organizationID, serial string, quiet pgtype.Timestamptz) (int64, error) {
	res, err := q.DeleteQuietSerialEvidence(ctx, repo.DeleteQuietSerialEvidenceParams{
		OrganizationID: organizationID,
		SerialNumber:   serial,
		QuietSince:     quiet,
	})
	if err != nil {
		return 0, fmt.Errorf("delete serial evidence: %w", err)
	}
	if len(res.Emails) > 0 {
		if _, err := q.DeleteOrphanedAccountHeartbeats(ctx, repo.DeleteOrphanedAccountHeartbeatsParams{
			OrganizationID: organizationID,
			Emails:         res.Emails,
			QuietSince:     quiet,
		}); err != nil {
			return 0, fmt.Errorf("delete orphaned account heartbeats: %w", err)
		}
		exposed, err := q.CountExposedAccountHeartbeats(ctx, repo.CountExposedAccountHeartbeatsParams{
			OrganizationID: organizationID,
			Emails:         res.Emails,
		})
		if err != nil {
			return 0, fmt.Errorf("count exposed account heartbeats: %w", err)
		}
		if exposed > 0 {
			return 0, ErrDeviceStillReporting
		}
	}
	return res.Deleted, nil
}

// fleetDeviceDisplayName names a device the way an admin recognizes it.
func fleetDeviceDisplayName(row repo.ListFleetDevicesRow) string {
	for _, v := range []pgtype.Text{row.Hostname, row.SerialNumber, row.UserEmail} {
		if v.Valid && v.String != "" {
			return v.String
		}
	}
	return ""
}

func fleetDeviceSnapshot(row repo.ListFleetDevicesRow) *audit.DeviceSnapshot {
	var missingSince *time.Time
	if row.MissingSince.Valid {
		t := row.MissingSince.Time
		missingSince = &t
	}
	return &audit.DeviceSnapshot{
		InInventory:  row.InInventory,
		Provider:     conv.PtrEmpty(row.Provider),
		SerialNumber: pgTextPtr(row.SerialNumber),
		Hostname:     pgTextPtr(row.Hostname),
		UserEmail:    pgTextPtr(row.UserEmail),
		MissingSince: missingSince,
		LastSeenAt:   row.LastSeenAt.Time,
	}
}
