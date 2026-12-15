// Package authclients manages the typed auth clients Speakeasy uses to
// authenticate to upstream MCP servers and the servers that offer them.
// Managing a client is an administrative act: it never grants permission to
// use the client, which is decided by mcp:auth grants alone.
package authclients

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/auth_clients"
	srv "github.com/speakeasy-api/gram/server/gen/http/auth_clients/server"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authclients/repo"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/visibility"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	StatusConfigured      = "configured"
	StatusSetupIncomplete = "setup_incomplete"
	StatusNoAuthRequired  = "no_auth_required"
)

// ManageAuthClientPermission is the single authorization check governing
// creation, modification, header rotation, server attachment, and audience
// updates on typed auth clients (including slack_app clients).
func ManageAuthClientPermission(org authz.OrgRef) authz.Check {
	return org.Admin()
}

type Service struct {
	tracer trace.Tracer
	logger *slog.Logger
	db     *pgxpool.Pool
	auth   *auth.Auth
	authz  *authz.Engine
	audit  *audit.Logger
	enc    *encryption.Client
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	enc *encryption.Client,
) *Service {
	logger = logger.With(attr.SlogComponent("authclients"))

	return &Service{
		tracer: tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/authclients"),
		logger: logger,
		db:     db,
		auth:   auth.New(logger, db, sessions, authzEngine),
		authz:  authzEngine,
		audit:  auditLogger,
		enc:    enc,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(
		mux,
		srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil),
	)
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) ListAuthClients(ctx context.Context, payload *gen.ListAuthClientsPayload) (*gen.ListAuthClientsResult, error) {
	authCtx, logger, err := s.require(ctx, authz.OrgRef.Read)
	if err != nil {
		return nil, err
	}

	serverID, err := parseOptionalUUID(payload.McpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}
	cursor, err := parseOptionalUUID(payload.Cursor)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, logger)
	}
	limit := int32(min(payload.Limit, constants.MaxPageLimit)) //nolint:gosec // bounded by MaxPageLimit
	if limit <= 0 {
		limit = constants.DefaultPageLimit
	}

	queries := repo.New(s.db)
	clients, err := queries.ListAuthClients(ctx, repo.ListAuthClientsParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ClientType:     conv.PtrToPGText(payload.ClientType),
		McpServerID:    serverID,
		Cursor:         cursor,
		LimitValue:     limit,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list auth clients").LogError(ctx, logger)
	}

	items, err := clientViews(ctx, queries, authCtx.ActiveOrganizationID, clients)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build auth client views").LogError(ctx, logger)
	}

	var nextCursor *string
	if len(clients) >= int(limit) {
		nextCursor = new(clients[len(clients)-1].ID.String())
	}

	return &gen.ListAuthClientsResult{Items: items, NextCursor: nextCursor}, nil
}

func (s *Service) GetAuthClient(ctx context.Context, payload *gen.GetAuthClientPayload) (*types.AuthClient, error) {
	authCtx, logger, err := s.require(ctx, authz.OrgRef.Read)
	if err != nil {
		return nil, err
	}

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid auth client id").LogError(ctx, logger)
	}

	queries := repo.New(s.db)
	client, err := queries.GetAuthClient(ctx, repo.GetAuthClientParams{ID: clientID, OrganizationID: authCtx.ActiveOrganizationID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "auth client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get auth client").LogError(ctx, logger)
	}

	return s.view(ctx, queries, authCtx.ActiveOrganizationID, client, logger)
}

func (s *Service) UpdateAuthClient(ctx context.Context, payload *gen.UpdateAuthClientPayload) (*types.AuthClient, error) {
	authCtx, logger, err := s.require(ctx, ManageAuthClientPermission)
	if err != nil {
		return nil, err
	}

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid auth client id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)
	existing, err := lockAuthClientForUpdate(ctx, dbtx, authCtx.ActiveOrganizationID, clientID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "auth client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock auth client").LogError(ctx, logger)
	}

	before, err := s.view(ctx, queries, authCtx.ActiveOrganizationID, existing, logger)
	if err != nil {
		return nil, err
	}

	name := conv.PtrValOr(payload.Name, existing.Name)
	enabled := conv.PtrValOr(payload.Enabled, existing.Enabled)
	if name == existing.Name && enabled == existing.Enabled {
		return before, nil
	}

	updated, err := queries.UpdateAuthClient(ctx, repo.UpdateAuthClientParams{
		ID:             clientID,
		OrganizationID: authCtx.ActiveOrganizationID,
		Name:           name,
		Enabled:        enabled,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "update auth client").LogError(ctx, logger)
	}

	after, err := s.view(ctx, queries, authCtx.ActiveOrganizationID, updated, logger)
	if err != nil {
		return nil, err
	}

	event := audit.LogAuthClientUpdateEvent{
		OrganizationID:           authCtx.ActiveOrganizationID,
		ProjectID:                updated.ProjectID.UUID,
		Actor:                    urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:         authCtx.Email,
		ActorSlug:                nil,
		AuthClientURN:            urn.NewAuthClient(updated.ID),
		AuthClientName:           updated.Name,
		AuthClientSnapshotBefore: before,
		AuthClientSnapshotAfter:  after,
	}
	if name != existing.Name {
		if err := s.audit.LogAuthClientUpdate(ctx, dbtx, event); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log auth client update").LogError(ctx, logger)
		}
	}
	if enabled != existing.Enabled {
		logEnabled := s.audit.LogAuthClientDisable
		if enabled {
			logEnabled = s.audit.LogAuthClientEnable
		}
		if err := logEnabled(ctx, dbtx, event); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "log auth client enabled change").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return after, nil
}

func (s *Service) DetachAuthClientFromMcpServer(ctx context.Context, payload *gen.DetachAuthClientFromMcpServerPayload) (*types.AuthClient, error) {
	authCtx, logger, err := s.require(ctx, ManageAuthClientPermission)
	if err != nil {
		return nil, err
	}

	clientID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid auth client id").LogError(ctx, logger)
	}
	serverID, err := uuid.Parse(payload.McpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	queries := repo.New(dbtx)
	client, err := queries.LockAuthClient(ctx, repo.LockAuthClientParams{ID: clientID, OrganizationID: authCtx.ActiveOrganizationID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "auth client not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock auth client").LogError(ctx, logger)
	}

	if err := DetachMcpServer(ctx, dbtx, s.audit, authCtx, client, serverID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "the mcp server does not offer this auth client").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "detach auth client from mcp server").LogError(ctx, logger)
	}

	view, err := s.view(ctx, queries, authCtx.ActiveOrganizationID, client, logger)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return view, nil
}

func (s *Service) GetMcpServerAuthentication(ctx context.Context, payload *gen.GetMcpServerAuthenticationPayload) (*types.McpServerAuthentication, error) {
	authCtx, logger, err := s.require(ctx, authz.OrgRef.Read)
	if err != nil {
		return nil, err
	}

	serverID, err := uuid.Parse(payload.McpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}

	queries := repo.New(s.db)
	server, err := queries.GetOrganizationMCPServer(ctx, repo.GetOrganizationMCPServerParams{ID: serverID, OrganizationID: authCtx.ActiveOrganizationID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}

	return s.serverAuthentication(ctx, queries, authCtx.ActiveOrganizationID, server, logger)
}

func (s *Service) SetMcpServerUpstreamAuthRequirement(ctx context.Context, payload *gen.SetMcpServerUpstreamAuthRequirementPayload) (*types.McpServerAuthentication, error) {
	authCtx, logger, err := s.require(ctx, authz.OrgRef.Admin)
	if err != nil {
		return nil, err
	}

	serverID, err := uuid.Parse(payload.McpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}

	queries := repo.New(s.db)
	server, err := queries.GetOrganizationMCPServer(ctx, repo.GetOrganizationMCPServerParams{ID: serverID, OrganizationID: authCtx.ActiveOrganizationID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}
	if server.ToolsetID.Valid {
		if payload.RequiresUpstreamAuth {
			return nil, oops.E(oops.CodeBadRequest, nil, "Assign a Client to require authentication for this hosted server.").LogWarn(ctx, logger)
		}
		return s.setHostedNoUpstream(ctx, logger, authCtx, server.ProjectID, server.ID)
	}

	// The requested requirement is ignored: whether the upstream needs
	// authentication follows from the enabled auth clients the server offers.
	return s.serverAuthentication(ctx, queries, authCtx.ActiveOrganizationID, server, logger)
}

func (s *Service) require(ctx context.Context, permission func(authz.OrgRef) authz.Check) (*contextvalues.AuthContext, *slog.Logger, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" {
		return nil, nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	// Legacy API keys skip RBAC, so neither org:read nor org:admin would be
	// checked for them, and a project-bound one could not be confined to its
	// project. Only principal API keys, which carry grants, may manage auth
	// clients.
	if authz.IsLegacyAPIKey(ctx) {
		return nil, nil, oops.E(oops.CodeForbidden, nil, "legacy API keys cannot manage the organization's auth clients").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, permission(authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)))); err != nil {
		return nil, nil, err
	}

	return authCtx, logger, nil
}

// requireServer requires one permission on an MCP server that this service
// manages, by serveraccess.ServerOrToolsetCheck. It returns the backing
// toolset the check named, if any.
func (s *Service) requireServer(ctx context.Context, logger *slog.Logger, projectID, serverID uuid.UUID, permission func(authz.MCPServerRef) authz.Check) (uuid.NullUUID, error) {
	check, toolsetID, err := serveraccess.ServerOrToolsetCheck(ctx, s.db, projectID, serverID, permission)
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeUnexpected, err, "build mcp server check").LogError(ctx, logger)
	}
	if err := s.authz.Require(ctx, check); err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, err
	}
	return toolsetID, nil
}

func (s *Service) serverAuthentication(ctx context.Context, queries *repo.Queries, organizationID string, server repo.ListOrganizationMCPServersByIDRow, logger *slog.Logger) (*types.McpServerAuthentication, error) {
	view, err := serverAuthenticationView(ctx, queries, organizationID, server)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read server authentication").LogError(ctx, logger)
	}
	return view, nil
}

// ReadServerAuthentication reports how one MCP server in the organization
// authenticates to its upstream, for surfaces other than this service. It
// performs no authorization: callers check access to the server first. A
// server outside the organization returns pgx.ErrNoRows.
func ReadServerAuthentication(ctx context.Context, db repo.DBTX, organizationID string, serverID uuid.UUID) (*types.McpServerAuthentication, error) {
	queries := repo.New(db)
	server, err := queries.GetOrganizationMCPServer(ctx, repo.GetOrganizationMCPServerParams{ID: serverID, OrganizationID: organizationID})
	if err != nil {
		return nil, fmt.Errorf("get mcp server: %w", err)
	}
	return serverAuthenticationView(ctx, queries, organizationID, server)
}

// ReadServerAuthenticationStatuses derives the same status as an
// individual server read, without fetching any credential metadata.
func ReadServerAuthenticationStatuses(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, serverIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := repo.New(db).ListOrganizationMCPServersByID(ctx, repo.ListOrganizationMCPServersByIDParams{
		OrganizationID: organizationID, Ids: serverIDs, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true},
	})
	if err != nil {
		return nil, fmt.Errorf("list organization MCP server statuses: %w", err)
	}
	statuses := make(map[uuid.UUID]string, len(rows))
	for _, row := range rows {
		statuses[row.ID] = serverAuthenticationStatus(row, row.OffersEnabledClient)
	}
	return statuses, nil
}

// upstreamAuthStatus is a server's outbound authentication status: configured
// when it offers an enabled auth client, setup_incomplete when it has outbound
// credentials and no auth-client link has ever existed, live or detached, and
// no_auth_required otherwise.
func upstreamAuthStatus(offersEnabledClient, pending bool) string {
	switch {
	case offersEnabledClient:
		return StatusConfigured
	case pending:
		return StatusSetupIncomplete
	default:
		return StatusNoAuthRequired
	}
}

// serverAuthenticationStatus uses hosting placement, not typed offers, for hosted servers.
func serverAuthenticationStatus(server repo.ListOrganizationMCPServersByIDRow, offersEnabledClient bool) string {
	if !server.ToolsetID.Valid {
		return upstreamAuthStatus(offersEnabledClient, server.UpstreamAuthPending)
	}
	switch {
	case server.HostedPlacements == 1 && server.ReachableHostedPlacements == 1 && server.HasSignIn:
		return StatusConfigured
	case server.HostedPlacements == 0 && !server.HostedRequiresAssignment:
		return StatusNoAuthRequired
	default:
		return StatusSetupIncomplete
	}
}

func serverAuthenticationView(ctx context.Context, queries *repo.Queries, organizationID string, server repo.ListOrganizationMCPServersByIDRow) (*types.McpServerAuthentication, error) {
	if server.ToolsetID.Valid {
		status := serverAuthenticationStatus(server, false)
		return &types.McpServerAuthentication{
			McpServerID: server.ID.String(), ProjectID: server.ProjectID.String(), Public: server.Visibility == visibility.Public,
			RequiresUpstreamAuth: status == StatusConfigured, Status: status, Clients: []*types.AuthClient{},
		}, nil
	}
	clients, err := queries.ListServerAuthClients(ctx, repo.ListServerAuthClientsParams{
		McpServerID:    server.ID,
		ProjectID:      server.ProjectID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("list server auth clients: %w", err)
	}

	views, err := clientViews(ctx, queries, organizationID, clients)
	if err != nil {
		return nil, err
	}

	status := serverAuthenticationStatus(server, slices.ContainsFunc(clients, func(c repo.McpAuthClient) bool { return c.Enabled }))

	return &types.McpServerAuthentication{
		McpServerID:          server.ID.String(),
		ProjectID:            server.ProjectID.String(),
		Public:               server.Visibility == visibility.Public,
		RequiresUpstreamAuth: status == StatusConfigured,
		Status:               status,
		Clients:              views,
	}, nil
}

func (s *Service) view(ctx context.Context, queries *repo.Queries, organizationID string, client repo.McpAuthClient, logger *slog.Logger) (*types.AuthClient, error) {
	views, err := clientViews(ctx, queries, organizationID, []repo.McpAuthClient{client})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build auth client view").LogError(ctx, logger)
	}
	return views[0], nil
}

func clientViews(ctx context.Context, queries *repo.Queries, organizationID string, clients []repo.McpAuthClient) ([]*types.AuthClient, error) {
	ids := make([]uuid.UUID, 0, len(clients))
	for _, c := range clients {
		ids = append(ids, c.ID)
	}

	headers, err := queries.ListAuthClientHeaders(ctx, repo.ListAuthClientHeadersParams{OrganizationID: organizationID, AuthClientIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list auth client headers: %w", err)
	}
	servers, err := queries.ListAuthClientServers(ctx, repo.ListAuthClientServersParams{OrganizationID: organizationID, AuthClientIds: ids})
	if err != nil {
		return nil, fmt.Errorf("list auth client servers: %w", err)
	}

	headersByClient := make(map[uuid.UUID][]repo.ListAuthClientHeadersRow, len(clients))
	for _, h := range headers {
		headersByClient[h.AuthClientID] = append(headersByClient[h.AuthClientID], h)
	}
	serversByClient := make(map[uuid.UUID][]repo.ListAuthClientServersRow, len(clients))
	for _, srv := range servers {
		serversByClient[srv.AuthClientID] = append(serversByClient[srv.AuthClientID], srv)
	}

	views := make([]*types.AuthClient, 0, len(clients))
	for _, c := range clients {
		views = append(views, buildAuthClientView(c, headersByClient[c.ID], serversByClient[c.ID]))
	}
	return views, nil
}

func parseOptionalUUID(value *string) (uuid.NullUUID, error) {
	if value == nil || *value == "" {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	id, err := uuid.Parse(*value)
	if err != nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, fmt.Errorf("parse uuid: %w", err)
	}
	return uuid.NullUUID{UUID: id, Valid: true}, nil
}
