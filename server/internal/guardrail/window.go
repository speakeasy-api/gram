// Package guardrail evaluates pending tool calls against session context
// and the policies assigned to a project.
package guardrail

import (
	"context"
	"encoding/json"
	"time"
)

// Event carries a message and its delivery context. The engine decides
// whether to record the message or assess it based on Message.Kind.
type Event struct {
	Session Session
	Message Message

	AttemptID   string // Each pending attempt, including a retry, has a fresh ID.
	OperationID string // Preserved across related attempts when supplied.
}

// MessageKind distinguishes a proposed tool invocation from recorded history.
type MessageKind string

const (
	MessageUser            MessageKind = "user"
	MessageAssistant       MessageKind = "assistant"
	MessagePendingToolCall MessageKind = "pending_tool_call"
	MessageToolCall        MessageKind = "tool_call"
	MessageToolResult      MessageKind = "tool_result"
)

// ToolOrigin distinguishes a native tool from an MCP tool whose server
// identity may be unavailable. The zero value means the origin is unknown.
type ToolOrigin string

const (
	ToolOriginUnknown ToolOrigin = ""
	ToolOriginNative  ToolOrigin = "native"
	ToolOriginMCP     ToolOrigin = "mcp"
)

// Message represents one conversation turn, proposed call or recorded tool event.
type Message struct {
	ID      string // Identifies this message independently of any correlated tool call.
	Kind    MessageKind
	Content string

	// ToolCallID links a recorded invocation and its result within the
	// session. Preserve it in the window and leave it empty when unavailable.
	ToolCallID string
	Tool       string
	ToolOrigin ToolOrigin
	// ServerIdentity is an opaque, credential-free key for an MCP endpoint.
	// An empty key for an MCP tool leaves server applicability unresolved.
	ServerIdentity string
	Arguments      json.RawMessage
}

// Session identifies a conversation within an authenticated scope and hook
// source. If the hook omits the ID, the empty value must never be used as a
// shared history key for unrelated calls.
type Session struct {
	ID     string
	Scope  Scope
	Source string
}

// Window contains only history preceding the current message. Messages
// follow the optional summary in chronological order. State.Current is
// always supplied separately.
type Window struct {
	ID        string // Identifies this frozen view, including any summary.
	SessionID string
	CreatedAt time.Time
	Summary   string
	Messages  []Message
}

// WindowStore maintains session history and provides a window for action evaluation.
type WindowStore interface {
	// Append records history. Copy any argument bytes retained after the call.
	Append(context.Context, Event) error

	// Read identifies the session and the exact view used for this attempt.
	// Subsequent appends must leave the returned view unchanged.
	// A new session can have empty history. A failed read returns an error.
	Read(context.Context, Session) (Window, error)
}

// Scope identifies the organisation, project and actor from the authenticated
// hook context. The engine uses it to select policies and scope session reads.
type Scope struct {
	OrganizationID string
	ProjectID      string
	ActorID        string

	// Roles are the actor's authenticated roles for policy matching.
	// A nil slice means unavailable. An empty non-nil slice means no roles.
	Roles []string
}
