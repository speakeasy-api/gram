package tunneledmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/tunneled_mcp/server"
	gen "github.com/speakeasy-api/gram/server/gen/tunneled_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelsessions"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/tunnelmetrics"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/tunnel/route"
)

type Service struct {
	Metrics       *tunnelmetrics.Store
	tracer        trace.Tracer
	logger        *slog.Logger
	db            *pgxpool.Pool
	auth          *auth.Auth
	authz         *authz.Engine
	audit         *audit.Logger
	tunnelManager *tunnelManager
	// redisClient revokes live anonymous MCP sessions when public consent is
	// withdrawn. Nil disables that best-effort cleanup (the serve path's
	// consent guard still rejects per-request).
	redisClient *redis.Client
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
	runtime route.RuntimeStore,
	redisClient *redis.Client,
) *Service {
	logger = logger.With(attr.SlogComponent("tunneledmcp"))

	return &Service{
		Metrics:       nil,
		tracer:        tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/tunneledmcp"),
		logger:        logger,
		db:            db,
		auth:          auth.New(logger, db, sessions, authzEngine),
		authz:         authzEngine,
		audit:         auditLogger,
		tunnelManager: newTunnelManager(runtime),
		redisClient:   redisClient,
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

// normalizeResourceIdentifier trims surrounding whitespace and validates an
// absolute http(s) URI without a fragment. The identifier is otherwise preserved
// for exact JWT audience matching. Blank input unsets or clears the identifier.
// Speakeasy never dials this address, so private hosts are allowed.
func normalizeResourceIdentifier(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("parse resource identifier: %w", err)
	}
	// A bare "#" parses to an empty Fragment, so the raw string decides.
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Contains(trimmed, "#") {
		return "", errors.New("resource identifier must be an absolute http(s) URI without a fragment")
	}
	if u.String() != trimmed || strings.ContainsAny(trimmed, " \t\r\n") {
		return "", errors.New("resource identifier must be a percent-encoded URI")
	}
	return trimmed, nil
}

func (s *Service) CreateServer(ctx context.Context, payload *gen.CreateServerPayload) (*gen.CreateTunneledMcpServerResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	servers := authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID))
	if err := s.authz.Require(ctx, authz.Either(servers.Create(), servers.Write())); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))
	name := strings.TrimSpace(payload.Name)
	if name == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "name must be non-empty").LogWarn(ctx, logger)
	}

	// Optional at create; blank stays unset — most operators record it later.
	var resourceIdentifier pgtype.Text
	if payload.ResourceIdentifier != nil {
		normalized, nerr := normalizeResourceIdentifier(*payload.ResourceIdentifier)
		if nerr != nil {
			return nil, oops.E(oops.CodeBadRequest, nerr, "invalid resource identifier").LogWarn(ctx, logger)
		}
		resourceIdentifier = conv.ToPGTextEmpty(normalized)
	}

	serverID, err := uuid.NewV7()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate server id").LogError(ctx, logger)
	}

	issuedKey, err := s.tunnelManager.issueKey()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate tunnel key").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	txRepo := repo.New(dbtx)
	if err := txRepo.LockOrganizationTunneledMcpLimit(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock tunneled mcp server limit").LogError(ctx, logger)
	}
	configuredLimit, err := txRepo.GetTunneledMcpServerLimitByOrganizationID(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get tunneled mcp server limit").LogError(ctx, logger)
	}
	limit := effectiveTunneledMcpServerLimit(authCtx.AccountType, configuredLimit)
	activeCount, err := txRepo.CountActiveServersByOrganizationID(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count tunneled mcp servers").LogError(ctx, logger)
	}
	if activeCount >= limit {
		return nil, oops.E(oops.CodeForbidden, fmt.Errorf("tunneled mcp server limit reached: %d", limit), "tunneled mcp server limit reached").LogWarn(ctx, logger)
	}

	server, err := txRepo.CreateServer(ctx, repo.CreateServerParams{
		ID:                 serverID,
		ProjectID:          *authCtx.ProjectID,
		Name:               name,
		KeyHash:            issuedKey.Hash,
		KeyPrefix:          issuedKey.Prefix,
		ResourceIdentifier: resourceIdentifier,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "tunneled mcp server already exists").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "create tunneled mcp server").LogError(ctx, logger)
	}

	if err := s.audit.LogTunneledMcpServerCreate(ctx, dbtx, audit.LogTunneledMcpServerCreateEvent{
		OrganizationID:        authCtx.ActiveOrganizationID,
		ProjectID:             *authCtx.ProjectID,
		Actor:                 urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:      authCtx.Email,
		ActorSlug:             nil,
		TunneledMcpServerURN:  urn.NewTunneledMcpServer(server.ID),
		TunneledMcpServerName: server.Name,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log tunneled mcp server creation").LogError(ctx, logger)
	}

	if err := authclientbackfill.SyncEMASources(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{server.ID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "sync tunneled EMA reach").LogError(ctx, logger)
	}
	if err := authclientbackfill.SyncTunneledSource(ctx, dbtx, authCtx.ActiveOrganizationID, server.ID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "sync tunneled source auth clients").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	return &gen.CreateTunneledMcpServerResult{
		Server:    s.tunnelManager.serverViewWithoutRuntime(server),
		TunnelKey: issuedKey.Plaintext,
	}, nil
}

func (s *Service) ListServers(ctx context.Context, payload *gen.ListServersPayload) (*gen.ListTunneledMcpServersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	all, err := repo.New(s.db).ListServersByProjectID(ctx, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list tunneled mcp servers").LogError(ctx, s.logger)
	}
	servers, err := serveraccess.FilterReadableBackends(ctx, s.logger, s.db, s.authz, *authCtx.ProjectID, all,
		func(server repo.TunneledMcpServer) uuid.UUID { return server.ID },
		func(server mcpserversrepo.McpServer) uuid.NullUUID { return server.TunneledMcpServerID },
	)
	if err != nil {
		return nil, err
	}

	return &gen.ListTunneledMcpServersResult{TunneledMcpServers: s.tunnelManager.serverListView(ctx, s.logger, servers)}, nil
}

func (s *Service) GetServer(ctx context.Context, payload *gen.GetServerPayload) (*types.TunneledMcpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, s.logger)
	}

	if err := s.requireTunnelRead(ctx, *authCtx.ProjectID, serverID); err != nil {
		return nil, err
	}

	server, err := repo.New(s.db).GetServerByID(ctx, repo.GetServerByIDParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "tunneled mcp server not found").LogWarn(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get tunneled mcp server").LogError(ctx, s.logger)
	}

	return s.tunnelManager.serverView(ctx, s.logger, server), nil
}

func (s *Service) ListServerConnections(ctx context.Context, payload *gen.ListServerConnectionsPayload) (*types.TunneledMcpServerConnections, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, s.logger)
	}

	if err := s.requireTunnelRead(ctx, *authCtx.ProjectID, serverID); err != nil {
		return nil, err
	}

	server, err := repo.New(s.db).GetServerByID(ctx, repo.GetServerByIDParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "tunneled mcp server not found").LogWarn(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get tunneled mcp server").LogError(ctx, s.logger)
	}

	return s.tunnelManager.serverConnectionsView(ctx, s.logger, server.ID), nil
}

func (s *Service) UpdateServer(ctx context.Context, payload *gen.UpdateServerPayload) (*types.TunneledMcpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	// Tri-state: omitted leaves the stored name.
	var name pgtype.Text
	if payload.Name != nil {
		trimmed := strings.TrimSpace(*payload.Name)
		if trimmed == "" {
			return nil, oops.E(oops.CodeBadRequest, nil, "name must be non-empty").LogWarn(ctx, logger)
		}
		name = conv.ToPGText(trimmed)
	}

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, logger)
	}

	// With every field tri-state, an empty form would otherwise still run the
	// transaction, churn updated_at, and log a no-op audit event.
	if payload.Name == nil && payload.AllowPublic == nil && payload.ResourceIdentifier == nil &&
		payload.PublicRequestRatePerSecond == nil && payload.PublicRequestBurst == nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "no fields to update").LogWarn(ctx, logger)
	}

	// The design bounds the limits too, but that validation is generated into
	// the HTTP decoder only; repeating it keeps an in-process caller honest and
	// turns a CHECK violation into a 400 before the transaction opens. 0 is
	// the clear sentinel and sits below the column minimum on purpose.
	if err := validatePublicRateLimits(payload); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogWarn(ctx, logger)
	}

	// Tri-state: omitted leaves the stored value, empty string clears it.
	var resourceIdentifier pgtype.Text
	if payload.ResourceIdentifier != nil {
		normalized, nerr := normalizeResourceIdentifier(*payload.ResourceIdentifier)
		if nerr != nil {
			return nil, oops.E(oops.CodeBadRequest, nerr, "invalid resource identifier").LogWarn(ctx, logger)
		}
		resourceIdentifier = conv.ToPGText(normalized)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	txRepo := repo.New(dbtx)
	// Row-lock so a concurrent update cannot race the allow_public
	// before->after transition that drives session revocation.
	existing, err := txRepo.GetServerByIDForUpdate(ctx, repo.GetServerByIDForUpdateParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "tunneled mcp server not found").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get tunneled mcp server").LogError(ctx, logger)
	}

	beforeView := s.tunnelManager.serverView(ctx, s.logger, existing)

	updated, err := txRepo.UpdateServer(ctx, repo.UpdateServerParams{
		ID:                         serverID,
		ProjectID:                  *authCtx.ProjectID,
		Name:                       name,
		AllowPublic:                conv.PtrToPGBool(payload.AllowPublic),
		ResourceIdentifier:         resourceIdentifier,
		PublicRequestRatePerSecond: optionalPGInt4(payload.PublicRequestRatePerSecond),
		PublicRequestBurst:         optionalPGInt4(payload.PublicRequestBurst),
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "tunneled mcp server name already in use").LogWarn(ctx, logger)
		}
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.CheckViolation {
			return nil, oops.E(oops.CodeBadRequest, err, "public rate limits out of range").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update tunneled mcp server").LogError(ctx, logger)
	}

	afterView := s.tunnelManager.serverView(ctx, s.logger, updated)
	if err := s.audit.LogTunneledMcpServerUpdate(ctx, dbtx, audit.LogTunneledMcpServerUpdateEvent{
		OrganizationID:                  authCtx.ActiveOrganizationID,
		ProjectID:                       *authCtx.ProjectID,
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:                authCtx.Email,
		ActorSlug:                       nil,
		TunneledMcpServerURN:            urn.NewTunneledMcpServer(updated.ID),
		TunneledMcpServerName:           updated.Name,
		TunneledMcpServerSnapshotBefore: beforeView,
		TunneledMcpServerSnapshotAfter:  afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log tunneled mcp server update").LogError(ctx, logger)
	}

	if err := authclientbackfill.SyncEMASources(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{updated.ID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "sync tunneled EMA reach").LogError(ctx, logger)
	}
	if err := authclientbackfill.SyncTunneledSource(ctx, dbtx, authCtx.ActiveOrganizationID, updated.ID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "sync tunneled source auth clients").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	if existing.AllowPublic && !updated.AllowPublic {
		s.revokeAnonymousSessions(ctx, logger, serverID)
	}

	return afterView, nil
}

// revokeAnonymousSessions drops all live anonymous MCP session state for a
// tunnel. Best-effort — the serve path re-checks consent on every request —
// but without it, re-enabling within the session TTL would resurrect old
// sessions. Detached from request cancellation, mirroring deleteRuntimeState.
func (s *Service) revokeAnonymousSessions(ctx context.Context, logger *slog.Logger, serverID uuid.UUID) {
	if s.redisClient == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := tunnelsessions.Purge(ctx, s.redisClient, serverID.String()); err != nil {
		logger.ErrorContext(ctx, "purge anonymous tunnel sessions", attr.SlogError(err), attr.SlogTunneledMCPServerID(serverID.String()))
	}
}

func (s *Service) RotateServerKey(ctx context.Context, payload *gen.RotateServerKeyPayload) (*gen.RotateTunneledMcpServerKeyResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))
	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, logger)
	}

	issuedKey, err := s.tunnelManager.issueKey()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate tunnel key").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	txRepo := repo.New(dbtx)
	existing, err := txRepo.GetServerByID(ctx, repo.GetServerByIDParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "tunneled mcp server not found").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get tunneled mcp server").LogError(ctx, logger)
	}

	beforeView := s.tunnelManager.serverView(ctx, s.logger, existing)
	rotated, err := txRepo.RotateServerKey(ctx, repo.RotateServerKeyParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
		KeyHash:   issuedKey.Hash,
		KeyPrefix: issuedKey.Prefix,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "rotate tunneled mcp server key").LogError(ctx, logger)
	}

	afterView := s.tunnelManager.serverViewWithoutRuntime(rotated)
	if err := s.audit.LogTunneledMcpServerRotate(ctx, dbtx, audit.LogTunneledMcpServerRotateEvent{
		OrganizationID:                  authCtx.ActiveOrganizationID,
		ProjectID:                       *authCtx.ProjectID,
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:                authCtx.Email,
		ActorSlug:                       nil,
		TunneledMcpServerURN:            urn.NewTunneledMcpServer(rotated.ID),
		TunneledMcpServerName:           rotated.Name,
		TunneledMcpServerSnapshotBefore: beforeView,
		TunneledMcpServerSnapshotAfter:  afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log tunneled mcp server key rotation").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	s.tunnelManager.deleteRuntimeState(ctx, logger, serverID)
	s.revokeAnonymousSessions(ctx, logger, serverID)

	return &gen.RotateTunneledMcpServerKeyResult{
		Server:    afterView,
		TunnelKey: issuedKey.Plaintext,
	}, nil
}

func (s *Service) DeleteServer(ctx context.Context, payload *gen.DeleteServerPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))
	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	txRepo := repo.New(dbtx)
	deleted, err := txRepo.DeleteServer(ctx, repo.DeleteServerParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return oops.E(oops.CodeUnexpected, err, "delete tunneled mcp server").LogError(ctx, logger)
	}

	// Retire the typed auth clients, server links and header copies derived
	// from the deleted source's credential headers. Nothing else does: the
	// headers stay on the tombstoned source, so only its liveness says they
	// are gone.
	if err := authclientbackfill.SyncEMASources(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{deleted.ID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync tunneled EMA reach").LogError(ctx, logger)
	}
	if err := authclientbackfill.SyncTunneledSource(ctx, dbtx, authCtx.ActiveOrganizationID, deleted.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync tunneled mcp server auth clients").LogError(ctx, logger)
	}

	if err := s.audit.LogTunneledMcpServerDelete(ctx, dbtx, audit.LogTunneledMcpServerDeleteEvent{
		OrganizationID:        authCtx.ActiveOrganizationID,
		ProjectID:             *authCtx.ProjectID,
		Actor:                 urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:      authCtx.Email,
		ActorSlug:             nil,
		TunneledMcpServerURN:  urn.NewTunneledMcpServer(deleted.ID),
		TunneledMcpServerName: deleted.Name,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log tunneled mcp server deletion").LogError(ctx, logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	s.tunnelManager.deleteRuntimeState(ctx, logger, serverID)
	s.revokeAnonymousSessions(ctx, logger, serverID)

	return nil
}

func effectiveTunneledMcpServerLimit(accountType string, configured pgtype.Int4) int64 {
	if configured.Valid {
		return int64(configured.Int32)
	}

	switch billing.Tier(strings.ToLower(strings.TrimSpace(accountType))) {
	case billing.TierPro:
		return 10
	case billing.TierEnterprise, billing.TierPayg:
		return 25
	default:
		return 0
	}
}

// requireTunnelRead lets a caller read a tunnel when they can read an MCP
// server served through it, so a role limited to that server shows its tunnel
// status on the server's page. A block on any of those servers refuses it. A
// tunnel no server uses needs read on every MCP server of the project.
func (s *Service) requireTunnelRead(ctx context.Context, projectID uuid.UUID, tunnelID uuid.UUID) error {
	fronting, err := mcpserversrepo.New(s.db).ListMCPServersByProjectID(ctx, mcpserversrepo.ListMCPServersByProjectIDParams{
		ProjectID:            projectID,
		RemoteMcpServerID:    uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		TunneledMcpServerID:  uuid.NullUUID{UUID: tunnelID, Valid: true},
		ToolsetID:            uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list mcp servers for tunnel").LogError(ctx, s.logger)
	}
	checks := make([]authz.Check, len(fronting))
	for i, server := range fronting {
		checks[i] = serveraccess.ReadCheck(projectID, server.ID, server.ToolsetID)
	}
	return s.authz.Require(ctx, serveraccess.BackendReadCheck(projectID, checks))
}
