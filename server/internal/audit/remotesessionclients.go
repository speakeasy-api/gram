package audit

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	ActionRemoteSessionClientCreate                  Action = "remote-session-client:create"
	ActionRemoteSessionClientDuplicate               Action = "remote-session-client:duplicate"
	ActionRemoteSessionClientUpdate                  Action = "remote-session-client:update"
	ActionRemoteSessionClientDelete                  Action = "remote-session-client:delete"
	ActionRemoteSessionClientAttachMcpServer         Action = "remote-session-client:attach-mcp-server"
	ActionRemoteSessionClientDetachMcpServer         Action = "remote-session-client:detach-mcp-server"
	ActionRemoteSessionClientRevokeSessions          Action = "remote-session-client:revoke-sessions"
	ActionRemoteSessionClientAttachUserSessionIssuer Action = "remote-session-client:attach-user-session-issuer"
	ActionRemoteSessionClientDetachUserSessionIssuer Action = "remote-session-client:detach-user-session-issuer"
	ActionRemoteSessionClientAttachJsonWebKeySet     Action = "remote-session-client:attach-json-web-key-set"
	ActionRemoteSessionClientDetachJsonWebKeySet     Action = "remote-session-client:detach-json-web-key-set"

	ActionRemoteSessionClientEnableIdentityChaining       Action = "remote-session-client:enable-identity-chaining"
	ActionRemoteSessionClientUpdateIdentityChainingScopes Action = "remote-session-client:update-identity-chaining-scopes"
	ActionRemoteSessionClientDisableIdentityChaining      Action = "remote-session-client:disable-identity-chaining"
)

type LogRemoteSessionClientCreateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.

	// SnapshotAfter is the created client, recording its credential owner and
	// authentication settings. Nil when the caller records the create without
	// one.
	SnapshotAfter *types.RemoteSessionClient
}

func (l *Logger) LogRemoteSessionClientCreate(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientCreateEvent) error {
	action := ActionRemoteSessionClientCreate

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

		SubjectID:          event.RemoteSessionClientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ClientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RemoteSessionClientV1})
}

// RemoteSessionClientDuplicateRegistration names where a duplicated client's
// outbound credentials came from.
type RemoteSessionClientDuplicateRegistration string

const (
	// RemoteSessionClientDuplicateRegistrationCopied: the copy reuses the
	// source's client_id and stored secret.
	RemoteSessionClientDuplicateRegistrationCopied RemoteSessionClientDuplicateRegistration = "copied"

	// RemoteSessionClientDuplicateRegistrationRegistered: the caller supplied a
	// fresh upstream registration for the copy.
	RemoteSessionClientDuplicateRegistrationRegistered RemoteSessionClientDuplicateRegistration = "registered"

	// RemoteSessionClientDuplicateRegistrationMetadataDocument: the copy is a
	// client metadata document client with its own hosted document.
	RemoteSessionClientDuplicateRegistrationMetadataDocument RemoteSessionClientDuplicateRegistration = "metadata_document"
)

type LogRemoteSessionClientDuplicateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	// RemoteSessionClientURN is the new client.
	RemoteSessionClientURN urn.RemoteSessionClient

	// ClientID is the new client's upstream client_id.
	ClientID string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.

	// SourceRemoteSessionClientURN is the client the configuration was copied
	// from, which is left unchanged.
	SourceRemoteSessionClientURN urn.RemoteSessionClient

	// Registration records where the new client's outbound credentials came from.
	Registration RemoteSessionClientDuplicateRegistration

	// SnapshotAfter is the created client.
	SnapshotAfter *types.RemoteSessionClient
}

// LogRemoteSessionClientDuplicate records a client created as a copy of
// another. The subject is the new client; the source is captured in metadata.
func (l *Logger) LogRemoteSessionClientDuplicate(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientDuplicateEvent) error {
	action := ActionRemoteSessionClientDuplicate

	afterSnapshot, err := marshalAuditPayload(event.SnapshotAfter)
	if err != nil {
		return fmt.Errorf("marshal %s after snapshot: %w", action, err)
	}

	metadata, err := marshalAuditPayload(map[string]any{
		"source_remote_session_client_id": event.SourceRemoteSessionClientURN.ID.String(),
		"registration":                    string(event.Registration),
	})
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

		SubjectID:          event.RemoteSessionClientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ClientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  afterSnapshot,
		Metadata:       metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RemoteSessionClientV1})
}

type LogRemoteSessionClientUpdateEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.

	SnapshotBefore *types.RemoteSessionClient
	SnapshotAfter  *types.RemoteSessionClient
}

func (l *Logger) LogRemoteSessionClientUpdate(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientUpdateEvent) error {
	action := ActionRemoteSessionClientUpdate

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

		SubjectID:          event.RemoteSessionClientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ClientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: beforeSnapshot,
		AfterSnapshot:  afterSnapshot,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RemoteSessionClientV1})
}

type LogRemoteSessionClientDeleteEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.
}

func (l *Logger) LogRemoteSessionClientDelete(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientDeleteEvent) error {
	action := ActionRemoteSessionClientDelete
	entry := repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: event.OrganizationID,
		ProjectID:      uuid.NullUUID{UUID: event.ProjectID, Valid: event.ProjectID != uuid.Nil},

		ActorID:          event.Actor.ID,
		ActorType:        string(event.Actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(event.ActorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(event.ActorSlug),

		Action: string(action),

		SubjectID:          event.RemoteSessionClientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ClientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       nil,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RemoteSessionClientV1})
}

type LogRemoteSessionClientDetachMcpServerEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.
	McpServerURN           urn.McpServer
	McpServerName          string
}

// LogRemoteSessionClientAttachMcpServerEvent describes an administrator
// associating a remote_session_client with one MCP server.
type LogRemoteSessionClientAttachMcpServerEvent LogRemoteSessionClientDetachMcpServerEvent

// LogRemoteSessionClientAttachMcpServer records that a remote_session_client was
// associated with an MCP server through an explicit attach. The affected MCP
// server is captured in metadata so the audit trail names the server whose
// authentication changed.
func (l *Logger) LogRemoteSessionClientAttachMcpServer(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientAttachMcpServerEvent) error {
	return l.logRemoteSessionClientMcpServerChange(ctx, dbtx, ActionRemoteSessionClientAttachMcpServer, LogRemoteSessionClientDetachMcpServerEvent(event))
}

// LogRemoteSessionClientDetachMcpServer records that a remote_session_client
// was detached from an MCP server, either by an organization admin removing
// the binding from the server's inbound session issuer or by removing the
// server's own client association. The affected MCP server is captured in
// metadata so the audit trail names the server whose authentication changed.
func (l *Logger) LogRemoteSessionClientDetachMcpServer(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientDetachMcpServerEvent) error {
	return l.logRemoteSessionClientMcpServerChange(ctx, dbtx, ActionRemoteSessionClientDetachMcpServer, event)
}

func (l *Logger) logRemoteSessionClientMcpServerChange(ctx context.Context, dbtx repo.DBTX, action Action, event LogRemoteSessionClientDetachMcpServerEvent) error {
	metadata, err := marshalAuditPayload(map[string]any{
		"mcp_server_id":   event.McpServerURN.ID.String(),
		"mcp_server_name": event.McpServerName,
	})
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

		SubjectID:          event.RemoteSessionClientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ClientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RemoteSessionClientV1})
}

// LogRemoteSessionClientUserSessionIssuerAttachmentEvent describes an attach or
// detach of a user_session_issuer to/from a remote_session_client through the
// join table. The affected user_session_issuer is captured in metadata; there
// is no before/after snapshot since the action and subject fully describe the
// change.
type LogRemoteSessionClientUserSessionIssuerAttachmentEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.
	UserSessionIssuerURN   urn.UserSessionIssuer
}

// LogRemoteSessionClientAttachUserSessionIssuer records that a user_session_issuer
// was attached to a remote_session_client via the join table.
func (l *Logger) LogRemoteSessionClientAttachUserSessionIssuer(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientUserSessionIssuerAttachmentEvent) error {
	return l.logRemoteSessionClientUserSessionIssuerAttachment(ctx, dbtx, ActionRemoteSessionClientAttachUserSessionIssuer, event)
}

// LogRemoteSessionClientDetachUserSessionIssuer records that a user_session_issuer
// was detached from a remote_session_client via the join table.
func (l *Logger) LogRemoteSessionClientDetachUserSessionIssuer(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientUserSessionIssuerAttachmentEvent) error {
	return l.logRemoteSessionClientUserSessionIssuerAttachment(ctx, dbtx, ActionRemoteSessionClientDetachUserSessionIssuer, event)
}

func (l *Logger) logRemoteSessionClientUserSessionIssuerAttachment(ctx context.Context, dbtx repo.DBTX, action Action, event LogRemoteSessionClientUserSessionIssuerAttachmentEvent) error {
	metadata, err := marshalAuditPayload(map[string]any{
		"user_session_issuer_id": event.UserSessionIssuerURN.ID.String(),
	})
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	return l.log(ctx, dbtx, auditEntry{
		Params: remoteSessionClientAttachmentRow(remoteSessionClientAttachment{
			organizationID:   event.OrganizationID,
			projectID:        event.ProjectID,
			actor:            event.Actor,
			actorDisplayName: event.ActorDisplayName,
			actorSlug:        event.ActorSlug,
			action:           action,
			clientURN:        event.RemoteSessionClientURN,
			clientID:         event.ClientID,
			metadata:         metadata,
		}),
		OutboxEvent: events.RemoteSessionClientV1,
	})
}

// LogRemoteSessionClientJsonWebKeySetAttachmentEvent describes an attach or detach of
// a JSON Web Key Set to/from a remote_session_client. The set is captured in
// metadata rather than as a before/after snapshot, matching the
// user_session_issuer attachment events on this subject: the action names the
// direction and the metadata names the set, which together fully describe the
// change. On a detach the set recorded is the one that was removed, so the
// entry stays readable without joining the preceding attach.
type LogRemoteSessionClientJsonWebKeySetAttachmentEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.
	JsonWebKeySetURN       urn.JsonWebKeySet
}

// LogRemoteSessionClientAttachJsonWebKeySet records that a JSON Web Key Set was
// attached to a remote_session_client.
func (l *Logger) LogRemoteSessionClientAttachJsonWebKeySet(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientJsonWebKeySetAttachmentEvent) error {
	return l.logRemoteSessionClientJsonWebKeySetAttachment(ctx, dbtx, ActionRemoteSessionClientAttachJsonWebKeySet, event)
}

// LogRemoteSessionClientDetachJsonWebKeySet records that a JSON Web Key Set was
// detached from a remote_session_client.
func (l *Logger) LogRemoteSessionClientDetachJsonWebKeySet(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientJsonWebKeySetAttachmentEvent) error {
	return l.logRemoteSessionClientJsonWebKeySetAttachment(ctx, dbtx, ActionRemoteSessionClientDetachJsonWebKeySet, event)
}

func (l *Logger) logRemoteSessionClientJsonWebKeySetAttachment(ctx context.Context, dbtx repo.DBTX, action Action, event LogRemoteSessionClientJsonWebKeySetAttachmentEvent) error {
	metadata, err := marshalAuditPayload(map[string]any{
		"json_web_key_set_id": event.JsonWebKeySetURN.ID.String(),
	})
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	return l.log(ctx, dbtx, auditEntry{
		Params: remoteSessionClientAttachmentRow(remoteSessionClientAttachment{
			organizationID:   event.OrganizationID,
			projectID:        event.ProjectID,
			actor:            event.Actor,
			actorDisplayName: event.ActorDisplayName,
			actorSlug:        event.ActorSlug,
			action:           action,
			clientURN:        event.RemoteSessionClientURN,
			clientID:         event.ClientID,
			metadata:         metadata,
		}),
		OutboxEvent: events.RemoteSessionClientV1,
	})
}

type LogRemoteSessionClientRevokeSessionsEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.
	RevokedCount           int64
}

// LogRemoteSessionClientRevokeSessions records a bulk revoke of every session
// minted against a client as a single audit event on the client subject
// (mirroring how a client delete records one event for its cascaded session
// deletes), with the revoked count captured in metadata.
func (l *Logger) LogRemoteSessionClientRevokeSessions(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientRevokeSessionsEvent) error {
	action := ActionRemoteSessionClientRevokeSessions

	metadata, err := marshalAuditPayload(map[string]any{
		"revoked_count": event.RevokedCount,
	})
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

		SubjectID:          event.RemoteSessionClientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(event.ClientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       metadata,
	}

	return l.log(ctx, dbtx, auditEntry{Params: entry, OutboxEvent: events.RemoteSessionClientV1})
}

// remoteSessionClientAttachment is the shape both attachment writers on this
// subject share: an action naming the direction, the client as subject, and the
// attached resource in metadata. No before/after snapshot, because the action
// and the metadata already describe the change in full.
type remoteSessionClientAttachment struct {
	organizationID   string
	projectID        uuid.UUID
	actor            urn.Principal
	actorDisplayName *string
	actorSlug        *string
	action           Action
	clientURN        urn.RemoteSessionClient
	clientID         string
	metadata         []byte
}

// remoteSessionClientAttachmentRow builds the audit row for attaching or
// detaching something to a remote_session_client, so the user_session_issuer
// and JSON Web Key Set writers cannot drift apart as the row shape changes.
func remoteSessionClientAttachmentRow(a remoteSessionClientAttachment) repo.InsertAuditLogParams {
	return repo.InsertAuditLogParams{
		IsInternal:     false,
		OrganizationID: a.organizationID,
		ProjectID:      uuid.NullUUID{UUID: a.projectID, Valid: a.projectID != uuid.Nil},

		ActorID:          a.actor.ID,
		ActorType:        string(a.actor.Type),
		ActorDisplayName: conv.PtrToPGTextEmpty(a.actorDisplayName),
		ActorSlug:        conv.PtrToPGTextEmpty(a.actorSlug),

		Action: string(a.action),

		SubjectID:          a.clientURN.ID.String(),
		SubjectType:        string(subjectTypeRemoteSessionClient),
		SubjectDisplayName: conv.ToPGTextEmpty(a.clientID),
		SubjectSlug:        conv.ToPGTextEmpty(""),

		BeforeSnapshot: nil,
		AfterSnapshot:  nil,
		Metadata:       a.metadata,
	}
}

// LogRemoteSessionClientIdentityChainingEvent records a change to the identity
// chaining binding that routes an inbound session issuer's users to a resource
// through this client. The binding is captured in metadata; scopes carry the
// requested scopes after the change and, for a scope update, before it.
type LogRemoteSessionClientIdentityChainingEvent struct {
	OrganizationID string
	ProjectID      uuid.UUID

	Actor            urn.Principal
	ActorDisplayName *string
	ActorSlug        *string

	RemoteSessionClientURN urn.RemoteSessionClient
	ClientID               string    //nolint:glint // auditeventurnnaming: RFC 7591 client_id (issuer-assigned opaque string), distinct from the resource's URN/UUID.
	BindingID              uuid.UUID //nolint:glint // auditeventurnnaming: EMA bindings have no URN; recorded in metadata only.
	UserSessionIssuerURN   urn.UserSessionIssuer
	RemoteSessionIssuerURN urn.RemoteSessionIssuer
	Resource               string
	Generation             int64
	State                  string
	ScopesBefore           []string
	ScopesAfter            []string
}

func (l *Logger) LogRemoteSessionClientEnableIdentityChaining(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientIdentityChainingEvent) error {
	return l.logRemoteSessionClientIdentityChaining(ctx, dbtx, ActionRemoteSessionClientEnableIdentityChaining, event)
}

func (l *Logger) LogRemoteSessionClientUpdateIdentityChainingScopes(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientIdentityChainingEvent) error {
	return l.logRemoteSessionClientIdentityChaining(ctx, dbtx, ActionRemoteSessionClientUpdateIdentityChainingScopes, event)
}

func (l *Logger) LogRemoteSessionClientDisableIdentityChaining(ctx context.Context, dbtx repo.DBTX, event LogRemoteSessionClientIdentityChainingEvent) error {
	return l.logRemoteSessionClientIdentityChaining(ctx, dbtx, ActionRemoteSessionClientDisableIdentityChaining, event)
}

func (l *Logger) logRemoteSessionClientIdentityChaining(ctx context.Context, dbtx repo.DBTX, action Action, event LogRemoteSessionClientIdentityChainingEvent) error {
	payload := map[string]any{
		"binding_id":               event.BindingID.String(),
		"user_session_issuer_id":   event.UserSessionIssuerURN.ID.String(),
		"remote_session_issuer_id": event.RemoteSessionIssuerURN.ID.String(),
		"resource":                 event.Resource,
		"generation":               event.Generation,
		"state":                    event.State,
		"scopes":                   scopesOrEmpty(event.ScopesAfter),
	}
	if action == ActionRemoteSessionClientUpdateIdentityChainingScopes {
		payload["previous_scopes"] = scopesOrEmpty(event.ScopesBefore)
	}
	metadata, err := marshalAuditPayload(payload)
	if err != nil {
		return fmt.Errorf("marshal %s metadata: %w", action, err)
	}

	return l.log(ctx, dbtx, auditEntry{
		Params: remoteSessionClientAttachmentRow(remoteSessionClientAttachment{
			organizationID:   event.OrganizationID,
			projectID:        event.ProjectID,
			actor:            event.Actor,
			actorDisplayName: event.ActorDisplayName,
			actorSlug:        event.ActorSlug,
			action:           action,
			clientURN:        event.RemoteSessionClientURN,
			clientID:         event.ClientID,
			metadata:         metadata,
		}),
		OutboxEvent: events.RemoteSessionClientV1,
	})
}

func scopesOrEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
