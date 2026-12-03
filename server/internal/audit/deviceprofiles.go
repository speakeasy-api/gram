package audit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	ActionDeviceProfileCreate       Action = "device_profile:create"
	ActionDeviceProfileUpdate       Action = "device_profile:update"
	ActionDeviceProfileDelete       Action = "device_profile:delete"
	ActionDeviceProfileRulesReplace Action = "device_profile_rules:replace"
)

// DeviceProfileSnapshot is a device profile as an admin saved it.
type DeviceProfileSnapshot struct {
	// Name is the profile's name.
	Name string `json:"name"`

	// Layer is the settings layer the profile writes.
	Layer string `json:"layer"`

	// Harnesses are the harnesses the profile configures.
	Harnesses []string `json:"harnesses"`

	// Configurations are the profile's typed configurations.
	Configurations []DeviceProfileConfigurationSnapshot `json:"configurations"`
}

// DeviceProfileConfigurationSnapshot is one typed configuration of a profile.
// Configuration bodies never carry credentials.
type DeviceProfileConfigurationSnapshot struct {
	// Type is the configuration type.
	Type string `json:"type"`

	// Body is the configuration as stored.
	Body json.RawMessage `json:"body"`
}

// DeviceProfileRulesSnapshot is an organization's whole rule list, top first.
type DeviceProfileRulesSnapshot struct {
	// Rules are the rules in list order.
	Rules []DeviceProfileRuleSnapshot `json:"rules"`
}

// DeviceProfileRuleSnapshot is one rule in the list.
type DeviceProfileRuleSnapshot struct {
	// Position is the rule's place in the list, from 0 at the top.
	Position int32 `json:"position"`

	// PrincipalURN is the rule's audience.
	PrincipalURN string `json:"principal_urn"`

	// ProfileID is the profile the rule applies.
	ProfileID string `json:"profile_id"`

	// ProfileName is that profile's name when the list was saved.
	ProfileName string `json:"profile_name"`
}

type LogDeviceProfileCreateEvent struct {
	OrganizationID string

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	DeviceProfileURN urn.DeviceProfile
	ProfileName      string

	DeviceProfileSnapshotAfter *DeviceProfileSnapshot
}

func (l *Logger) LogDeviceProfileCreate(ctx context.Context, dbtx repo.DBTX, event LogDeviceProfileCreateEvent) error {
	return l.logDeviceProfile(ctx, dbtx, ActionDeviceProfileCreate, event.OrganizationID, event.Actor, event.ActorDisplayName, event.ActorSlug, event.DeviceProfileURN, event.ProfileName, nil, event.DeviceProfileSnapshotAfter)
}

type LogDeviceProfileUpdateEvent struct {
	OrganizationID string

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	DeviceProfileURN urn.DeviceProfile
	ProfileName      string

	DeviceProfileSnapshotBefore *DeviceProfileSnapshot
	DeviceProfileSnapshotAfter  *DeviceProfileSnapshot
}

func (l *Logger) LogDeviceProfileUpdate(ctx context.Context, dbtx repo.DBTX, event LogDeviceProfileUpdateEvent) error {
	return l.logDeviceProfile(ctx, dbtx, ActionDeviceProfileUpdate, event.OrganizationID, event.Actor, event.ActorDisplayName, event.ActorSlug, event.DeviceProfileURN, event.ProfileName, event.DeviceProfileSnapshotBefore, event.DeviceProfileSnapshotAfter)
}

type LogDeviceProfileDeleteEvent struct {
	OrganizationID string

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	DeviceProfileURN urn.DeviceProfile
	ProfileName      string

	DeviceProfileSnapshotBefore *DeviceProfileSnapshot
}

func (l *Logger) LogDeviceProfileDelete(ctx context.Context, dbtx repo.DBTX, event LogDeviceProfileDeleteEvent) error {
	return l.logDeviceProfile(ctx, dbtx, ActionDeviceProfileDelete, event.OrganizationID, event.Actor, event.ActorDisplayName, event.ActorSlug, event.DeviceProfileURN, event.ProfileName, event.DeviceProfileSnapshotBefore, nil)
}

func (l *Logger) logDeviceProfile(
	ctx context.Context,
	dbtx repo.DBTX,
	action Action,
	organizationID string,
	actor urn.Principal,
	actorDisplayName *string,
	actorSlug *string,
	profileURN urn.DeviceProfile,
	profileName string,
	before *DeviceProfileSnapshot,
	after *DeviceProfileSnapshot,
) error {
	beforeSnapshot, err := marshalAuditPayload(before)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(after)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: organizationID,
		ProjectID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},

		ActorID:          actor.ID,
		ActorType:        string(actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(actorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(actorSlug),

		Action: string(action),

		SubjectID:          profileURN.ID.String(),
		SubjectType:        string(subjectTypeDeviceProfile),
		SubjectDisplayName: conv.ToPGTextEmpty(profileName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.DeviceProfileV1})
}

// LogDeviceProfileRulesReplaceEvent records a replacement of the
// organization's whole rule list. Rules have no identity across saves, so
// one entry with the list before and after describes the change.
type LogDeviceProfileRulesReplaceEvent struct {
	OrganizationID string

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	DeviceProfileRulesSnapshotBefore *DeviceProfileRulesSnapshot
	DeviceProfileRulesSnapshotAfter  *DeviceProfileRulesSnapshot
}

func (l *Logger) LogDeviceProfileRulesReplace(ctx context.Context, dbtx repo.DBTX, event LogDeviceProfileRulesReplaceEvent) error {
	action := ActionDeviceProfileRulesReplace

	beforeSnapshot, err := marshalAuditPayload(event.DeviceProfileRulesSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(event.DeviceProfileRulesSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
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

		SubjectID:          event.OrganizationID,
		SubjectType:        string(subjectTypeDeviceProfileRules),
		SubjectDisplayName: conv.ToPGTextEmpty(""),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.DeviceProfileV1})
}
