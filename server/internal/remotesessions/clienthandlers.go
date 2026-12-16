package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/remote_session_clients"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/sessiondeadlines"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// guardSingleClientPerRemoteIssuer enforces, at attach time, that at most one
// active remote_session_client is bound to a given (user_session_issuer,
// remote_session_issuer) pair through the join table. It scopes the
// constraint per remote_session_issuer, so a user_session_issuer can bind
// distinct clients across distinct remote issuers. The old one_per_issuer
// index (one client per user_session_issuer regardless of remote issuer) was
// dropped by AIS-137; this guard is the sole attach-time enforcement.
//
// excludeClientID skips a row so an update of the same client passes; pass
// uuid.Nil to exclude nothing (the create paths). Must run inside the attach
// transaction.
//
// No database constraint enforces the per-pair uniqueness — remote_session_issuer_id
// lives on remote_session_clients, not on the join table, so no unique index over
// the join table can express the pair. The guard instead takes a transaction-scoped
// advisory lock on the remote issuer before reading, which serializes it against
// both a concurrent attach and migrateIssuer's client re-point. The runtime
// resolver's invariant (ResolveAccessTokens) remains the backstop that surfaces
// any drift at serve time.
//
// organizationID lets the conflict scan see organization-level clients
// (project_id NULL) already bound to the user_session_issuer, so an org-level
// and a project-scoped client cannot both bind the same remote issuer to one
// user_session_issuer.
func (s *Service) guardSingleClientPerRemoteIssuer(
	ctx context.Context,
	logger *slog.Logger,
	txRepo *repo.Queries,
	organizationID string,
	projectID, userSessionIssuerID, remoteSessionIssuerID, excludeClientID uuid.UUID,
) error {
	// Serialize against any other writer binding a client to this remote issuer,
	// including migrateIssuer's re-point, before reading the current bindings.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, remoteSessionIssuerID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client binding").LogError(ctx, logger)
	}

	// Two rows are enough to detect a conflict: at most one row can be
	// excludeClientID, so a second row guarantees another client is already
	// bound to the pair.
	bound, err := txRepo.ListRemoteSessionClientsByProjectIDForUserSessionIssuer(ctx, repo.ListRemoteSessionClientsByProjectIDForUserSessionIssuerParams{
		UserSessionIssuerID:   userSessionIssuerID,
		ProjectID:             projectID,
		OrganizationID:        organizationID,
		RemoteSessionIssuerID: uuid.NullUUID{UUID: remoteSessionIssuerID, Valid: true},
		Cursor:                uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		LimitValue:            2,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list Clients for user/remote issuer").LogError(ctx, logger)
	}
	for _, c := range bound {
		if c.RemoteSessionClient.ID != excludeClientID {
			return oops.E(oops.CodeConflict, nil, "a Client is already bound to this MCP sign-in for the same Authorization Server").LogError(ctx, logger)
		}
	}
	return nil
}

// parseUserSessionIssuerIDs parses and de-duplicates the user_session_issuer id
// strings from a create/clone form into a slice sorted by id. The sort matches
// the ORDER BY in the join-table read queries so a freshly created client's
// returned view lists its attachments in the same order a later read would.
func parseUserSessionIssuerIDs(raw []string) ([]uuid.UUID, error) {
	seen := make(map[uuid.UUID]struct{}, len(raw))
	ids := make([]uuid.UUID, 0, len(raw))
	for _, s := range raw {
		id, err := uuid.Parse(s)
		if err != nil {
			return nil, fmt.Errorf("parse user_session_issuer_id %q: %w", s, err)
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	return ids, nil
}

// lockUserSessionIssuersForClientBinding serializes every client attachment
// path against organization issuer deletion. Validate all ids before taking
// advisory locks so an untrusted id from another tenant cannot consume a lock,
// then recheck liveness under each lock before writing any binding.
func lockUserSessionIssuersForClientBinding(
	ctx context.Context,
	logger *slog.Logger,
	dbtx pgx.Tx,
	txRepo *repo.Queries,
	projectID uuid.UUID,
	organizationID string,
	userIssuerIDs []uuid.UUID,
) error {
	err := lockUserSessionIssuers(ctx, dbtx, txRepo, projectID, organizationID, userIssuerIDs)
	if errors.Is(err, pgx.ErrNoRows) {
		return oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock MCP sign-ins for client binding").LogError(ctx, logger)
	}
	return nil
}

// lockUserSessionIssuers is lockUserSessionIssuersForClientBinding without the
// oops mapping. An inbound session issuer outside the tenant, or deleted before or
// while its lock was taken, is reported as a wrapped pgx.ErrNoRows.
func lockUserSessionIssuers(
	ctx context.Context,
	dbtx pgx.Tx,
	txRepo *repo.Queries,
	projectID uuid.UUID,
	organizationID string,
	userIssuerIDs []uuid.UUID,
) error {
	params := make([]repo.GetUserSessionIssuerForProjectParams, 0, len(userIssuerIDs))
	for _, userIssuerID := range userIssuerIDs {
		param := repo.GetUserSessionIssuerForProjectParams{
			ID:             userIssuerID,
			ProjectID:      projectID,
			OrganizationID: organizationID,
		}
		if _, err := txRepo.GetUserSessionIssuerForProject(ctx, param); err != nil {
			return fmt.Errorf("get inbound session issuer: %w", err)
		}
		params = append(params, param)
	}

	userSessionRepo := usersessionsrepo.New(dbtx)
	for _, param := range params {
		if err := userSessionRepo.LockUserSessionIssuerForOwnerBinding(ctx, param.ID); err != nil {
			return fmt.Errorf("lock inbound session issuer for client binding: %w", err)
		}
		if _, err := txRepo.GetUserSessionIssuerForProject(ctx, param); err != nil {
			return fmt.Errorf("recheck inbound session issuer: %w", err)
		}
	}

	return nil
}

// GetNewClientCallbackURL returns the redirect URI a client created now in the
// caller's project registers upstream. Every project client is
// organization-owned, so it adopts its organization's resolved origin.
func (s *Service) GetNewClientCallbackURL(ctx context.Context, _ *gen.GetNewClientCallbackURLPayload) (*gen.NewClientCallbackURLResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	callbackBaseURL, err := s.newClientCallbackBaseURL(ctx, authCtx.ActiveOrganizationID, CredentialOwnerSubject)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve organization callback origin").LogError(ctx, s.logger)
	}
	return &gen.NewClientCallbackURLResult{CallbackURL: RemoteLoginCallbackURL(s.origins.ForClient(callbackBaseURL))}, nil
}

// clientView renders a client for an API response, including the redirect
// URI it registers upstream.
func (s *Service) clientView(row repo.RemoteSessionClient, userSessionIssuerIDs []uuid.UUID) (*types.RemoteSessionClient, error) {
	view, err := mv.BuildRemoteSessionClientView(row, userSessionIssuerIDs)
	if err != nil {
		return nil, fmt.Errorf("build outbound session client view: %w", err)
	}
	view.CallbackURL = s.clientCallbackURL(row)
	view.FederatedCallbackURL = s.origins.ClientFederatedCallbackURL(row)
	return view, nil
}

// clientCallbackURL is the redirect URI a client registers upstream. A self
// client never sends a browser to its issuer, so it has none.
func (s *Service) clientCallbackURL(row repo.RemoteSessionClient) *string {
	if CredentialOwner(row.CredentialOwner) == CredentialOwnerSelf {
		return nil
	}

	return new(s.origins.ClientCallbackURL(row.CallbackBaseUrl))
}

// newClientCallbackBaseURL is the callback_base_url a client created now
// records. A self client records none, because it has no callback.
func (s *Service) newClientCallbackBaseURL(ctx context.Context, organizationID string, owner CredentialOwner) (pgtype.Text, error) {
	if owner == CredentialOwnerSelf {
		return pgtype.Text{String: "", Valid: false}, nil
	}

	return s.origins.ResolveNewClientBaseURL(ctx, s.db, organizationID)
}

func (s *Service) CreateRemoteSessionClient(ctx context.Context, payload *gen.CreateRemoteSessionClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in client changes"); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	issuerID, err := uuid.Parse(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
	}

	userIssuerIDs, err := parseUserSessionIssuerIDs(payload.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user_session_issuer_ids").LogError(ctx, logger)
	}

	clientID := strings.TrimSpace(payload.ClientID)
	if clientID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_id is required").LogError(ctx, logger)
	}

	owner, err := parseCreateCredentialOwner(ctx, logger, payload.CredentialOwner)
	if err != nil {
		return nil, err
	}

	templateID, err := conv.PtrToNullUUID(payload.TemplateClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid template_client_id").LogError(ctx, logger)
	}
	if templateID.Valid && (owner == CredentialOwnerSelf || payload.JSONWebKeySetID != nil) {
		return nil, oops.E(oops.CodeBadRequest, nil, "template_client_id creates a personal sign-in client that authenticates with the template's secret; it takes no credential_owner self and no json_web_key_set_id").LogError(ctx, logger)
	}

	authMethod := selfClientCreateAuthMethod(owner, payload.TokenEndpointAuthMethod)
	hasSecret := payload.ClientSecret != nil && *payload.ClientSecret != ""

	if err := requireSelfClientCredential(clientCredentialState{
		owner:             owner,
		method:            conv.PtrValOr(authMethod, ""),
		hasSecret:         hasSecret,
		hasKeySet:         payload.JSONWebKeySetID != nil,
		legacyCallbackURL: false,
	}); err != nil {
		return nil, err
	}

	provenance, err := parseRegistrationProvenance(ctx, logger, payload.ClientIDIssuedAt, payload.ClientSecretExpiresAt)
	if err != nil {
		return nil, err
	}

	callbackBaseURL, err := s.newClientCallbackBaseURL(ctx, authCtx.ActiveOrganizationID, owner)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve organization callback origin").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	// Capture and typed synchronization share this transaction. Acquire the
	// complete writer scope before issuer/client locks or binding mutations.
	scope, err := lockBindingWriteScope(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.Nil, userIssuerIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock client binding writer scope").LogError(ctx, logger)
	}

	txRepo := repo.New(dbtx)

	issuer, err := s.validateNewClientIssuers(ctx, logger, dbtx, txRepo, *authCtx.ProjectID, authCtx.ActiveOrganizationID, issuerID, userIssuerIDs)
	if err != nil {
		return nil, err
	}

	if err := requireSelfClientIssuer(owner, issuer); err != nil {
		return nil, err
	}

	keySetID, err := s.resolveCreateKeySet(ctx, logger, txRepo, payload.JSONWebKeySetID, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}

	if err := requirePrivateKeyJWTKeySet(authMethod, keySetID); err != nil {
		return nil, err
	}

	legacyCallbackURL := false
	var secretTemplate *clientTemplate
	if templateID.Valid {
		template, err := loadClientTemplate(ctx, txRepo, *authCtx.ProjectID, authCtx.ActiveOrganizationID, templateID.UUID, issuerID, clientID)
		if err == nil {
			err = template.requireSecret(conv.PtrValOr(authMethod, ""), hasSecret)
		}
		if err != nil {
			return nil, identityOopsError(err, "read template Client").LogError(ctx, logger)
		}
		if !hasSecret {
			secretTemplate = &template
			if payload.ClientSecretExpiresAt == nil {
				provenance.clientSecretExpiresAt = template.clientSecretExpiresAt
			}
		}
		if payload.ClientIDIssuedAt == nil {
			provenance.clientIDIssuedAt = template.clientIDIssuedAt
		}
		callbackBaseURL = template.callbackBaseURL
		legacyCallbackURL = template.legacyCallbackURL
	}

	created, err := txRepo.CreateRemoteSessionClient(ctx, repo.CreateRemoteSessionClientParams{
		ForwardClientName:               false,
		ProjectID:                       conv.ToNullUUID(*authCtx.ProjectID),
		OrganizationID:                  conv.ToPGTextEmpty(authCtx.ActiveOrganizationID),
		RemoteSessionIssuerID:           issuerID,
		ClientID:                        clientID,
		ClientIDIssuedAt:                provenance.clientIDIssuedAt,
		ClientSecretExpiresAt:           provenance.clientSecretExpiresAt,
		TokenEndpointAuthMethod:         conv.PtrToPGText(authMethod),
		TokenEndpointAuthAudienceFormat: conv.PtrToPGText(payload.TokenEndpointAuthAudienceFormat),
		Scope:                           payload.Scope,
		Audience:                        conv.PtrToPGText(payload.Audience),
		LegacyCallbackUrl:               legacyCallbackURL,
		JsonWebKeySetID:                 keySetID,
		IdentityProviderConnectionID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CallbackBaseUrl:                 callbackBaseURL,
		GrantTypes:                      clientCreateGrantTypes(owner),
		CredentialOwner:                 conv.ToPGText(string(owner)),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create Client").LogError(ctx, logger)
	}

	switch {
	case hasSecret:
		created, err = s.secrets.Set(ctx, dbtx, created.ID, clientOwner(created), []byte(*payload.ClientSecret), provenance.clientSecretExpiresAt)
	case secretTemplate != nil:
		var copied bool
		var row repo.RemoteSessionClient
		row, copied, err = s.secrets.Copy(ctx, dbtx, secretTemplate.owner, secretTemplate.secret, created.ID, clientOwner(created), provenance.clientSecretExpiresAt)
		if copied {
			created = row
		}
	}
	if err != nil {
		return nil, clientSecretWriteError(ctx, logger, err)
	}

	return s.finalizeClientCreate(ctx, logger, dbtx, txRepo, *authCtx, scope, created, userIssuerIDs, templateID)
}

// CreateCimd registers a remote_session_client in Client ID Metadata Document
// (CIMD) mode. Unlike the manual create path the caller supplies no client_id
// or secret: Speakeasy generates the row id, derives the platform-canonical document
// URL from it, and writes that URL as both client_id and client_id_metadata_uri
// in a single INSERT (token_endpoint_auth_method none, no secret). The owning
// issuer must advertise client_id_metadata_document support.
func (s *Service) CreateCimd(ctx context.Context, payload *gen.CreateCimdPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in client changes"); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	issuerID, err := uuid.Parse(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
	}

	userIssuerIDs, err := parseUserSessionIssuerIDs(payload.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user_session_issuer_ids").LogError(ctx, logger)
	}

	callbackBaseURL, err := s.newClientCallbackBaseURL(ctx, authCtx.ActiveOrganizationID, CredentialOwnerSubject)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve organization callback origin").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	// Capture and typed synchronization share this transaction. Acquire the
	// complete writer scope before issuer/client locks or binding mutations.
	scope, err := lockBindingWriteScope(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, uuid.Nil, userIssuerIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock client binding writer scope").LogError(ctx, logger)
	}

	txRepo := repo.New(dbtx)

	issuer, err := s.validateNewClientIssuers(ctx, logger, dbtx, txRepo, *authCtx.ProjectID, authCtx.ActiveOrganizationID, issuerID, userIssuerIDs)
	if err != nil {
		return nil, err
	}

	// Pre-flight against the issuer's discovered capabilities so an unsupported
	// pairing fails at create time, not at the first outbound call.
	if err := preflightCIMDIssuer(issuer); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "issuer does not support client id metadata documents").LogError(ctx, logger)
	}

	// Generate the id up front so the document URL (which embeds it) can be the
	// client_id on a single INSERT. uuid.NewV7 preserves the time-ordered shape
	// the id cursor pagination relies on, matching the DB default generate_uuidv7().
	clientID, err := uuid.NewV7()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate client id").LogError(ctx, logger)
	}

	created, err := txRepo.CreateRemoteSessionClientCIMD(ctx, repo.CreateRemoteSessionClientCIMDParams{
		ForwardClientName:     false,
		ID:                    clientID,
		ProjectID:             conv.ToNullUUID(*authCtx.ProjectID),
		OrganizationID:        conv.ToPGTextEmpty(authCtx.ActiveOrganizationID),
		RemoteSessionIssuerID: issuerID,
		ClientIDMetadataUri:   ClientMetadataDocumentURL(s.origins.ForClient(callbackBaseURL), clientID),
		ClientIDIssuedAt:      conv.ToPGTimestamptz(time.Now().UTC()),
		Scope:                 payload.Scope,
		Audience:              conv.PtrToPGText(payload.Audience),
		CallbackBaseUrl:       callbackBaseURL,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create Client").LogError(ctx, logger)
	}

	return s.finalizeClientCreate(ctx, logger, dbtx, txRepo, *authCtx, scope, created, userIssuerIDs, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
}

// validateNewClientIssuers checks the remote_session_issuer is reachable from
// the caller's project and that every user_session_issuer belongs to the
// project and is not already bound to another client for the same remote
// issuer. Returns the issuer row so callers that need its capabilities (the
// CIMD pre-flight) can use it. Must run inside the create transaction.
// sanitizedCapabilityPatch maps an optional capability patch onto the update
// query's narg: nil leaves the stored value unchanged; a provided value is
// sanitized before persisting.
func (s *Service) validateNewClientIssuers(
	ctx context.Context,
	logger *slog.Logger,
	dbtx pgx.Tx,
	txRepo *repo.Queries,
	projectID uuid.UUID,
	organizationID string,
	issuerID uuid.UUID,
	userIssuerIDs []uuid.UUID,
) (repo.RemoteSessionIssuer, error) {
	// Lock user issuers first. Organization issuer deletion takes the same
	// advisory lock before scanning and detaching clients, so no create path can
	// commit a new binding after deletion's ownership decision.
	if err := lockUserSessionIssuersForClientBinding(ctx, logger, dbtx, txRepo, projectID, organizationID, userIssuerIDs); err != nil {
		return repo.RemoteSessionIssuer{}, err
	}

	// Serialize against migrateIssuer before reading the remote issuer, so the
	// deleted-IS-FALSE check below reflects committed migration state. Without
	// the lock a concurrent migration could soft-delete this issuer in the window
	// between the read and the client insert, leaving a client bound to a
	// tombstoned issuer that resolves nowhere. Under the lock the read either
	// sees the migration already committed (and 404s) or blocks it until this
	// client is inserted and the migration re-points it. The per-user-issuer
	// guard below re-acquires the same lock, which is a harmless no-op.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return repo.RemoteSessionIssuer{}, oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client binding").LogError(ctx, logger)
	}

	// The lookup accepts the project's own issuers, organization-level issuers,
	// and platform issuers from the shared catalog, so a client can't be attached
	// to another tenant's issuer. The client row created against a platform
	// issuer is still owned by this project; only the issuer is shared.
	issuer, err := txRepo.GetRemoteSessionIssuerByID(ctx, repo.GetRemoteSessionIssuerByIDParams{
		ID:                    issuerID,
		ProjectID:             conv.ToNullUUID(projectID),
		OrganizationID:        conv.ToPGTextEmpty(organizationID),
		IncludeOrganizational: true,
		IncludeGlobal:         true,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return repo.RemoteSessionIssuer{}, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return repo.RemoteSessionIssuer{}, oops.E(oops.CodeUnexpected, err, "get Authorization Server").LogError(ctx, logger)
	}

	// Reject any pairing that would put a second client on the same
	// (user_session_issuer, remote_session_issuer) pair. Every user issuer was
	// already tenancy-validated and locked above.
	for _, userIssuerID := range userIssuerIDs {
		if err := s.guardSingleClientPerRemoteIssuer(ctx, logger, txRepo, organizationID, projectID, userIssuerID, issuerID, uuid.Nil); err != nil {
			return repo.RemoteSessionIssuer{}, err
		}
	}

	return issuer, nil
}

// finalizeClientCreate captures unambiguous server placements before recording
// the audit snapshot and returning the same issuer inventory as a detail read.
// Manual and CIMD creation share this transaction flow.
func (s *Service) finalizeClientCreate(
	ctx context.Context,
	logger *slog.Logger,
	dbtx pgx.Tx,
	txRepo *repo.Queries,
	authCtx contextvalues.AuthContext,
	scope bindingWriteScope,
	created repo.RemoteSessionClient,
	userIssuerIDs []uuid.UUID,
	templateID uuid.NullUUID,
) (*types.RemoteSessionClient, error) {
	if err := scope.resync(ctx, dbtx, *authCtx.ProjectID, userIssuerIDs, created.ID); err != nil {
		return nil, bindingSyncError(ctx, logger, err)
	}
	placed, err := txRepo.GetRemoteSessionClientByID(ctx, repo.GetRemoteSessionClientByIDParams{
		ID: created.ID, ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read created Client placements").LogError(ctx, logger)
	}
	snapshot, err := mv.BuildRemoteSessionClientView(created, placed.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	if templateID.Valid {
		err = s.auditLogger.LogRemoteSessionClientDuplicate(ctx, dbtx, audit.LogRemoteSessionClientDuplicateEvent{
			OrganizationID:               authCtx.ActiveOrganizationID,
			ProjectID:                    *authCtx.ProjectID,
			Actor:                        urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:             authCtx.Email,
			ActorSlug:                    nil,
			RemoteSessionClientURN:       urn.NewRemoteSessionClient(created.ID),
			ClientID:                     created.ClientID,
			SourceRemoteSessionClientURN: urn.NewRemoteSessionClient(templateID.UUID),
			Registration:                 audit.RemoteSessionClientDuplicateRegistrationCopied,
			SnapshotAfter:                snapshot,
		})
	} else {
		err = s.auditLogger.LogRemoteSessionClientCreate(ctx, dbtx, audit.LogRemoteSessionClientCreateEvent{
			OrganizationID:         authCtx.ActiveOrganizationID,
			ProjectID:              *authCtx.ProjectID,
			Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			ActorDisplayName:       authCtx.Email,
			ActorSlug:              nil,
			RemoteSessionClientURN: urn.NewRemoteSessionClient(created.ID),
			ClientID:               created.ClientID,
			SnapshotAfter:          snapshot,
		})
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log Client creation").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	view, err := s.clientView(created, placed.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	return view, nil
}

func (s *Service) UpdateRemoteSessionClient(ctx context.Context, payload *gen.UpdateRemoteSessionClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	if !isSupportLegacyCallbackMigration(ctx, payload) {
		if err := authz.RefuseImpersonatedSession(ctx, "remote sign-in client changes"); err != nil {
			return nil, err
		}
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if payload.LegacyCallbackURL != nil && !authCtx.IsAdmin {
		return nil, oops.E(oops.CodeForbidden, nil, "changing a client's legacy callback mode requires a platform admin").LogError(ctx, logger)
	}

	if err := validateClientSessionLimits(ctx, logger, payload.SessionInactivityTimeoutSeconds, payload.SessionMaximumDurationSeconds); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Locked before the read: this handler evaluates the private_key_jwt rule
	// against the client's json_web_key_set_id, which detachKeySet writes.
	if err := lockProjectClientForAuthMethodWrite(ctx, logger, txRepo, clientID, *authCtx.ProjectID); err != nil {
		return nil, err
	}

	// Project-only lookup: an organization-level client is not mutable from the
	// project surface, so passing an empty organization_id keeps org-level rows
	// invisible here and an update against one resolves to a clean not-found.
	// Org-level clients are edited through the org-admin update endpoint instead.
	existing, err := txRepo.GetRemoteSessionClientByID(ctx, repo.GetRemoteSessionClientByIDParams{
		ID:        clientID,
		ProjectID: *authCtx.ProjectID,
		// Empty on purpose, so neither the organization-level client arm nor
		// the organization-tier issuer arm can match: this endpoint edits the
		// project's own clients, and org-level ones go through the org-admin
		// update endpoint instead.
		OrganizationID: "",
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get Client").LogError(ctx, logger)
	}

	// Other fields keep project:write; a change to how long sessions last
	// needs org:admin. Resending the stored value is not a change.
	if clientSessionLimitsChange(existing.RemoteSessionClient, payload.SessionInactivityTimeoutSeconds, payload.SessionMaximumDurationSeconds) {
		if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
			return nil, err
		}
	}

	// An update never changes issuer attachments; the same set frames both
	// the before and after views.
	beforeView, err := mv.BuildRemoteSessionClientView(existing.RemoteSessionClient, existing.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	if err := requirePrivateKeyJWTKeySet(payload.TokenEndpointAuthMethod, existing.RemoteSessionClient.JsonWebKeySetID); err != nil {
		return nil, err
	}

	newSecret := payload.ClientSecret != nil && *payload.ClientSecret != ""

	if err := requireSelfClientCredential(updatedClientCredentialState(existing.RemoteSessionClient, payload.TokenEndpointAuthMethod, newSecret, payload.LegacyCallbackURL)); err != nil {
		return nil, err
	}

	if err := requireForwardClientNameOwner(CredentialOwner(existing.RemoteSessionClient.CredentialOwner), payload.ForwardClientName); err != nil {
		return nil, err
	}

	newClientID, err := correctedClientID(existing.RemoteSessionClient, payload.ClientID)
	if err != nil {
		return nil, err
	}

	if err := guardEMABindingsForClient(ctx, txRepo, authCtx.ActiveOrganizationID, *authCtx.ProjectID, clientID); err != nil {
		return nil, err
	}

	var expiredSessions []RevokedCredentials
	limitsChange := clientSessionLimitsChange(existing.RemoteSessionClient, payload.SessionInactivityTimeoutSeconds, payload.SessionMaximumDurationSeconds)

	updated, err := txRepo.UpdateRemoteSessionClient(ctx, repo.UpdateRemoteSessionClientParams{
		ClientID:                        newClientID,
		DisplayName:                     updatedDisplayName(payload.DisplayName),
		TokenEndpointAuthMethod:         conv.PtrToPGText(payload.TokenEndpointAuthMethod),
		TokenEndpointAuthAudienceFormat: conv.PtrToPGText(payload.TokenEndpointAuthAudienceFormat),
		Scope:                           payload.Scope,
		Audience:                        conv.PtrToPGText(payload.Audience),
		LegacyCallbackUrl:               conv.PtrToPGBool(payload.LegacyCallbackURL),
		ForwardClientName:               conv.PtrToPGBool(payload.ForwardClientName),
		SessionInactivityTimeoutSeconds: sessionlimits.UpdateParam(payload.SessionInactivityTimeoutSeconds),
		SessionMaximumDurationSeconds:   sessionlimits.UpdateParam(payload.SessionMaximumDurationSeconds),
		ID:                              clientID,
		ProjectID:                       conv.ToNullUUID(*authCtx.ProjectID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update Client").LogError(ctx, logger)
	}

	// A replaced secret takes no expiry: the update carries none, and keeping
	// the old secret's deadline would flag the new secret as expired.
	if newSecret {
		updated, err = s.secrets.Set(ctx, dbtx, updated.ID, clientOwner(updated), []byte(*payload.ClientSecret), pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false})
		if err != nil {
			return nil, clientSecretWriteError(ctx, logger, err)
		}
	}

	// Sessions obtained through the old client_id hold tokens the issuer bound
	// to it, so they cannot be refreshed under the corrected one.
	var revokedSessions []repo.SoftDeleteRemoteSessionsByClientIDRow
	if newClientID.Valid {
		revokedSessions, err = txRepo.SoftDeleteRemoteSessionsByClientID(ctx, repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: EndedReasonRegistrationChanged.stored(), RemoteSessionClientID: updated.ID})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "revoke Authorization Server sessions of the corrected client").LogError(ctx, logger)
		}
	}

	afterView, err := mv.BuildRemoteSessionClientView(updated, existing.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientUpdate(ctx, dbtx, audit.LogRemoteSessionClientUpdateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(updated.ID),
		ClientID:               updated.ClientID,
		SnapshotBefore:         beforeView,
		SnapshotAfter:          afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log Client update").LogError(ctx, logger)
	}

	// Last before the commit, holding only the client row until now: lock the
	// client's grants, retire those the old limits expired, and store the new
	// deadlines. Nothing after this calls out of the database, so the grants
	// stay locked only for the commit.
	if limitsChange {
		expiredSessions, err = s.applyClientLimitChange(ctx, dbtx, existing.RemoteSessionClient, authCtx, *authCtx.ProjectID)
		if err != nil {
			return nil, clientLimitChangeError(ctx, logger, err)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Best effort and post-commit, as on delete.
	s.revoker.RevokeAllIssuedToDetached(ctx, append(expiredSessions, revokedCredentials(revokedSessions)...), issuingClientAuth(existing.RemoteSessionClient))

	// Set after the audit snapshot so it matches the snapshot before.
	afterView.CallbackURL = s.clientCallbackURL(updated)
	afterView.FederatedCallbackURL = s.origins.ClientFederatedCallbackURL(updated)
	return afterView, nil
}

// validateClientSessionLimits refuses a session limit the client cannot store.
func validateClientSessionLimits(ctx context.Context, logger *slog.Logger, inactivitySeconds, maximumSeconds *int) error {
	if err := sessionlimits.Validate("session_inactivity_timeout_seconds", inactivitySeconds); err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid session_inactivity_timeout_seconds: %v", err).LogWarn(ctx, logger)
	}
	if err := sessionlimits.Validate("session_maximum_duration_seconds", maximumSeconds); err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid session_maximum_duration_seconds: %v", err).LogWarn(ctx, logger)
	}
	return nil
}

// clientLimitChangeError reports a failure to apply a limit change. Busy
// grants are a conflict the administrator can retry: the transaction rolls
// back, so the client keeps its old limits and nothing is applied.
func clientLimitChangeError(ctx context.Context, logger *slog.Logger, err error) error {
	if errors.Is(err, sessiondeadlines.ErrGrantsBusy) {
		return oops.E(oops.CodeConflict, err, "Some connections are busy. Try again in a moment.").LogWarn(ctx, logger)
	}
	return oops.E(oops.CodeUnexpected, err, "apply the new session limits to remote sessions").LogError(ctx, logger)
}

// inFlightUseMargin is how long after a use its stamp can still be on its
// way to the database. A limit change cannot tell whether a grant whose old
// inactivity deadline passed within this margin before it took the grants was
// used just before that deadline.
const inFlightUseMargin = 10 * time.Second

// clientLimitChange is a change to a client's session limits, applied after
// the client row is updated and before the commit.
type clientLimitChange struct {
	clientID uuid.UUID
	// old are the limits in force before the change.
	old sessiondeadlines.Limits
	// projectID and authCtx attribute the revocations in the audit log.
	projectID uuid.UUID
	authCtx   *contextvalues.AuthContext
}

// enforced are the deadlines the egress checks hold a grant to until the
// change commits: the ones stored on it, as the old limits set them.
func (c clientLimitChange) enforced(g sessiondeadlines.Grant) sessiondeadlines.Deadlines {
	return sessiondeadlines.Stored(g)
}

// grantRetirement is a grant a limit change retires and the deadline that
// ended it.
type grantRetirement struct {
	id      uuid.UUID
	endedAt pgtype.Timestamptz
}

// applyClientLimitChange runs last in a client update, after the client row
// is updated and everything that may leave the database is done, so the
// grants are locked only until the commit. It takes all of the client's live
// grants at once, retires the ones the old limits had already ended, and
// stores the deadlines the new limits set on the rest.
//
// The rule: raising or removing a limit does not revive a connection it had
// already ended before the change began. A grant whose old deadline had
// passed when the change took the grants (lockedAt) is retired. A grant
// still live then is judged by the new limits from the commit on, so one
// whose old deadline falls during the change's own lock-and-commit window
// continues under the limits the administrator just set.
//
// Use stamps never wait for the client row and never defer, so every use
// recorded before lockedAt is visible here. One exception keeps a used grant
// from being retired: a use just before the old inactivity deadline may still
// be on its way when the grants are locked. A grant whose old inactivity
// deadline passed within inFlightUseMargin before lockedAt is therefore not
// decided; the change fails with sessiondeadlines.ErrGrantsBusy and nothing is
// applied, and a retry after the margin retires it if it really went unused.
// No use extends the maximum, so a grant past its old maximum at lockedAt is
// always retired. Retired credentials are returned for upstream revocation
// after the commit.
func (s *Service) applyClientLimitChange(ctx context.Context, dbtx pgx.Tx, existing repo.RemoteSessionClient, authCtx *contextvalues.AuthContext, projectID uuid.UUID) ([]RevokedCredentials, error) {
	change := clientLimitChange{
		clientID:  existing.ID,
		old:       sessiondeadlines.Limits{InactivitySeconds: existing.SessionInactivityTimeoutSeconds, MaximumSeconds: existing.SessionMaximumDurationSeconds},
		projectID: projectID,
		authCtx:   authCtx,
	}
	q := repo.New(dbtx)
	grants, err := sessiondeadlines.Lock(ctx, dbtx, existing.ID, sessiondeadlines.LockOptions{Budget: s.limitLockBudget, OnBusy: s.limitLockOnBusy})
	if err != nil {
		return nil, fmt.Errorf("apply limit change: %w", err)
	}
	lockedAt, err := q.RemoteSessionDeadlineClock(ctx)
	if err != nil {
		return nil, fmt.Errorf("read database clock: %w", err)
	}
	settled := lockedAt.Time.Add(-inFlightUseMargin)

	var retire []grantRetirement
	live := make([]sessiondeadlines.Grant, 0, len(grants))
	for _, g := range grants {
		enforced := change.enforced(g)
		switch {
		case enforced.Expires.Valid && !enforced.Expires.Time.After(lockedAt.Time):
			retire = append(retire, grantRetirement{id: g.ID, endedAt: enforced.Earliest()})
		case enforced.IdleExpires.Valid && !enforced.IdleExpires.Time.After(settled):
			retire = append(retire, grantRetirement{id: g.ID, endedAt: enforced.IdleExpires})
		case enforced.IdleExpires.Valid && !enforced.IdleExpires.Time.After(lockedAt.Time):
			return nil, fmt.Errorf("grant %s reached its inactivity deadline too recently to tell whether it was used: %w", g.ID, sessiondeadlines.ErrGrantsBusy)
		default:
			live = append(live, g)
		}
	}

	limits, err := sessiondeadlines.ClientLimits(ctx, dbtx, change.clientID)
	if err != nil {
		return nil, fmt.Errorf("apply limit change: %w", err)
	}
	if _, err := sessiondeadlines.Store(ctx, dbtx, change.clientID, limits, live); err != nil {
		return nil, fmt.Errorf("apply limit change: %w", err)
	}
	creds, err := s.retireGrants(ctx, dbtx, change, retire)
	if err != nil {
		return nil, err
	}
	if s.afterLimitStore != nil {
		s.afterLimitStore(ctx)
	}
	return creds, nil
}

// retireGrants tombstones the listed grants, audits each as a revocation,
// and returns their credentials.
func (s *Service) retireGrants(ctx context.Context, dbtx repo.DBTX, change clientLimitChange, retire []grantRetirement) ([]RevokedCredentials, error) {
	if len(retire) == 0 {
		return nil, nil
	}
	ids := make([]uuid.UUID, 0, len(retire))
	endedAts := make([]pgtype.Timestamptz, 0, len(retire))
	for _, r := range retire {
		ids = append(ids, r.id)
		endedAts = append(endedAts, r.endedAt)
	}
	rows, err := repo.New(dbtx).RetireRemoteSessionsByID(ctx, repo.RetireRemoteSessionsByIDParams{
		EndedReason:           EndedReasonSessionLimitReached.stored(),
		RemoteSessionClientID: change.clientID,
		Ids:                   ids,
		EndedAts:              endedAts,
	})
	if err != nil {
		return nil, fmt.Errorf("retire expired remote sessions: %w", err)
	}
	creds := make([]RevokedCredentials, 0, len(rows))
	for _, row := range rows {
		if err := s.auditLogger.LogRemoteSessionDelete(ctx, dbtx, audit.LogRemoteSessionDeleteEvent{
			OrganizationID:   change.authCtx.ActiveOrganizationID,
			ProjectID:        change.projectID,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, change.authCtx.UserID),
			ActorDisplayName: change.authCtx.Email,
			ActorSlug:        nil,
			RemoteSessionURN: urn.NewRemoteSession(row.ID),
			SubjectURN:       row.SubjectUrn,
		}); err != nil {
			return nil, fmt.Errorf("log remote session revoke: %w", err)
		}
		creds = append(creds, RevokedCredentials{
			RemoteSessionID:       row.ID,
			RemoteSessionClientID: row.RemoteSessionClientID,
			OrganizationID:        row.OrganizationID,
			AccessToken:           upstreamtokens.Stored(row.AccessTokenEncrypted, row.AccessTokenOrgEncrypted),
			RefreshToken:          upstreamtokens.Stored(row.RefreshTokenEncrypted, row.RefreshTokenOrgEncrypted),
		})
	}
	return creds, nil
}

// clientSessionLimitsChange reports whether an update changes a client's
// session inactivity timeout or maximum duration.
func clientSessionLimitsChange(existing repo.RemoteSessionClient, inactivitySeconds, maximumSeconds *int) bool {
	return sessionlimits.Changes(existing.SessionInactivityTimeoutSeconds, inactivitySeconds) ||
		sessionlimits.Changes(existing.SessionMaximumDurationSeconds, maximumSeconds)
}

func (s *Service) ListRemoteSessionClients(ctx context.Context, payload *gen.ListRemoteSessionClientsPayload) (*gen.ListRemoteSessionClientsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	issuerFilter, err := conv.PtrToNullUUID(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
	}

	userIssuerFilter, err := conv.PtrToNullUUID(payload.UserSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid user_session_issuer_id").LogError(ctx, logger)
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}

	rows, err := s.listRemoteSessionClientsByProjectID(ctx, *authCtx.ProjectID, authCtx.ActiveOrganizationID, issuerFilter, userIssuerFilter, cursor, limit)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list Clients").LogError(ctx, logger)
	}

	items := make([]*types.RemoteSessionClient, 0, len(rows))
	for _, row := range rows {
		item, err := s.clientView(row.Client, row.UserSessionIssuerIDs)
		if err != nil {
			return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
		}
		items = append(items, item)
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].Client.ID.String()
		nextCursor = &c
	}

	return &gen.ListRemoteSessionClientsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) GetRemoteSessionClient(ctx context.Context, payload *gen.GetRemoteSessionClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	client, err := repo.New(s.db).GetRemoteSessionClientByID(ctx, repo.GetRemoteSessionClientByIDParams{
		ID:             clientID,
		ProjectID:      *authCtx.ProjectID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get Client").LogError(ctx, logger)
	}

	view, err := s.clientView(client.RemoteSessionClient, client.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	return view, nil
}

// DeleteRemoteSessionClient soft-deletes a client and cascades the soft-delete
// to the outbound token rows pointing at it in the same transaction. The FK
// has ON DELETE CASCADE, but since we soft-delete the parent, dependent rows
// would otherwise stay reachable; force them out of any active set here.
func (s *Service) DeleteRemoteSessionClient(ctx context.Context, payload *gen.DeleteRemoteSessionClientPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Check project ownership before discovering or locking a registration's
	// potentially organization-wide writer scope.
	if _, err := txRepo.GetProjectOwnedRegistrationForDelete(ctx, repo.GetProjectOwnedRegistrationForDeleteParams{ID: clientID, ProjectID: *authCtx.ProjectID, OrganizationID: authCtx.ActiveOrganizationID}); errors.Is(err, pgx.ErrNoRows) {
		return nil
	} else if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check registration ownership").LogError(ctx, logger)
	}

	// Lock the projects and registration gates of actual association/offer
	// writers, before locking the registration and checking for scope growth.
	associationScope, err := upstreamclients.LockClientAssociationScope(ctx, dbtx, authCtx.ActiveOrganizationID, clientID, []uuid.UUID{*authCtx.ProjectID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock client deletion writer scope").LogError(ctx, logger)
	}

	// A missing project-owned row is a no-op, including org-level and foreign
	// clients. Do not inspect bindings or lock those other clients.
	if _, err := txRepo.LockRemoteSessionClientForAuthMethodWrite(ctx, repo.LockRemoteSessionClientForAuthMethodWriteParams{
		ID:        clientID,
		ProjectID: conv.ToNullUUID(*authCtx.ProjectID),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "lock project Client").LogError(ctx, logger)
	}

	stamps, err := ReadClientBindingServers(ctx, dbtx, authCtx.ActiveOrganizationID, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "read registration server scope").LogError(ctx, logger)
	}
	if err := guardEMABindingsForClient(ctx, txRepo, authCtx.ActiveOrganizationID, *authCtx.ProjectID, clientID); err != nil {
		return err
	}

	deleted, err := txRepo.DeleteRemoteSessionClient(ctx, repo.DeleteRemoteSessionClientParams{
		ID:        clientID,
		ProjectID: conv.ToNullUUID(*authCtx.ProjectID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "delete Client").LogError(ctx, logger)
	}

	if err := txRepo.RetirePrincipalAttachmentsForDeletedRegistration(ctx, repo.RetirePrincipalAttachmentsForDeletedRegistrationParams{ID: deleted.ID, OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID), ProjectID: conv.ToNullUUID(*authCtx.ProjectID)}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "retire principal attachments for deleted client").LogError(ctx, logger)
	}

	cascaded, err := txRepo.SoftDeleteRemoteSessionsByClientID(ctx, repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: EndedReasonRegistrationDeleted.stored(), RemoteSessionClientID: deleted.ID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "soft-delete dependent Authorization Server sessions").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientDelete(ctx, dbtx, audit.LogRemoteSessionClientDeleteEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(deleted.ID),
		ClientID:               deleted.ClientID,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log Client deletion").LogError(ctx, logger)
	}

	// The deleted client's associations and the typed links derived from them
	// go with it, in every project that used it.
	// Prune rechecks the same association/offer discovery under the client
	// lock, before deriving stamps in any of those projects.
	if err := associationScope.PruneInLockedTransaction(ctx, dbtx); err != nil {
		return bindingSyncError(ctx, logger, err)
	}
	if err := txRepo.RetireOffersForDeletedRegistration(ctx, repo.RetireOffersForDeletedRegistrationParams{ID: deleted.ID, OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID), ProjectID: conv.ToNullUUID(*authCtx.ProjectID)}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "retire typed offers for deleted client").LogError(ctx, logger)
	}
	if err := stamps.Derive(ctx, dbtx); err != nil {
		return bindingSyncError(ctx, logger, err)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Deleting the client cascaded a soft-delete to its sessions, so their
	// outbound tokens are revoked on the same best-effort terms as an explicit
	// revoke: post-commit, bounded, never surfaced to the caller.
	s.revoker.RevokeAllDetached(ctx, revokedCredentials(cascaded))

	return nil
}

// registrationProvenance is what a create form says about the credentials'
// lifecycle: the issuance and expiry stamps the issuer reported at dynamic
// registration. Absent stamps fall back to the time of the call and to no
// expiry, matching credentials pasted in out-of-band.
type registrationProvenance struct {
	clientIDIssuedAt      pgtype.Timestamptz
	clientSecretExpiresAt pgtype.Timestamptz
}

// parseRegistrationProvenance validates the optional lifecycle stamps of a
// create form, which must be RFC 3339.
func parseRegistrationProvenance(ctx context.Context, logger *slog.Logger, clientIDIssuedAt, clientSecretExpiresAt *string) (registrationProvenance, error) {
	out := registrationProvenance{
		clientIDIssuedAt:      conv.ToPGTimestamptz(time.Now().UTC()),
		clientSecretExpiresAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
	}
	if clientIDIssuedAt != nil {
		issuedAt, err := time.Parse(time.RFC3339, *clientIDIssuedAt)
		if err != nil {
			return out, oops.E(oops.CodeBadRequest, err, "client_id_issued_at must be an RFC 3339 timestamp").LogError(ctx, logger)
		}
		out.clientIDIssuedAt = conv.ToPGTimestamptz(issuedAt.UTC())
	}
	if clientSecretExpiresAt != nil {
		expiresAt, err := time.Parse(time.RFC3339, *clientSecretExpiresAt)
		if err != nil {
			return out, oops.E(oops.CodeBadRequest, err, "client_secret_expires_at must be an RFC 3339 timestamp").LogError(ctx, logger)
		}
		out.clientSecretExpiresAt = conv.ToPGTimestamptz(expiresAt.UTC())
	}
	return out, nil
}
