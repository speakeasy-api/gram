package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	orgclientsgen "github.com/speakeasy-api/gram/server/gen/organization_remote_session_clients"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/idpmanagedresources"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	upstreamclientsrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/repo"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/sessionlimits"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ListClients lists the clients registered with an issuer in the caller's
// organization, each with its MCP server attachment count.
func (s *Service) ListClients(ctx context.Context, payload *orgclientsgen.ListClientsPayload) (*orgclientsgen.ListOrganizationRemoteSessionClientsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	issuerID, err := uuid.Parse(payload.IssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid issuer id").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	limit := pageLimit(payload.Limit)
	cursor, err := parseCursor(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}

	rows, err := repo.New(s.db).ListOrganizationRemoteSessionClientsByIssuerID(ctx, repo.ListOrganizationRemoteSessionClientsByIssuerIDParams{
		RemoteSessionIssuerID: issuerID,
		OrganizationID:        authCtx.ActiveOrganizationID,
		Cursor:                cursor,
		LimitValue:            limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list organization admin Clients").LogError(ctx, logger)
	}

	items := make([]*orgclientsgen.OrganizationRemoteSessionClient, 0, len(rows))
	for _, row := range rows {
		clientView, err := s.clientView(row.RemoteSessionClient, row.UserSessionIssuerIds)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "build Client view").LogError(ctx, logger)
		}
		items = append(items, &orgclientsgen.OrganizationRemoteSessionClient{
			Client:             clientView,
			McpServerCount:     int(row.McpServerCount),
			ActiveSessionCount: int(row.ActiveSessionCount),
		})
	}

	var nextCursor *string
	if len(rows) >= int(limit) {
		c := rows[len(rows)-1].RemoteSessionClient.ID.String()
		nextCursor = &c
	}

	return &orgclientsgen.ListOrganizationRemoteSessionClientsResult{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// GetClient resolves a client in the caller's organization by id.
func (s *Service) GetClient(ctx context.Context, payload *orgclientsgen.GetClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	client, err := repo.New(s.db).GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}

	view, err := s.clientView(client.RemoteSessionClient, client.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build Client view").LogError(ctx, logger)
	}
	return view, nil
}

// GetClientDeletePreflight returns the authoritative impact of deleting a
// client: session count and the names of MCP servers it is attached to.
func (s *Service) GetClientDeletePreflight(ctx context.Context, payload *orgclientsgen.GetClientDeletePreflightPayload) (*orgclientsgen.OrganizationClientDeletePreflight, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	r := repo.New(s.db)

	if _, err := r.GetOrganizationRemoteSessionRegistration(ctx, repo.GetOrganizationRemoteSessionRegistrationParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}

	sessionCount, err := r.CountActiveRemoteSessionsByClientID(ctx, clientID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count Authorization Server sessions").LogError(ctx, logger)
	}

	mcpRows, err := r.ListOrganizationMcpServersUsingRegistration(ctx, repo.ListOrganizationMcpServersUsingRegistrationParams{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ClientID:            conv.ToNullUUID(clientID),
		IssuerID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		IncludeDeleteImpact: true,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers for client").LogError(ctx, logger)
	}

	names := make([]string, 0, len(mcpRows))
	for _, row := range mcpRows {
		names = append(names, orgDisplayName(conv.FromPGText[string](row.Name), conv.Default(row.Url, row.Slug.String)))
	}
	trustedRows, err := r.ListOrganizationTrustedUserSessionIssuersByRemoteSessionClientID(ctx, repo.ListOrganizationTrustedUserSessionIssuersByRemoteSessionClientIDParams{
		RemoteSessionClientID: clientID,
		OrganizationID:        authCtx.ActiveOrganizationID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list identity-provider login references for client").LogError(ctx, logger)
	}
	trustedIssuers := make([]*orgclientsgen.TrustedClientUserSessionIssuerReference, 0, len(trustedRows))
	for _, row := range trustedRows {
		trustedIssuers = append(trustedIssuers, &orgclientsgen.TrustedClientUserSessionIssuerReference{
			ID:   row.ID.String(),
			Slug: row.Slug,
		})
	}
	trustedReferenceCount, err := r.CountTrustedUserSessionIssuersByRemoteSessionClientID(ctx, clientID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count identity-provider login references for client").LogError(ctx, logger)
	}
	canDelete := trustedReferenceCount == 0
	var blockingReason *string
	if !canDelete {
		reason := "identity_provider_login"
		blockingReason = &reason
	}

	emaCount, err := r.CountActiveEMABindingsForClient(ctx, repo.CountActiveEMABindingsForClientParams{ClientID: conv.ToNullUUID(clientID), OrganizationID: authCtx.ActiveOrganizationID, ProjectID: uuid.Nil})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count identity-chaining bindings")
	}

	if canDelete && emaCount > 0 {
		canDelete = false
		reason := "identity_chaining"
		blockingReason = &reason
	}

	return &orgclientsgen.OrganizationClientDeletePreflight{
		SessionCount:              int(sessionCount),
		McpServerNames:            names,
		TrustedUserSessionIssuers: trustedIssuers,
		CanDelete:                 canDelete,
		BlockingReason:            blockingReason,
		EmaBindingCount:           emaCount,
	}, nil
}

// ListClientMcpServers lists the MCP servers that offer a client in the
// caller's organization.
func (s *Service) ListClientMcpServers(ctx context.Context, payload *orgclientsgen.ListClientMcpServersPayload) (*orgclientsgen.ListOrganizationMcpServersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ClientID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	r := repo.New(s.db)

	// Establish org ownership of the client before resolving its MCP servers.
	if _, err := r.GetOrganizationRemoteSessionRegistration(ctx, repo.GetOrganizationRemoteSessionRegistrationParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}

	rows, err := r.ListOrganizationMcpServersUsingRegistration(ctx, repo.ListOrganizationMcpServersUsingRegistrationParams{
		OrganizationID:      authCtx.ActiveOrganizationID,
		ClientID:            conv.ToNullUUID(clientID),
		IssuerID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		IncludeDeleteImpact: false,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers for client").LogError(ctx, logger)
	}

	items := make([]*orgclientsgen.OrganizationMcpServer, 0, len(rows))
	for _, row := range rows {
		items = append(items, &orgclientsgen.OrganizationMcpServer{
			ID:          row.ID.String(),
			ProjectID:   row.ProjectID.String(),
			ProjectSlug: conv.PtrEmpty(row.ProjectSlug),
			Name:        conv.FromPGText[string](row.Name),
			Slug:        conv.FromPGText[string](row.Slug),
			URL:         conv.PtrEmpty(row.Url),
		})
	}

	return &orgclientsgen.ListOrganizationMcpServersResult{Items: items}, nil
}

// CreateClient registers a standalone remote_session_client under an existing
// issuer in the caller's organization, with no user_session_issuer attachments.
// The client inherits a project-specific issuer's project; under an
// organization-level issuer it is created organization-level (NULL project_id,
// attachable by every project in the org) unless the caller names a project to
// downscope it to. Gated on org:admin like the other org-admin client writes.
// Standalone clients are intentionally not deduplicated by client_id, matching
// the project-scoped create path.
func (s *Service) CreateClient(ctx context.Context, payload *orgclientsgen.CreateClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	issuerID, err := uuid.Parse(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
	}

	clientID := strings.TrimSpace(payload.ClientID)
	if clientID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_id is required").LogError(ctx, logger)
	}

	owner, err := parseCreateCredentialOwner(ctx, logger, payload.CredentialOwner)
	if err != nil {
		return nil, err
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

	callbackBaseURL, err := s.newClientCallbackBaseURL(ctx, authCtx.ActiveOrganizationID, owner)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve organization callback origin").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Serialize against migrateIssuer and against DeleteGlobalIssuer before
	// reading the issuer. Without it a concurrent migration could soft-delete
	// this issuer between the read and the insert, leaving a client bound to a
	// tombstoned issuer, and a concurrent global-issuer delete could count zero
	// clients and delete the issuer out from under this insert. The project-level
	// create paths have always taken this lock; these org-admin paths did not,
	// which was a pre-existing gap against migrateIssuer independent of platform
	// issuers. See the full rationale in validateNewClientIssuers.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client binding").LogError(ctx, logger)
	}

	// Reject an issuer that isn't in the caller's organization so a client can't
	// be registered against another tenant's issuer. Platform issuers resolve
	// too: the client row is owned by this organization, only the issuer is
	// shared.
	issuer, err := txRepo.GetOrganizationRemoteSessionIssuerByID(ctx, repo.GetOrganizationRemoteSessionIssuerByIDParams{
		ID:             issuerID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
		IncludeGlobal:  true,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Authorization Server").LogError(ctx, logger)
	}

	clientProjectID, err := s.resolveOrganizationClientProject(ctx, dbtx, logger, issuer, payload.ProjectID, authCtx.ActiveOrganizationID)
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

	provenance, err := parseRegistrationProvenance(ctx, logger, payload.ClientIDIssuedAt, payload.ClientSecretExpiresAt)
	if err != nil {
		return nil, err
	}

	created, err := txRepo.CreateRemoteSessionClient(ctx, repo.CreateRemoteSessionClientParams{
		ForwardClientName:               false,
		ProjectID:                       clientProjectID,
		OrganizationID:                  conv.ToPGTextEmpty(authCtx.ActiveOrganizationID),
		RemoteSessionIssuerID:           issuerID,
		ClientID:                        clientID,
		ClientIDIssuedAt:                provenance.clientIDIssuedAt,
		ClientSecretExpiresAt:           provenance.clientSecretExpiresAt,
		TokenEndpointAuthMethod:         conv.PtrToPGText(authMethod),
		TokenEndpointAuthAudienceFormat: conv.PtrToPGText(payload.TokenEndpointAuthAudienceFormat),
		Scope:                           payload.Scope,
		Audience:                        conv.PtrToPGText(payload.Audience),
		LegacyCallbackUrl:               false,
		JsonWebKeySetID:                 keySetID,
		IdentityProviderConnectionID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		CallbackBaseUrl:                 callbackBaseURL,
		GrantTypes:                      clientCreateGrantTypes(owner),
		CredentialOwner:                 conv.ToPGText(string(owner)),
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create organization admin Client").LogError(ctx, logger)
	}

	// An absent secret leaves the client without one.
	if hasSecret {
		created, err = s.secrets.Set(ctx, dbtx, created.ID, clientOwner(created), []byte(*payload.ClientSecret), provenance.clientSecretExpiresAt)
		if err != nil {
			return nil, clientSecretWriteError(ctx, logger, err)
		}
	}

	// Standalone client: no user_session_issuer attachments.
	snapshot, err := mv.BuildRemoteSessionClientView(created, nil)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientCreate(ctx, dbtx, audit.LogRemoteSessionClientCreateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              orgProjectID(created.ProjectID),
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(created.ID),
		ClientID:               created.ClientID,
		SnapshotAfter:          snapshot,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization admin Client creation").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Standalone client: no user_session_issuer attachments.
	view, err := s.clientView(created, nil)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	return view, nil
}

// resolveOrganizationClientProject determines the owning project for an
// org-admin-created standalone remote_session_client, mirroring how createIssuer
// scopes an issuer: a supplied project_id (validated to belong to the org)
// scopes the client to that project, an omitted project_id inherits a
// project-specific issuer's own project, and an omitted project_id under an
// organization-level issuer yields an invalid NullUUID that persists as a NULL
// project_id — an organization-level client every project in the org can attach.
// For a project-specific issuer a supplied project_id must match the issuer's
// own project so the client stays reachable from it. An organization-level
// client therefore arises from an issuer that carries no project of its own:
// an organization-level issuer, or a platform issuer from the shared catalog
// (whose project_id is likewise NULL). Must run inside the create transaction.
// Shared by CreateClient and CreateCimdClient.
func (s *Service) resolveOrganizationClientProject(ctx context.Context, dbtx pgx.Tx, logger *slog.Logger, issuer repo.RemoteSessionIssuer, payloadProjectID *string, organizationID string) (uuid.NullUUID, error) {
	clientProjectID := issuer.ProjectID
	if payloadProjectID != nil && strings.TrimSpace(*payloadProjectID) != "" {
		pid, err := uuid.Parse(*payloadProjectID)
		if err != nil {
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeBadRequest, err, "invalid project id").LogError(ctx, logger)
		}
		if issuer.ProjectID.Valid && issuer.ProjectID.UUID != pid {
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeBadRequest, nil, "project_id must match the issuer's project for a project-specific issuer").LogError(ctx, logger)
		}
		if _, err := projectsrepo.New(dbtx).GetProjectByIDAndOrganizationID(ctx, projectsrepo.GetProjectByIDAndOrganizationIDParams{
			ID:             pid,
			OrganizationID: organizationID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeBadRequest, err, "project not found in organization").LogError(ctx, logger)
			}
			return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeUnexpected, err, "validate project").LogError(ctx, logger)
		}
		clientProjectID = conv.ToNullUUID(pid)
	}
	return clientProjectID, nil
}

// CreateCimdClient registers a standalone remote_session_client in Client ID
// Metadata Document (CIMD) mode under an issuer in the caller's organization.
// Like CreateClient the project is resolved from the issuer or the
// caller-supplied project_id (and may be organization-level under an
// organization-level issuer), but the caller supplies no
// credentials: Speakeasy generates the client_id and serves the metadata document,
// and the issuer must advertise CIMD support.
func (s *Service) CreateCimdClient(ctx context.Context, payload *orgclientsgen.CreateCimdClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	issuerID, err := uuid.Parse(payload.RemoteSessionIssuerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_issuer_id").LogError(ctx, logger)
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

	txRepo := repo.New(dbtx)

	// Serialize against migrateIssuer and DeleteGlobalIssuer before reading the
	// issuer; see the matching lock in CreateClient for the full rationale.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, issuerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client binding").LogError(ctx, logger)
	}

	// Reject an issuer that isn't in the caller's organization so a client can't
	// be registered against another tenant's issuer. Platform issuers resolve
	// too: the client row is owned by this organization, only the issuer is
	// shared.
	issuer, err := txRepo.GetOrganizationRemoteSessionIssuerByID(ctx, repo.GetOrganizationRemoteSessionIssuerByIDParams{
		ID:             issuerID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
		IncludeGlobal:  true,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Authorization Server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Authorization Server").LogError(ctx, logger)
	}

	// Pre-flight against the issuer's discovered capabilities so an unsupported
	// pairing fails at create time, not at the first outbound call.
	if err := preflightCIMDIssuer(issuer); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "issuer does not support client id metadata documents").LogError(ctx, logger)
	}

	clientProjectID, err := s.resolveOrganizationClientProject(ctx, dbtx, logger, issuer, payload.ProjectID, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}

	// Generate the id up front so the document URL (which embeds it) is the
	// client_id on a single INSERT.
	clientID, err := uuid.NewV7()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate client id").LogError(ctx, logger)
	}

	created, err := txRepo.CreateRemoteSessionClientCIMD(ctx, repo.CreateRemoteSessionClientCIMDParams{
		ForwardClientName:     false,
		ID:                    clientID,
		ProjectID:             clientProjectID,
		OrganizationID:        conv.ToPGTextEmpty(authCtx.ActiveOrganizationID),
		RemoteSessionIssuerID: issuerID,
		ClientIDMetadataUri:   ClientMetadataDocumentURL(s.origins.ForClient(callbackBaseURL), clientID),
		ClientIDIssuedAt:      conv.ToPGTimestamptz(time.Now().UTC()),
		Scope:                 payload.Scope,
		Audience:              conv.PtrToPGText(payload.Audience),
		CallbackBaseUrl:       callbackBaseURL,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create organization admin Client").LogError(ctx, logger)
	}

	// Standalone client: no user_session_issuer attachments.
	snapshot, err := mv.BuildRemoteSessionClientView(created, nil)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientCreate(ctx, dbtx, audit.LogRemoteSessionClientCreateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              orgProjectID(created.ProjectID),
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(created.ID),
		ClientID:               created.ClientID,
		SnapshotAfter:          snapshot,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization admin Client creation").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// Standalone client: no user_session_issuer attachments.
	view, err := s.clientView(created, nil)
	if err != nil {
		return nil, oops.E(oops.CodeInvariantViolation, err, "build Client view").LogError(ctx, logger)
	}

	return view, nil
}

// UpdateClient patches a client's non-secret fields in the caller's
// organization.
func (s *Service) UpdateClient(ctx context.Context, payload *orgclientsgen.UpdateClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	if payload.LegacyCallbackURL != nil && !authCtx.IsAdmin {
		return nil, oops.E(oops.CodeForbidden, nil, "changing a client's legacy callback mode requires a platform admin").LogError(ctx, logger)
	}

	// Session limits need org:admin, which RequireOrgAdminMutation above
	// already established.
	if err := validateClientSessionLimits(ctx, logger, payload.SessionInactivityTimeoutSeconds, payload.SessionMaximumDurationSeconds); err != nil {
		return nil, err
	}

	// A rotated client secret replaces the stored one; an absent secret leaves
	// it untouched.
	newSecret := payload.ClientSecret != nil
	if newSecret && strings.TrimSpace(*payload.ClientSecret) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "client_secret cannot be empty").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Trusted-pair writers take the remote issuer advisory lock before the
	// client row lock. Update takes the same order even when the client is not
	// currently linked, so a concurrent link cannot observe an invalidated
	// configuration.
	preLock, err := txRepo.GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client before lock").LogError(ctx, logger)
	}
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, preLock.RemoteSessionClient.RemoteSessionIssuerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock Authorization Server for client update").LogError(ctx, logger)
	}
	if err := lockOrganizationClientForAuthMethodWrite(ctx, logger, txRepo, clientID, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	existing, err := txRepo.GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}
	if existing.RemoteSessionClient.RemoteSessionIssuerID != preLock.RemoteSessionClient.RemoteSessionIssuerID {
		return nil, oops.E(oops.CodeConflict, nil, "Client moved to another issuer; reload and retry").LogError(ctx, logger)
	}

	if err := idpmanagedresources.RequireUnmanaged(existing.RemoteSessionClient.IdentityProviderConnectionID, "this remote session client"); err != nil {
		return nil, err
	}

	// Issuer attachments are managed via the join table, so an org-admin update
	// never changes them; the same set frames both the before and after views.
	beforeView, err := mv.BuildRemoteSessionClientView(existing.RemoteSessionClient, existing.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build Client view").LogError(ctx, logger)
	}

	if err := requirePrivateKeyJWTKeySet(payload.TokenEndpointAuthMethod, existing.RemoteSessionClient.JsonWebKeySetID); err != nil {
		return nil, err
	}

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

	if err := guardEMABindingsForClient(ctx, txRepo, authCtx.ActiveOrganizationID, existing.RemoteSessionClient.ProjectID.UUID, clientID); err != nil {
		return nil, err
	}

	var expiredSessions []RevokedCredentials
	limitsChange := clientSessionLimitsChange(existing.RemoteSessionClient, payload.SessionInactivityTimeoutSeconds, payload.SessionMaximumDurationSeconds)
	var limitChange clientLimitChange
	if limitsChange {
		limitChange, expiredSessions, err = s.beginClientLimitChange(ctx, dbtx, existing.RemoteSessionClient, authCtx, orgProjectID(existing.RemoteSessionClient.ProjectID))
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "retire remote sessions expired under the old limits").LogError(ctx, logger)
		}
	}

	updated, err := txRepo.UpdateOrganizationRemoteSessionClient(ctx, repo.UpdateOrganizationRemoteSessionClientParams{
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
		OrganizationID:                  conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update organization admin Client").LogError(ctx, logger)
	}

	if limitsChange {
		if err := s.storeClientLimitChange(ctx, dbtx, limitChange); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "store remote session deadlines under the new limits").LogError(ctx, logger)
		}
	}

	// A pasted-in replacement secret carries no issuer-reported expiry, and
	// keeping the old secret's deadline would flag the new one as expired.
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

	trustedReferenceCount, err := txRepo.CountTrustedUserSessionIssuersByRemoteSessionClientID(ctx, updated.ID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count identity-provider login references for client").LogError(ctx, logger)
	}
	if trustedReferenceCount > 0 {
		pair, pairErr := txRepo.LockTrustedRemoteSessionClientForOrganization(ctx, repo.LockTrustedRemoteSessionClientForOrganizationParams{
			ClientID:       updated.ID,
			IssuerID:       updated.RemoteSessionIssuerID,
			OrganizationID: authCtx.ActiveOrganizationID,
		})
		if pairErr != nil {
			return nil, oops.E(oops.CodeInvariantViolation, pairErr, "linked identity-provider client is no longer eligible").LogError(ctx, logger)
		}
		if validationErr := ValidateTrustedIdentityProviderClient(pair.RemoteSessionClient, pair.RemoteSessionIssuer); validationErr != nil {
			return nil, oops.E(oops.CodeBadRequest, validationErr, "update would make the client ineligible for identity-provider login: %v", validationErr).LogError(ctx, logger)
		}
	}

	afterView, err := mv.BuildRemoteSessionClientView(updated, existing.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build Client view").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientUpdate(ctx, dbtx, audit.LogRemoteSessionClientUpdateEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              orgProjectID(updated.ProjectID),
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(updated.ID),
		ClientID:               updated.ClientID,
		SnapshotBefore:         beforeView,
		SnapshotAfter:          afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log organization admin Client update").LogError(ctx, logger)
	}

	// As close to the commit as practical: the egress checks enforce the old
	// limits until it lands, so a grant whose old deadline passed during the
	// update must be retired now rather than come back under the new ones.
	if limitsChange {
		lateExpired, err := s.sweepClientLimitChange(ctx, dbtx, limitChange)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "retire remote sessions that expired during the limit change").LogError(ctx, logger)
		}
		expiredSessions = append(expiredSessions, lateExpired...)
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

// RotateClient re-registers a client with its issuer in place, replacing the
// outbound client_id and secret while the row, its bindings, and its
// attachments stay. Every outbound session minted against the old client_id is
// revoked, so users reconnect once. The administrator's request is the
// confirmation, so the issuer is not probed first the way an automatic
// rotation is. The replacement is registered at the issuer's published
// registration endpoint.
func (s *Service) RotateClient(ctx context.Context, payload *orgclientsgen.RotateClientPayload) (*types.RemoteSessionClient, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}

	// Reachability is decided here, on the organization's own view of the
	// client, so the rotator only ever runs against a row the caller manages.
	existing, err := repo.New(s.db).GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}

	if err := idpmanagedresources.RequireUnmanaged(existing.RemoteSessionClient.IdentityProviderConnectionID, "this remote session client"); err != nil {
		return nil, err
	}

	rotated, err := s.rotator.Rotate(ctx, RotateClientRegistrationParams{
		ClientID:                 existing.RemoteSessionClient.ID,
		Trigger:                  RotationTriggerManual,
		ExpectedClientID:         "",
		Actor:                    urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:         authCtx.Email,
		ConfirmUpstreamRejection: false,
		OrganizationID:           authCtx.ActiveOrganizationID,
		RegistrationScope:        nil,
	})
	if err != nil {
		if conflict, ok := errors.AsType[*oops.ShareableError](err); ok && conflict.Code == oops.CodeConflict {
			return nil, conflict.LogWarn(ctx, logger)
		}
		var registrationErr *DynamicClientRegistrationError
		switch {
		case errors.Is(err, ErrRotationSnapshotChanged):
			return nil, oops.E(oops.CodeConflict, err, "client or issuer changed during rotation; reload before retrying").LogWarn(ctx, logger)
		case errors.Is(err, ErrClientNotRotatable):
			return nil, oops.E(oops.CodeBadRequest, err, "only dynamically registered clients that sign users in and use a client secret or no client authentication can be rotated; client metadata document, managed, private_key_jwt and credential_owner self clients cannot").LogWarn(ctx, logger)
		case errors.Is(err, ErrIssuerHasNoRegistrationEndpoint):
			return nil, oops.E(oops.CodeBadRequest, err, "the identity provider publishes no registration endpoint to re-register the client at").LogWarn(ctx, logger)
		case errors.Is(err, ErrClientRotationInProgress):
			return nil, oops.E(oops.CodeConflict, err, "the client is already being rotated; reload to see the result").LogWarn(ctx, logger)
		case errors.Is(err, ErrIssuerConfigurationChanged):
			return nil, oops.E(oops.CodeConflict, err, "the identity provider configuration changed during rotation; reload and retry").LogWarn(ctx, logger)
		case errors.Is(err, ErrClientRegistrationIneligibleForIdentityProviderLogin):
			return nil, oops.E(oops.CodeBadRequest, err, "the identity provider returned a replacement client that is not eligible for identity-provider login").LogWarn(ctx, logger)
		case errors.Is(err, ErrInvalidDynamicClientRegistrationEndpoint):
			return nil, oops.E(oops.CodeBadRequest, err, "invalid identity provider registration endpoint").LogWarn(ctx, logger)
		case errors.As(err, &registrationErr) && registrationErr.StatusCode >= http.StatusBadRequest && registrationErr.StatusCode < http.StatusInternalServerError:
			return nil, oops.E(oops.CodeBadRequest, err, "identity provider rejected the client registration: %s", registrationErr.ProviderMessage).LogWarn(ctx, logger)
		case errors.As(err, &registrationErr):
			return nil, oops.E(oops.CodeGatewayError, err, "failed to re-register the client with the identity provider").LogError(ctx, logger)
		case errors.Is(err, clientsecrets.ErrUnattributed):
			return nil, oops.E(oops.CodeFailedPrecondition, err, "this client was stored without its organization, so its secret cannot be stored while the organization moves to its own encryption key; backfill the client's organization first").LogWarn(ctx, logger)
		case orgencryption.IsKeyProblem(err):
			return nil, oops.E(oops.CodeUnavailable, err, "the organization's encryption key is unavailable, so the client could not be rotated; try again shortly").LogError(ctx, logger)
		default:
			return nil, oops.E(oops.CodeUnexpected, err, "rotate Client registration").LogError(ctx, logger)
		}
	}

	view, err := s.clientView(rotated, existing.UserSessionIssuerIds)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build Client view").LogError(ctx, logger)
	}
	return view, nil
}

// DeleteClient soft-deletes a client in the caller's organization and
// cascades the sessions minted against it.
func (s *Service) DeleteClient(ctx context.Context, payload *orgclientsgen.DeleteClientPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Discovery and the writer scope both precede the first mutation: the
	// scope has to name every project whose typed records this removal
	// re-decides, and it must be held before any row lock is taken.
	affectedServers, affectedProjects, err := serversLosingClientAssociations(ctx, dbtx, authCtx.ActiveOrganizationID, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list servers losing the client").LogError(ctx, logger)
	}
	bindingServers, err := ReadClientBindingServers(ctx, dbtx, authCtx.ActiveOrganizationID, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "read servers on the client's issuers").LogError(ctx, logger)
	}
	for _, projectID := range bindingServers.Projects(authCtx.ActiveOrganizationID) {
		if !slices.Contains(affectedProjects, projectID) {
			affectedProjects = append(affectedProjects, projectID)
		}
	}
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, affectedProjects); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock auth client writer scope").LogError(ctx, logger)
	}
	// Gate the registrations those servers reach before locking the client
	// row, so this never holds a row another transaction needs while waiting
	// for a gate that transaction holds.
	if err := authclientbackfill.PreflightServerAssociationsWithRegistrations(ctx, dbtx, authCtx.ActiveOrganizationID, affectedServers, []uuid.UUID{clientID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock auth client scope of the affected servers").LogError(ctx, logger)
	}
	if _, err := txRepo.LockOrganizationRemoteSessionClientForAuthMethodWrite(ctx, repo.LockOrganizationRemoteSessionClientForAuthMethodWriteParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "lock organization admin Client for deletion").LogError(ctx, logger)
	}
	if err := recheckClientAssociationScope(ctx, dbtx, authCtx.ActiveOrganizationID, clientID, affectedServers); err != nil {
		return err.LogWarn(ctx, logger)
	}
	trustedReferenceCount, err := txRepo.CountTrustedUserSessionIssuersByRemoteSessionClientID(ctx, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count identity-provider login references for client").LogError(ctx, logger)
	}
	if trustedReferenceCount > 0 {
		return oops.E(oops.CodeConflict, nil, "Client is used for identity-provider login; unlink it before deletion").LogWarn(ctx, logger)
	}

	// Read first so a managed client is refused rather than tombstoned.
	existing, err := txRepo.GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}

	if err := idpmanagedresources.RequireDeletable(ctx, dbtx, authCtx.ActiveOrganizationID, existing.RemoteSessionClient.IdentityProviderConnectionID, "this remote session client"); err != nil {
		return err
	}

	if err := guardEMABindingsForClient(ctx, txRepo, authCtx.ActiveOrganizationID, existing.RemoteSessionClient.ProjectID.UUID, clientID); err != nil {
		return err
	}

	deleted, err := txRepo.DeleteOrganizationRemoteSessionClient(ctx, repo.DeleteOrganizationRemoteSessionClientParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeConflict, err, "Client could not be deleted because its references changed; reload and retry").LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "delete organization admin Client").LogError(ctx, logger)
	}

	if err := txRepo.RetirePrincipalAttachmentsForDeletedRegistration(ctx, repo.RetirePrincipalAttachmentsForDeletedRegistrationParams{ID: deleted.ID, OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID), ProjectID: deleted.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "retire principal attachments for deleted client").LogError(ctx, logger)
	}

	cascaded, err := txRepo.SoftDeleteRemoteSessionsByClientID(ctx, repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: EndedReasonRegistrationDeleted.stored(), RemoteSessionClientID: deleted.ID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "soft-delete dependent Authorization Server sessions").LogError(ctx, logger)
	}

	if _, err := upstreamclientsrepo.New(dbtx).PruneRemoteSessionClientAssociations(ctx, upstreamclientsrepo.PruneRemoteSessionClientAssociationsParams{
		RemoteSessionClientID: deleted.ID,
		OrganizationID:        authCtx.ActiveOrganizationID,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "remove deleted client's mcp server associations").LogError(ctx, logger)
	}
	// Those servers no longer reach this registration, so the links through
	// which they offered its typed client are retired in the same transaction.
	if err := authclientbackfill.SyncServerAssociations(ctx, dbtx, authCtx.ActiveOrganizationID, affectedServers...); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync auth clients of the deleted client's servers").LogError(ctx, logger)
	}
	if err := txRepo.RetireOffersForDeletedRegistration(ctx, repo.RetireOffersForDeletedRegistrationParams{ID: deleted.ID, OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID), ProjectID: deleted.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "retire typed offers for deleted client").LogError(ctx, logger)
	}
	if err := bindingServers.Derive(ctx, dbtx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "derive Authorization Server of the deleted client's servers").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientDelete(ctx, dbtx, audit.LogRemoteSessionClientDeleteEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              orgProjectID(deleted.ProjectID),
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(deleted.ID),
		ClientID:               deleted.ClientID,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log organization admin Client deletion").LogError(ctx, logger)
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

// RemoveClientFromMcpServer removes exactly one server's association. The
// issuer, registration, other offers, and attachment FK parent stay intact.
func (s *Service) RemoveClientFromMcpServer(ctx context.Context, payload *orgclientsgen.RemoveClientFromMcpServerPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	clientID, err := uuid.Parse(payload.ClientID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid remote_session_client id").LogError(ctx, logger)
	}
	mcpServerID, err := uuid.Parse(payload.McpServerID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid mcp_server id").LogError(ctx, logger)
	}

	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)

	// Discovery and the writer scope both precede the first mutation: the
	// scope has to name every project whose typed records this removal
	// re-decides, and it must be held before any row lock is taken.
	affectedServers, affectedProjects, err := serversLosingClientAssociations(ctx, dbtx, authCtx.ActiveOrganizationID, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list servers losing the client").LogError(ctx, logger)
	}
	bindingServers, err := ReadClientBindingServers(ctx, dbtx, authCtx.ActiveOrganizationID, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "read servers on the client's issuers").LogError(ctx, logger)
	}
	for _, projectID := range bindingServers.Projects(authCtx.ActiveOrganizationID) {
		if !slices.Contains(affectedProjects, projectID) {
			affectedProjects = append(affectedProjects, projectID)
		}
	}
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, affectedProjects); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock auth client writer scope").LogError(ctx, logger)
	}
	// Gate the registrations those servers reach before locking the client
	// row, so this never holds a row another transaction needs while waiting
	// for a gate that transaction holds.
	if err := authclientbackfill.PreflightServerAssociationsWithRegistrations(ctx, dbtx, authCtx.ActiveOrganizationID, affectedServers, []uuid.UUID{clientID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock auth client scope of the affected servers").LogError(ctx, logger)
	}

	// Establish org ownership of the client before detaching the MCP server.
	clientRow, err := txRepo.GetOrganizationRemoteSessionClientByID(ctx, repo.GetOrganizationRemoteSessionClientByIDParams{
		ID:             clientID,
		OrganizationID: conv.ToPGText(authCtx.ActiveOrganizationID),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "Client not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "get organization admin Client").LogError(ctx, logger)
	}
	client := clientRow.RemoteSessionClient

	// Resolve the MCP server to find the user_session_issuer it uses (the binding
	// to remove) and its name (for the audit event). Scoped to the caller's org
	// (via the server's project) so a cross-org id resolves to NotFound rather
	// than reading a foreign-tenant row.
	server, err := mcpserversrepo.New(dbtx).GetMCPServerByIDAndOrganizationID(ctx, mcpserversrepo.GetMCPServerByIDAndOrganizationIDParams{
		ID:             mcpServerID,
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}
	if !server.UserSessionIssuerID.Valid {
		return oops.E(oops.CodeNotFound, nil, "mcp server is not attached to this client").LogError(ctx, logger)
	}

	// Match preparation's user-issuer-before-client lock order, rechecking each
	// tenant after waits. The server lock also stabilizes its issuer association.
	if _, err := txRepo.LockOrganizationUserIssuerForDetach(ctx, repo.LockOrganizationUserIssuerForDetachParams{ID: server.UserSessionIssuerID.UUID, OrganizationID: authCtx.ActiveOrganizationID}); err != nil {
		return lifecycleLockError(err)
	}
	if _, err := txRepo.LockOrganizationMCPServerForDetach(ctx, repo.LockOrganizationMCPServerForDetachParams{ID: server.ID, ProjectID: server.ProjectID, UserSessionIssuerID: server.UserSessionIssuerID, OrganizationID: authCtx.ActiveOrganizationID}); err != nil {
		return lifecycleLockError(err)
	}
	if _, err := txRepo.LockEMAClientForLifecycle(ctx, repo.LockEMAClientForLifecycleParams{ID: clientID, ProjectID: client.ProjectID.UUID, OrganizationID: authCtx.ActiveOrganizationID}); err != nil {
		return lifecycleLockError(err)
	}
	if err := recheckClientAssociationScope(ctx, dbtx, authCtx.ActiveOrganizationID, clientID, affectedServers); err != nil {
		return err.LogWarn(ctx, logger)
	}

	if err := s.detachDerivedServerOffers(ctx, dbtx, authCtx, server.ProjectID, server.ID, clientID); err != nil {
		return err.LogError(ctx, logger)
	}

	affected, err := upstreamclientsrepo.New(dbtx).DetachMCPServerRemoteSessionClient(ctx, upstreamclientsrepo.DetachMCPServerRemoteSessionClientParams{
		McpServerID: server.ID, ProjectID: server.ProjectID, RemoteSessionClientID: clientID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "detach Client from server").LogError(ctx, logger)
	}
	if affected == 0 {
		return oops.E(oops.CodeNotFound, nil, "mcp server is not attached to this client").LogError(ctx, logger)
	}
	if server.ToolsetID.Valid && !server.RequiresUpstreamAuth.Valid {
		if err := upstreamclientsrepo.New(dbtx).RequireHostedUpstreamAssignment(ctx, upstreamclientsrepo.RequireHostedUpstreamAssignmentParams{ServerID: server.ID, ProjectID: server.ProjectID}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "preserve hosted Authorization Server sign-in requirement").LogError(ctx, logger)
		}
	}
	// The FK parent survives, but this operation revokes the typed offer that
	// an attached agent may need to use its grant on the target server. Keep
	// the explicit agent-detach requirement rather than silently stranding it.
	attached, err := txRepo.HasLivePrincipalRemoteSessionBindingsForClientBinding(ctx, repo.HasLivePrincipalRemoteSessionBindingsForClientBindingParams{
		OrganizationID: authCtx.ActiveOrganizationID, RemoteSessionClientID: clientID, UserSessionIssuerID: server.UserSessionIssuerID.UUID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check agent attachments before detach").LogError(ctx, logger)
	}
	if attached {
		return oops.E(oops.CodeConflict, nil, agentBindingsOnReplacedClientMessage).LogWarn(ctx, logger)
	}
	if err := guardEMABindingsForClientUserIssuer(ctx, txRepo, authCtx.ActiveOrganizationID, uuid.Nil, clientID, server.UserSessionIssuerID.UUID); err != nil {
		return err
	}
	if err := authclientbackfill.SyncServerAssociations(ctx, dbtx, authCtx.ActiveOrganizationID, server.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync auth clients of the detached server").LogError(ctx, logger)
	}
	if err := bindingServers.Derive(ctx, dbtx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "derive Authorization Server of the detached client's servers").LogError(ctx, logger)
	}

	if err := s.auditLogger.LogRemoteSessionClientDetachMcpServer(ctx, dbtx, audit.LogRemoteSessionClientDetachMcpServerEvent{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              orgProjectID(client.ProjectID),
		Actor:                  urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:       authCtx.Email,
		ActorSlug:              nil,
		RemoteSessionClientURN: urn.NewRemoteSessionClient(client.ID),
		ClientID:               client.ClientID,
		McpServerURN:           urn.NewMcpServer(server.ID),
		McpServerName:          conv.FromPGTextOrEmpty[string](server.Name),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log organization Client detach").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return nil
}

// serversLosingClientAssociations is every live MCP server that has an
// association with the client the caller is about to remove, with the project
// it sits in. Read before the removal and before the writer scope lock,
// because the pruning statements report only a count and the scope has to
// name the projects it covers.
//
// Tombstoned associations are included: a server whose association an earlier
// removal retired may still carry the link derived from it, and deciding it
// again is how that is repaired rather than left for the offline backfill.
// recheckClientAssociationScope confirms the servers discovered before the
// scope was taken are still the servers this removal will prune. Associating a
// server with a client takes a key-share lock on the client row, so once the
// caller holds that row exclusively the set can no longer change; what this
// catches is one that committed in the window between the discovery and that
// lock. Pruning it without re-deciding it would leave the typed link behind,
// so the caller is told to retry on the fresh set instead.
func recheckClientAssociationScope(ctx context.Context, dbtx pgx.Tx, organizationID string, clientID uuid.UUID, discovered []uuid.UUID) *oops.ShareableError {
	current, _, err := serversLosingClientAssociations(ctx, dbtx, organizationID, clientID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "re-list servers losing the client")
	}
	if !slices.Equal(discovered, current) {
		return oops.E(oops.CodeConflict, nil, "this client's MCP servers changed while it was being removed; reload and retry")
	}
	return nil
}

func serversLosingClientAssociations(ctx context.Context, dbtx pgx.Tx, organizationID string, clientID uuid.UUID) ([]uuid.UUID, []uuid.UUID, error) {
	rows, err := upstreamclientsrepo.New(dbtx).ListServersAssociatedWithClient(ctx, upstreamclientsrepo.ListServersAssociatedWithClientParams{
		RemoteSessionClientID: clientID,
		OrganizationID:        conv.ToPGText(organizationID),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("list servers losing client associations: %w", err)
	}
	var servers, projects []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, row := range rows {
		servers = append(servers, row.McpServerID)
		if !seen[row.ProjectID] {
			seen[row.ProjectID] = true
			projects = append(projects, row.ProjectID)
		}
	}
	return servers, projects, nil
}
