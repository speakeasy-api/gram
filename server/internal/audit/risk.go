package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	ActionRiskPolicyApprovalApprove      Action = "risk_policy:approval_approve"
	ActionRiskPolicyApprovalDeny         Action = "risk_policy:approval_deny"
	ActionRiskPolicyApprovalRequest      Action = "risk_policy:approval_request"
	ActionRiskPolicyBypassRequestApprove Action = "risk_policy:bypass_request_approve"
	ActionRiskPolicyBypassRequestCreate  Action = "risk_policy:bypass_request_create"
	ActionRiskPolicyBypassRequestDeny    Action = "risk_policy:bypass_request_deny"
	ActionRiskPolicyBypassRequestRevoke  Action = "risk_policy:bypass_request_revoke"
	ActionRiskPolicyChallengeAcknowledge Action = "risk_policy:challenge_acknowledge"
	ActionRiskPolicyCreate               Action = "risk_policy:create"
	ActionRiskPolicyUpdate               Action = "risk_policy:update"
	ActionRiskPolicyDelete               Action = "risk_policy:delete"
	ActionRiskPolicyEvalReviewDelete     Action = "risk_policy:eval_review_delete"
	ActionRiskPolicyEvalReviewSave       Action = "risk_policy:eval_review_save"
	ActionRiskPolicyTrigger              Action = "risk_policy:trigger"
)

type RiskPolicyBypassRequestMetadata struct {
	RequestID            string            `json:"request_id"`
	TargetKind           string            `json:"target_kind,omitempty"`
	TargetKey            string            `json:"target_key,omitempty"`
	TargetDimensions     map[string]string `json:"target_dimensions,omitempty"`
	RequesterUserID      string            `json:"requester_user_id"`
	GrantedPrincipalURNs []string          `json:"granted_principal_urns,omitempty"`
	PreviousStatus       string            `json:"previous_status,omitempty"`
	CurrentStatus        string            `json:"current_status"`
}

// RiskPolicyBypassRequestSnapshot is the audited state of one bypass request. It
// leaves out the requester's note, which can quote session content; readers
// with access to it get it from the bypass request itself.
type RiskPolicyBypassRequestSnapshot struct {
	ID                   string            `json:"id"`
	PolicyID             string            `json:"policy_id"`
	TargetKind           *string           `json:"target_kind,omitempty"`
	TargetLabel          *string           `json:"target_label,omitempty"`
	TargetKey            *string           `json:"target_key,omitempty"`
	TargetDimensions     map[string]string `json:"target_dimensions,omitempty"`
	RequesterUserID      string            `json:"requester_user_id"`
	RequesterEmail       *string           `json:"requester_email,omitempty"`
	Status               string            `json:"status"`
	DecidedBy            *string           `json:"decided_by,omitempty"`
	GrantedPrincipalURNs []string          `json:"granted_principal_urns,omitempty"`
	DecidedAt            *string           `json:"decided_at,omitempty"`
	CreatedAt            string            `json:"created_at"`
	UpdatedAt            string            `json:"updated_at"`
}

type RiskPolicyEvalReviewMetadata struct {
	ReviewID   string `json:"review_id,omitempty"`
	ChatID     string `json:"chat_id"`
	Verdict    string `json:"verdict,omitempty"`
	ReviewedBy string `json:"reviewed_by"`
}

// HasRiskPolicyBypassNote reports whether an audit entry's snapshots are bypass
// requests, whose stored form may carry the requester's note.
func HasRiskPolicyBypassNote(action string) bool {
	switch Action(action) {
	case ActionRiskPolicyBypassRequestCreate,
		ActionRiskPolicyBypassRequestApprove,
		ActionRiskPolicyBypassRequestDeny,
		ActionRiskPolicyBypassRequestRevoke:
		return true
	default:
		return false
	}
}

// StripRiskPolicyBypassNote removes the requester's note from a stored bypass
// request snapshot, leaving every other value byte for byte.
func StripRiskPolicyBypassNote(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return raw, nil
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &snapshot); err != nil {
		return nil, fmt.Errorf("unmarshal bypass request snapshot: %w", err)
	}
	if _, ok := snapshot["note"]; !ok {
		return raw, nil
	}
	delete(snapshot, "note")
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return nil, fmt.Errorf("marshal bypass request snapshot: %w", err)
	}
	return encoded, nil
}

type LogRiskPolicyCreateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string
}

func (l *Logger) LogRiskPolicyCreate(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyCreateEvent) error {
	action := ActionRiskPolicyCreate
	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

type LogRiskPolicyUpdateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string

	SnapshotBefore *types.RiskPolicy
	SnapshotAfter  *types.RiskPolicy
}

func (l *Logger) LogRiskPolicyUpdate(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyUpdateEvent) error {
	action := ActionRiskPolicyUpdate

	beforeSnapshot, err := marshalAuditPayload(event.SnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(event.SnapshotAfter)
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

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

type LogRiskPolicyDeleteEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string
}

func (l *Logger) LogRiskPolicyDelete(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyDeleteEvent) error {
	action := ActionRiskPolicyDelete
	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

type LogRiskPolicyTriggerEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string
}

func (l *Logger) LogRiskPolicyTrigger(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyTriggerEvent) error {
	action := ActionRiskPolicyTrigger
	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

type LogRiskPolicyEvalReviewEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string
	Metadata       *RiskPolicyEvalReviewMetadata
}

func (l *Logger) LogRiskPolicyEvalReviewSave(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyEvalReviewEvent) error {
	return l.logRiskPolicyEvalReview(ctx, dbtx, ActionRiskPolicyEvalReviewSave, event)
}

func (l *Logger) LogRiskPolicyEvalReviewDelete(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyEvalReviewEvent) error {
	return l.logRiskPolicyEvalReview(ctx, dbtx, ActionRiskPolicyEvalReviewDelete, event)
}

func (l *Logger) logRiskPolicyEvalReview(ctx context.Context, dbtx repo.DBTX, action Action, event LogRiskPolicyEvalReviewEvent) error {
	metadata, err := marshalAuditPayload(event.Metadata)
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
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

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

type LogRiskPolicyBypassRequestEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string

	PolicyBypassRequestSnapshotBefore *RiskPolicyBypassRequestSnapshot
	PolicyBypassRequestSnapshotAfter  *RiskPolicyBypassRequestSnapshot
	Metadata                          *RiskPolicyBypassRequestMetadata
}

func (l *Logger) LogRiskPolicyBypassRequestCreate(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyBypassRequestEvent) error {
	return l.logRiskPolicyBypassRequest(ctx, dbtx, ActionRiskPolicyBypassRequestCreate, event)
}

func (l *Logger) LogRiskPolicyBypassRequestApprove(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyBypassRequestEvent) error {
	return l.logRiskPolicyBypassRequest(ctx, dbtx, ActionRiskPolicyBypassRequestApprove, event)
}

func (l *Logger) LogRiskPolicyBypassRequestDeny(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyBypassRequestEvent) error {
	return l.logRiskPolicyBypassRequest(ctx, dbtx, ActionRiskPolicyBypassRequestDeny, event)
}

func (l *Logger) LogRiskPolicyBypassRequestRevoke(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyBypassRequestEvent) error {
	return l.logRiskPolicyBypassRequest(ctx, dbtx, ActionRiskPolicyBypassRequestRevoke, event)
}

func (l *Logger) logRiskPolicyBypassRequest(ctx context.Context, dbtx repo.DBTX, action Action, event LogRiskPolicyBypassRequestEvent) error {
	beforeSnapshot, err := marshalAuditPayload(event.PolicyBypassRequestSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(event.PolicyBypassRequestSnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	metadata, err := marshalAuditPayload(event.Metadata)
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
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

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

type LogRiskPolicyChallengeAcknowledgeEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string
}

// LogRiskPolicyChallengeAcknowledge records a self-service acknowledgement of a
// warn (challenge) policy. Log-safe fields only — never the matched value.
func (l *Logger) LogRiskPolicyChallengeAcknowledge(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyChallengeAcknowledgeEvent) error {
	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(ActionRiskPolicyChallengeAcknowledge),

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}

// RiskPolicyApprovalSnapshot is the audited state of one approval request. It
// leaves out the request token and the call's arguments.
type RiskPolicyApprovalSnapshot struct {
	ID             string  `json:"id"`
	PolicyID       string  `json:"policy_id"`
	PolicyVersion  int64   `json:"policy_version"`
	Status         string  `json:"status"`
	RequesterURN   string  `json:"requester_urn"`
	Surface        string  `json:"surface"`
	ToolName       string  `json:"tool_name"`
	Reason         *string `json:"reason,omitempty"`
	RequestedScope *string `json:"requested_scope,omitempty"`
	GrantedScope   *string `json:"granted_scope,omitempty"`
	DecidedByURN   *string `json:"decided_by_urn,omitempty"`
	DecidedVia     *string `json:"decided_via,omitempty"`
	DecisionNote   *string `json:"decision_note,omitempty"`
	RequestedAt    *string `json:"requested_at,omitempty"`
	DecidedAt      *string `json:"decided_at,omitempty"`
	ExpiresAt      *string `json:"expires_at,omitempty"`
}

// LogRiskPolicyApprovalEvent records one step of an approval request: the
// agent filing it, or an approver deciding it.
type LogRiskPolicyApprovalEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RiskPolicyID   uuid.UUID //nolint:glint // auditeventurnnaming: TODO(AGE-1954): introduce urn.RiskPolicy and migrate to RiskPolicyURN; pending team discussion
	RiskPolicyName string

	ApprovalSnapshotBefore *RiskPolicyApprovalSnapshot
	ApprovalSnapshotAfter  *RiskPolicyApprovalSnapshot
}

func (l *Logger) LogRiskPolicyApprovalRequest(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyApprovalEvent) error {
	return l.logRiskPolicyApproval(ctx, dbtx, ActionRiskPolicyApprovalRequest, event)
}

func (l *Logger) LogRiskPolicyApprovalApprove(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyApprovalEvent) error {
	return l.logRiskPolicyApproval(ctx, dbtx, ActionRiskPolicyApprovalApprove, event)
}

func (l *Logger) LogRiskPolicyApprovalDeny(ctx context.Context, dbtx repo.DBTX, event LogRiskPolicyApprovalEvent) error {
	return l.logRiskPolicyApproval(ctx, dbtx, ActionRiskPolicyApprovalDeny, event)
}

func (l *Logger) logRiskPolicyApproval(ctx context.Context, dbtx repo.DBTX, action Action, event LogRiskPolicyApprovalEvent) error {
	beforeSnapshot, err := marshalAuditPayload(event.ApprovalSnapshotBefore)
	if err != nil {
		return fmt.Errorf("marshal %s before snapshot: %w", action, err)
	}

	afterSnapshot, err := marshalAuditPayload(event.ApprovalSnapshotAfter)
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

		SubjectID:          event.RiskPolicyID.String(),
		SubjectType:        string(subjectTypeRiskPolicy),
		SubjectDisplayName: conv.ToPGTextEmpty(event.RiskPolicyName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RiskPolicyV1})
}
