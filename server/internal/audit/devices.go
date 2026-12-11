package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// A device is one entry in an organization's fleet: a device from a connected
// MDM's inventory, or a machine running the device agent that no inventory
// holds. Its subject id is the UUID in its fleet device id (mdm:<uuid> or
// agent:<uuid>); the snapshot's in_inventory says which kind it was.
const (
	// ActionDeviceRemove records an admin removing a device that stopped
	// reporting.
	ActionDeviceRemove Action = "device:remove"
	// ActionDeviceExpire records the expiry sweep removing a device that
	// stopped reporting long enough ago.
	ActionDeviceExpire Action = "device:expire"
)

// DeviceSnapshot describes a removed device as the fleet last showed it.
type DeviceSnapshot struct {
	InInventory  bool       `json:"in_inventory"`
	Provider     *string    `json:"provider,omitempty"`
	SerialNumber *string    `json:"serial_number,omitempty"`
	Hostname     *string    `json:"hostname,omitempty"`
	UserEmail    *string    `json:"user_email,omitempty"`
	MissingSince *time.Time `json:"missing_since,omitempty"`
	LastSeenAt   time.Time  `json:"last_seen_at"`
}

type LogDeviceRemoveEvent struct {
	OrganizationID string

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	DeviceURN         urn.Device
	DeviceDisplayName string
	DeviceSnapshot    *DeviceSnapshot
}

func (l *Logger) LogDeviceRemove(ctx context.Context, dbtx repo.DBTX, event LogDeviceRemoveEvent) error {
	return l.logDeviceRemoval(ctx, dbtx, ActionDeviceRemove, event)
}

// LogDeviceExpireEvent carries the same fields as a removal; the actor is the
// sweep's system principal.
type LogDeviceExpireEvent LogDeviceRemoveEvent

func (l *Logger) LogDeviceExpire(ctx context.Context, dbtx repo.DBTX, event LogDeviceExpireEvent) error {
	return l.logDeviceRemoval(ctx, dbtx, ActionDeviceExpire, LogDeviceRemoveEvent(event))
}

func (l *Logger) logDeviceRemoval(ctx context.Context, dbtx repo.DBTX, action Action, event LogDeviceRemoveEvent) error {
	beforeSnapshot, err := marshalAuditPayload(event.DeviceSnapshot)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.DeviceURN.ID.String(),
		SubjectType:        string(subjectTypeDevice),
		SubjectDisplayName: conv.ToPGTextEmpty(event.DeviceDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.DeviceV1})
}
