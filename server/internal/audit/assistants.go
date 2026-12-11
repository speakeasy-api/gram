package audit

import (
	"bytes"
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
	ActionAssistantToolCall          Action = "assistant:tool_call"
	ActionAssistantIdentityProvision Action = "assistant:identity_provision"
	ActionAssistantRuntimeSwitch     Action = "assistant:runtime_switch"
)

// HasAssistantToolCallParams reports whether an audit row belongs to assistant
// activity that may carry tool-call parameters in metadata.
func HasAssistantToolCallParams(action, subjectType string) bool {
	return action == string(ActionAssistantToolCall) || subjectType == string(subjectTypeAssistant)
}

// StripAssistantToolCallParams removes tool-call argument content fields from a
// decoded audit metadata map, returning nil if no non-content keys remain.
func StripAssistantToolCallParams(metadata map[string]any) map[string]any {
	if len(metadata) == 0 {
		return metadata
	}
	delete(metadata, "params")
	delete(metadata, "params_truncated")
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

// StripAssistantToolCallParamsJSON removes tool-call argument content fields
// from serialized audit metadata JSON without parsing numeric values, returning
// nil if no keys remain. Non-object JSON values are returned unchanged so
// callers handle them consistently with other audit rows.
func StripAssistantToolCallParamsJSON(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return raw, nil
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &metadata); err != nil {
		return nil, fmt.Errorf("unmarshal assistant audit metadata: %w", err)
	}
	delete(metadata, "params")
	delete(metadata, "params_truncated")
	if len(metadata) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("marshal stripped assistant audit metadata: %w", err)
	}
	return encoded, nil
}

// LogAssistantToolCallEvent records an assistant-initiated tool call. The
// subject is the assistant; the tool, toolset, thread, and chat are carried in
// metadata. Tool-call arguments live in the chat transcript, not the audit log.
// The thread id identifies the activation that the call belongs to — the
// originating trigger_instance_id is stamped on assistant_thread_events rows
// and is intentionally not resolved here to keep the tool call hot path free
// of extra queries.
type LogAssistantToolCallEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	AssistantURN urn.Assistant
	Thread       uuid.UUID
	Chat         string
	ToolsetSlug  string
	ToolName     string
	ToolURN      urn.Tool

	// Authorizer is the user a principal credential acts for, when the call
	// was made with one; the credential's principal is then the actor.
	Authorizer *urn.Principal
}

func (l *Logger) LogAssistantToolCall(ctx context.Context, dbtx repo.DBTX, event LogAssistantToolCallEvent) error {
	action := ActionAssistantToolCall

	meta := map[string]any{
		"toolset_slug": event.ToolsetSlug,
		"tool_name":    event.ToolName,
		"tool_urn":     event.ToolURN.String(),
	}
	if event.Thread != uuid.Nil {
		meta["thread_id"] = event.Thread.String()
	}
	if event.Authorizer != nil {
		meta["authorizer_urn"] = event.Authorizer.String()
	}
	if event.Chat != "" {
		meta["chat_id"] = event.Chat
	}

	metadata, err := marshalAuditPayload(meta)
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

		SubjectID:          event.AssistantURN.ID.String(),
		SubjectType:        string(subjectTypeAssistant),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ToolName),
		SubjectSlug:        conv.ToPGTextEmpty(event.ToolsetSlug),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       metadata,
		ActingSurface:  conv.ToPGTextEmpty(""),
		ActingClientID: conv.ToPGTextEmpty(""),
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.AssistantToolCallV1})
}

// LogAssistantIdentityProvisionEvent records that an assistant was bound to a
// dedicated agent. The agent's own creation and policy are audited as agent
// events; this entry links the assistant to that agent.
type LogAssistantIdentityProvisionEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	AssistantURN  urn.Assistant
	AssistantName string
	AgentURN      urn.Identity
}

func (l *Logger) LogAssistantIdentityProvision(ctx context.Context, dbtx repo.DBTX, event LogAssistantIdentityProvisionEvent) error {
	action := ActionAssistantIdentityProvision

	metadata, err := marshalAuditPayload(map[string]any{"agent_id": event.AgentURN.ID})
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

		SubjectID:          event.AssistantURN.ID.String(),
		SubjectType:        string(subjectTypeAssistant),
		SubjectDisplayName: conv.ToPGTextEmpty(event.AssistantName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       metadata,
		ActingSurface:  conv.ToPGTextEmpty(""),
		ActingClientID: conv.ToPGTextEmpty(""),
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.AssistantIdentityV1})
}

// LogAssistantRuntimeSwitchEvent records that an assistant's selected runtime
// changed. The versions are carried in metadata.
type LogAssistantRuntimeSwitchEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	AssistantURN  urn.Assistant
	AssistantName string
	FromVersion   int
	ToVersion     int
}

func (l *Logger) LogAssistantRuntimeSwitch(ctx context.Context, dbtx repo.DBTX, event LogAssistantRuntimeSwitchEvent) error {
	action := ActionAssistantRuntimeSwitch

	metadata, err := marshalAuditPayload(map[string]any{"from_runtime_version": event.FromVersion, "to_runtime_version": event.ToVersion})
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

		SubjectID:          event.AssistantURN.ID.String(),
		SubjectType:        string(subjectTypeAssistant),
		SubjectDisplayName: conv.ToPGTextEmpty(event.AssistantName),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       metadata,
		ActingSurface:  conv.ToPGTextEmpty(""),
		ActingClientID: conv.ToPGTextEmpty(""),
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.AssistantRuntimeV1})
}
