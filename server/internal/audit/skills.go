package audit

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	ActionSkillCreate              Action = "skill:create"
	ActionSkillAddVersion          Action = "skill:add_version"
	ActionSkillPromoteVersion      Action = "skill:promote_version"
	ActionSkillRestoreVersion      Action = "skill:restore_version"
	ActionSkillUpdate              Action = "skill:update"
	ActionSkillArchive             Action = "skill:archive"
	ActionSkillDistribute          Action = "skill:distribute"
	ActionSkillUpdateDistribution  Action = "skill:update_distribution"
	ActionSkillUndistribute        Action = "skill:undistribute"
	ActionSkillShareLinkCreate     Action = "skill:share_link_create"
	ActionSkillShareLinkRevoke     Action = "skill:share_link_revoke"
	ActionSkillSuggestionApprove   Action = "skill:suggestion_approve"
	ActionSkillSuggestionDismiss   Action = "skill:suggestion_dismiss"
	ActionSkillLink                Action = "skill:link"
	ActionSkillUpdateLink          Action = "skill:update_link"
	ActionSkillUnlink              Action = "skill:unlink"
	ActionSkillChangeRequestOpen   Action = "skill:change_request_open"
	ActionSkillChangeRequestUpdate Action = "skill:change_request_update"
	ActionSkillChangeRequestMerge  Action = "skill:change_request_merge"
	ActionSkillChangeRequestClose  Action = "skill:change_request_close"
)

// SkillSnapshot captures content-free parent state for skill audit events. It
// deliberately excludes Summary because registry summaries may contain
// manifest-derived content.
type SkillSnapshot struct {
	ID              string
	ProjectID       string
	Name            string
	DisplayName     string
	SourceKind      string
	Classification  string
	Tags            []string
	LatestVersionID string
	VersionCount    int64
	CreatedAt       string
	UpdatedAt       string
	ArchivedAt      *string
}

// SkillDistributionSnapshot excludes all manifest-derived skill content.
type SkillDistributionSnapshot struct {
	ID              string
	ProjectID       string
	SkillID         string
	PluginID        *string
	AssistantID     *string
	PinnedVersionID *string
	// ResolvedVersionID is nil when the distribution has no version it can
	// serve.
	ResolvedVersionID *string
	Channel           string
	CreatedByUserID   string
	RevokedAt         *string
	CreatedAt         string
	UpdatedAt         string
}

// SkillLinkSnapshot captures a skill's link to the MCP surface that serves
// it. Like SkillDistributionSnapshot it excludes all manifest-derived content.
type SkillLinkSnapshot struct {
	ID              string
	ProjectID       string
	SkillID         string
	TargetKind      string
	MCPServerID     *string
	MetaMCPServerID *string
	PinnedVersionID *string
	CreatedByUserID string
	CreatedAt       string
	UpdatedAt       string
	DeletedAt       *string
}

type LogSkillCreateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN         urn.Skill
	SkillName        string
	SkillDisplayName string
}

func (l *Logger) LogSkillCreate(ctx context.Context, dbtx repo.DBTX, event LogSkillCreateEvent) error {
	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(ActionSkillCreate),

		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

type LogSkillAddVersionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN            urn.Skill
	SkillName           string
	SkillDisplayName    string
	SkillSnapshotBefore *SkillSnapshot
	SkillSnapshotAfter  *SkillSnapshot
}

func (l *Logger) LogSkillAddVersion(ctx context.Context, dbtx repo.DBTX, event LogSkillAddVersionEvent) error {
	action := ActionSkillAddVersion

	beforeSnapshot, err := marshalAuditPayload(event.SkillSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(event.SkillSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

type LogSkillSuggestionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN           urn.Skill
	SkillName          string
	SkillDisplayName   string
	SuggestionMetadata SkillSuggestionMetadata
}

type SkillSuggestionMetadata struct {
	SuggestionID       uuid.UUID
	BaseVersionID      uuid.UUID
	ResultingVersionID uuid.NullUUID
	Edited             bool
}

func (l *Logger) logSkillSuggestion(ctx context.Context, dbtx repo.DBTX, action Action, event LogSkillSuggestionEvent) error {
	metadataValues := map[string]any{
		"suggestion_id":   event.SuggestionMetadata.SuggestionID.String(),
		"base_version_id": event.SuggestionMetadata.BaseVersionID.String(),
	}
	if event.SuggestionMetadata.ResultingVersionID.Valid {
		metadataValues["resulting_version_id"] = event.SuggestionMetadata.ResultingVersionID.UUID.String()
		metadataValues["edited"] = event.SuggestionMetadata.Edited
	}
	metadata, err := marshalAuditPayload(metadataValues)
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:         false,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:          conv.PtrToPGTextEmpty(event.ActorSlug),
		Action:             string(action),
		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),
		BeforeSnapshot:     nil,
		AfterSnapshot:      nil,
		Metadata:           metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

func (l *Logger) LogSkillSuggestionApprove(ctx context.Context, dbtx repo.DBTX, event LogSkillSuggestionEvent) error {
	return l.logSkillSuggestion(ctx, dbtx, ActionSkillSuggestionApprove, event)
}

func (l *Logger) LogSkillSuggestionDismiss(ctx context.Context, dbtx repo.DBTX, event LogSkillSuggestionEvent) error {
	return l.logSkillSuggestion(ctx, dbtx, ActionSkillSuggestionDismiss, event)
}

type LogSkillUpdateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN            urn.Skill
	SkillName           string
	SkillDisplayName    string
	SkillSnapshotBefore *SkillSnapshot
	SkillSnapshotAfter  *SkillSnapshot
}

func (l *Logger) logSkillUpdate(ctx context.Context, dbtx repo.DBTX, action Action, event LogSkillUpdateEvent, metadata []byte) error {
	beforeSnapshot, err := marshalAuditPayload(event.SkillSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}
	afterSnapshot, err := marshalAuditPayload(event.SkillSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:         false,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:          conv.PtrToPGTextEmpty(event.ActorSlug),
		Action:             string(action),
		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),
		BeforeSnapshot:     beforeSnapshot,
		AfterSnapshot:      afterSnapshot,
		Metadata:           metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

func (l *Logger) LogSkillUpdate(ctx context.Context, dbtx repo.DBTX, event LogSkillUpdateEvent) error {
	return l.logSkillUpdate(ctx, dbtx, ActionSkillUpdate, event, nil)
}

// LogSkillPromoteVersionEvent describes a captured version that became an
// authored one.
type LogSkillPromoteVersionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN            urn.Skill
	SkillName           string
	SkillDisplayName    string
	SkillSnapshotBefore *SkillSnapshot
	SkillSnapshotAfter  *SkillSnapshot

	PromotionMetadata SkillPromotionMetadata
}

// SkillPromotionMetadata names the promoted version, which the snapshots do not
// when another authored version stays current.
type SkillPromotionMetadata struct {
	PromotedVersionID uuid.UUID
}

func (l *Logger) LogSkillPromoteVersion(ctx context.Context, dbtx repo.DBTX, event LogSkillPromoteVersionEvent) error {
	action := ActionSkillPromoteVersion
	metadata, err := marshalAuditPayload(map[string]any{
		"promoted_version_id": event.PromotionMetadata.PromotedVersionID.String(),
	})
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	return l.logSkillUpdate(ctx, dbtx, action, LogSkillUpdateEvent{
		OrganizationID:      event.OrganizationID,
		ProjectID:           event.ProjectID,
		Actor:               event.Actor,
		ActorDisplayName:    event.ActorDisplayName,
		ActorSlug:           event.ActorSlug,
		SkillURN:            event.SkillURN,
		SkillName:           event.SkillName,
		SkillDisplayName:    event.SkillDisplayName,
		SkillSnapshotBefore: event.SkillSnapshotBefore,
		SkillSnapshotAfter:  event.SkillSnapshotAfter,
	}, metadata)
}

type LogSkillRestoreVersionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN            urn.Skill
	SkillName           string
	SkillDisplayName    string
	SkillSnapshotBefore *SkillSnapshot
	SkillSnapshotAfter  *SkillSnapshot
}

func (l *Logger) LogSkillRestoreVersion(ctx context.Context, dbtx repo.DBTX, event LogSkillRestoreVersionEvent) error {
	return l.logSkillUpdate(ctx, dbtx, ActionSkillRestoreVersion, LogSkillUpdateEvent(event), nil)
}

type LogSkillArchiveEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN            urn.Skill
	SkillName           string
	SkillDisplayName    string
	SkillSnapshotBefore *SkillSnapshot
	SkillSnapshotAfter  *SkillSnapshot
}

func (l *Logger) LogSkillArchive(ctx context.Context, dbtx repo.DBTX, event LogSkillArchiveEvent) error {
	action := ActionSkillArchive

	beforeSnapshot, err := marshalAuditPayload(event.SkillSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(event.SkillSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

type skillDistributionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN                   urn.Skill
	SkillName                  string
	SkillDisplayName           string
	DistributionSnapshotBefore *SkillDistributionSnapshot
	DistributionSnapshotAfter  *SkillDistributionSnapshot
}

func (l *Logger) logSkillDistribution(ctx context.Context, dbtx repo.DBTX, action Action, event skillDistributionEvent) error {
	beforeSnapshot, err := marshalAuditPayload(event.DistributionSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}
	afterSnapshot, err := marshalAuditPayload(event.DistributionSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:         false,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:          conv.PtrToPGTextEmpty(event.ActorSlug),
		Action:             string(action),
		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),
		BeforeSnapshot:     beforeSnapshot,
		AfterSnapshot:      afterSnapshot,
		Metadata:           nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

type LogSkillDistributeEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN                  urn.Skill
	SkillName                 string
	SkillDisplayName          string
	DistributionSnapshotAfter *SkillDistributionSnapshot
}

func (l *Logger) LogSkillDistribute(ctx context.Context, dbtx repo.DBTX, event LogSkillDistributeEvent) error {
	return l.logSkillDistribution(ctx, dbtx, ActionSkillDistribute, skillDistributionEvent{
		OrganizationID:             event.OrganizationID,
		ProjectID:                  event.ProjectID,
		Actor:                      event.Actor,
		ActorDisplayName:           event.ActorDisplayName,
		ActorSlug:                  event.ActorSlug,
		SkillURN:                   event.SkillURN,
		SkillName:                  event.SkillName,
		SkillDisplayName:           event.SkillDisplayName,
		DistributionSnapshotBefore: nil,
		DistributionSnapshotAfter:  event.DistributionSnapshotAfter,
	})
}

type LogSkillUpdateDistributionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN                   urn.Skill
	SkillName                  string
	SkillDisplayName           string
	DistributionSnapshotBefore *SkillDistributionSnapshot
	DistributionSnapshotAfter  *SkillDistributionSnapshot
}

func (l *Logger) LogSkillUpdateDistribution(ctx context.Context, dbtx repo.DBTX, event LogSkillUpdateDistributionEvent) error {
	return l.logSkillDistribution(ctx, dbtx, ActionSkillUpdateDistribution, skillDistributionEvent(event))
}

type skillShareLinkEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN         urn.Skill
	SkillName        string
	SkillDisplayName string
	ShareLinkURN     urn.SkillShareLink
}

// logSkillShareLink records share-link life-cycle events. The metadata carries
// only the share-link row id — never the share token itself.
func (l *Logger) logSkillShareLink(ctx context.Context, dbtx repo.DBTX, action Action, event skillShareLinkEvent) error {
	metadata, err := marshalAuditPayload(map[string]any{
		"share_link_id": event.ShareLinkURN.ID.String(),
	})
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:         false,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:          conv.PtrToPGTextEmpty(event.ActorSlug),
		Action:             string(action),
		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),
		BeforeSnapshot:     nil,
		AfterSnapshot:      nil,
		Metadata:           metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

type LogSkillShareLinkCreateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN         urn.Skill
	SkillName        string
	SkillDisplayName string
	ShareLinkURN     urn.SkillShareLink
}

func (l *Logger) LogSkillShareLinkCreate(ctx context.Context, dbtx repo.DBTX, event LogSkillShareLinkCreateEvent) error {
	return l.logSkillShareLink(ctx, dbtx, ActionSkillShareLinkCreate, skillShareLinkEvent(event))
}

type LogSkillShareLinkRevokeEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN         urn.Skill
	SkillName        string
	SkillDisplayName string
	ShareLinkURN     urn.SkillShareLink
}

func (l *Logger) LogSkillShareLinkRevoke(ctx context.Context, dbtx repo.DBTX, event LogSkillShareLinkRevokeEvent) error {
	return l.logSkillShareLink(ctx, dbtx, ActionSkillShareLinkRevoke, skillShareLinkEvent(event))
}

type LogSkillUndistributeEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN                   urn.Skill
	SkillName                  string
	SkillDisplayName           string
	DistributionSnapshotBefore *SkillDistributionSnapshot
	DistributionSnapshotAfter  *SkillDistributionSnapshot
}

func (l *Logger) LogSkillUndistribute(ctx context.Context, dbtx repo.DBTX, event LogSkillUndistributeEvent) error {
	return l.logSkillDistribution(ctx, dbtx, ActionSkillUndistribute, skillDistributionEvent(event))
}

type skillLinkEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN           urn.Skill
	SkillName          string
	SkillDisplayName   string
	LinkSnapshotBefore *SkillLinkSnapshot
	LinkSnapshotAfter  *SkillLinkSnapshot
}

func (l *Logger) logSkillLink(ctx context.Context, dbtx repo.DBTX, action Action, event skillLinkEvent) error {
	beforeSnapshot, err := marshalAuditPayload(event.LinkSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}
	afterSnapshot, err := marshalAuditPayload(event.LinkSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:         false,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:          conv.PtrToPGTextEmpty(event.ActorSlug),
		Action:             string(action),
		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),
		BeforeSnapshot:     beforeSnapshot,
		AfterSnapshot:      afterSnapshot,
		Metadata:           nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}

type LogSkillLinkEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN          urn.Skill
	SkillName         string
	SkillDisplayName  string
	LinkSnapshotAfter *SkillLinkSnapshot
}

// LogSkillLink records a skill newly linked to an MCP surface.
func (l *Logger) LogSkillLink(ctx context.Context, dbtx repo.DBTX, event LogSkillLinkEvent) error {
	return l.logSkillLink(ctx, dbtx, ActionSkillLink, skillLinkEvent{
		OrganizationID:     event.OrganizationID,
		ProjectID:          event.ProjectID,
		Actor:              event.Actor,
		ActorDisplayName:   event.ActorDisplayName,
		ActorSlug:          event.ActorSlug,
		SkillURN:           event.SkillURN,
		SkillName:          event.SkillName,
		SkillDisplayName:   event.SkillDisplayName,
		LinkSnapshotBefore: nil,
		LinkSnapshotAfter:  event.LinkSnapshotAfter,
	})
}

type LogSkillUpdateLinkEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN           urn.Skill
	SkillName          string
	SkillDisplayName   string
	LinkSnapshotBefore *SkillLinkSnapshot
	LinkSnapshotAfter  *SkillLinkSnapshot
}

// LogSkillUpdateLink records a change to the version pin of a live link.
func (l *Logger) LogSkillUpdateLink(ctx context.Context, dbtx repo.DBTX, event LogSkillUpdateLinkEvent) error {
	return l.logSkillLink(ctx, dbtx, ActionSkillUpdateLink, skillLinkEvent(event))
}

type LogSkillUnlinkEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN           urn.Skill
	SkillName          string
	SkillDisplayName   string
	LinkSnapshotBefore *SkillLinkSnapshot
	LinkSnapshotAfter  *SkillLinkSnapshot
}

// LogSkillUnlink records a link removed from the MCP surface that served the
// skill through it.
func (l *Logger) LogSkillUnlink(ctx context.Context, dbtx repo.DBTX, event LogSkillUnlinkEvent) error {
	return l.logSkillLink(ctx, dbtx, ActionSkillUnlink, skillLinkEvent(event))
}

// LogSkillChangeRequestEvent records a step in the life of a change request:
// a proposed edit to a skill that changes nothing until it is merged.
type LogSkillChangeRequestEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	SkillURN              urn.Skill
	SkillName             string
	SkillDisplayName      string
	ChangeRequestMetadata SkillChangeRequestMetadata
}

// SkillChangeRequestMetadata names the change request and the versions it
// relates to. It carries the title, never the proposed content.
type SkillChangeRequestMetadata struct {
	ChangeRequestID uuid.UUID
	Title           string
	BaseVersionID   uuid.UUID
	// Revision is the change request's revision after this step. An update
	// that logs revision N replaced revision N-1, even when the title and
	// base stayed the same.
	Revision int64

	// MergedVersionID is the version a merge recorded. Nil for every other
	// step.
	MergedVersionID *uuid.UUID
}

// LogSkillChangeRequestOpen records a newly proposed change.
func (l *Logger) LogSkillChangeRequestOpen(ctx context.Context, dbtx repo.DBTX, event LogSkillChangeRequestEvent) error {
	return l.logSkillChangeRequest(ctx, dbtx, ActionSkillChangeRequestOpen, event)
}

// LogSkillChangeRequestUpdate records an edit to what an open change request
// proposes.
func (l *Logger) LogSkillChangeRequestUpdate(ctx context.Context, dbtx repo.DBTX, event LogSkillChangeRequestEvent) error {
	return l.logSkillChangeRequest(ctx, dbtx, ActionSkillChangeRequestUpdate, event)
}

// LogSkillChangeRequestMerge records a merge. The version it created is
// logged on its own as skill:add_version.
func (l *Logger) LogSkillChangeRequestMerge(ctx context.Context, dbtx repo.DBTX, event LogSkillChangeRequestEvent) error {
	return l.logSkillChangeRequest(ctx, dbtx, ActionSkillChangeRequestMerge, event)
}

// LogSkillChangeRequestClose records a change request closed without a merge.
func (l *Logger) LogSkillChangeRequestClose(ctx context.Context, dbtx repo.DBTX, event LogSkillChangeRequestEvent) error {
	return l.logSkillChangeRequest(ctx, dbtx, ActionSkillChangeRequestClose, event)
}

func (l *Logger) logSkillChangeRequest(ctx context.Context, dbtx repo.DBTX, action Action, event LogSkillChangeRequestEvent) error {
	metadataValues := map[string]any{
		"change_request_id": event.ChangeRequestMetadata.ChangeRequestID.String(),
		"title":             event.ChangeRequestMetadata.Title,
		"base_version_id":   event.ChangeRequestMetadata.BaseVersionID.String(),
		"revision":          event.ChangeRequestMetadata.Revision,
	}
	if event.ChangeRequestMetadata.MergedVersionID != nil {
		metadataValues["merged_version_id"] = event.ChangeRequestMetadata.MergedVersionID.String()
	}
	metadata, err := marshalAuditPayload(metadataValues)
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	entry := repo.InsertAuditLogParams{
		IsInternal:         false,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:          conv.PtrToPGTextEmpty(event.ActorSlug),
		Action:             string(action),
		SubjectID:          event.SkillURN.ID.String(),
		SubjectType:        string(subjectTypeSkill),
		SubjectDisplayName: conv.ToPGTextEmpty(event.SkillDisplayName),
		SubjectSlug:        conv.ToPGTextEmpty(event.SkillName),
		BeforeSnapshot:     nil,
		AfterSnapshot:      nil,
		Metadata:           metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.SkillV1})
}
