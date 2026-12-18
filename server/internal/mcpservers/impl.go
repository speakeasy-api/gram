package mcpservers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/mcp_servers/server"
	gen "github.com/speakeasy-api/gram/server/gen/mcp_servers"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/environments/envattach"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/management/readmodel"
	"github.com/speakeasy-api/gram/server/internal/mcp/toolfilter"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tombstone"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/publicsecrets"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	tunneledmcprepo "github.com/speakeasy-api/gram/server/internal/tunneledmcp/repo"
	unproxiedmcprepo "github.com/speakeasy-api/gram/server/internal/unproxiedmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionbindings "github.com/speakeasy-api/gram/server/internal/usersessions/bindings"
	"github.com/speakeasy-api/gram/server/internal/usersessions/lifecycle"
	"github.com/speakeasy-api/gram/server/internal/usersessions/serverissuer"
	variationsrepo "github.com/speakeasy-api/gram/server/internal/variations/repo"
)

type Service struct {
	tracerProvider       trace.TracerProvider
	tracer               trace.Tracer
	logger               *slog.Logger
	db                   *pgxpool.Pool
	auth                 *auth.Auth
	authz                *authz.Engine
	audit                *audit.Logger
	temporalEnv          *tenv.Environment
	dispositionCache     *ToolDispositionCache
	pluginsGitHubEnabled bool
	assets               *assets.Service
	// revoker handles grants orphaned by DeleteMcpServer's issuer cascade.
	revoker                  *remotesessions.UpstreamRevoker
	networkAccessEligibility networkaccess.EligibilityChecker
	distributionAdmission    *admission.Guard
	publicationRequests      plugins.PublicationRequests
	hostedServers            HostedServerWriter

	// serverURL is the public Speakeasy origin that platform-domain MCP
	// endpoint URLs resolve under; nil omits those URLs.
	serverURL *url.URL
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
	temporalEnv *tenv.Environment,
	dispositionCache *ToolDispositionCache,
	pluginsGitHubEnabled bool,
	assetsService *assets.Service,
	revoker *remotesessions.UpstreamRevoker,
	networkAccessEligibility networkaccess.EligibilityChecker,
) *Service {
	logger = logger.With(attr.SlogComponent("mcpservers"))

	return &Service{
		tracerProvider:           tracerProvider,
		tracer:                   tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/mcpservers"),
		logger:                   logger,
		db:                       db,
		auth:                     auth.New(logger, db, sessions, authzEngine),
		authz:                    authzEngine,
		audit:                    auditLogger,
		temporalEnv:              temporalEnv,
		dispositionCache:         dispositionCache,
		pluginsGitHubEnabled:     pluginsGitHubEnabled,
		assets:                   assetsService,
		revoker:                  revoker,
		networkAccessEligibility: networkAccessEligibility,
		distributionAdmission:    admission.NewGuard(),
		publicationRequests:      plugins.PublicationRequests{Enabled: false},
		hostedServers:            nil,
		serverURL:                nil,
	}
}

func (s *Service) WithServerURL(serverURL *url.URL) *Service {
	s.serverURL = serverURL
	return s
}

func (s *Service) WithPublicationRequests(enabled bool) *Service {
	s.publicationRequests.Enabled = enabled
	return s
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

func (s *Service) CreateMcpServer(ctx context.Context, payload *gen.CreateMcpServerPayload) (*types.McpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	servers := authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID))
	if err := s.authz.Require(ctx, authz.Either(servers.Create(), servers.Write())); err != nil {
		return nil, err
	}
	creator, err := serveraccess.CreatorOf(ctx, s.authz, *authCtx.ProjectID, conv.PtrValOr(payload.CreatorConnects, false))
	if err != nil {
		return nil, err
	}
	// A server over an existing toolset shares the toolset's access, which
	// this call does not change.
	if creator.Connects && payload.ToolsetID != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "creator_connects can't be used for a server over an existing toolset; give Use on the toolset instead")
	}

	if payload.UserSessionIssuerID != nil {
		if err := authz.RefuseImpersonatedSession(ctx, "MCP server identity configuration"); err != nil {
			return nil, err
		}
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	name := strings.TrimSpace(payload.Name)
	if name == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "name must be non-empty").LogError(ctx, logger)
	}

	ids, err := parseServerIDs(serverIDStrings{
		EnvironmentID:         payload.EnvironmentID,
		UserSessionIssuerID:   payload.UserSessionIssuerID,
		RemoteMcpServerID:     payload.RemoteMcpServerID,
		TunneledMcpServerID:   payload.TunneledMcpServerID,
		ToolsetID:             payload.ToolsetID,
		UnproxiedMcpServerID:  payload.UnproxiedMcpServerID,
		ToolVariationsGroupID: payload.ToolVariationsGroupID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server").LogError(ctx, logger)
	}
	if err := validateServerBackendExclusivity(ids); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp server").LogError(ctx, logger)
	}
	if err := requireStaffForUnproxiedBackend(ctx, authCtx, ids.UnproxiedMcpServerID, logger); err != nil {
		return nil, err
	}
	if err := s.requireReadableEnvironment(ctx, *authCtx.ProjectID, ids.EnvironmentID, authz.Either(servers.Create(), servers.Write())); err != nil {
		return nil, err
	}
	if err := creator.RequireUnusedBackends(ctx, logger, s.db, s.authz, serveraccess.Backends{
		RemoteMCPServerID:    ids.RemoteMcpServerID,
		TunneledMCPServerID:  ids.TunneledMcpServerID,
		UnproxiedMCPServerID: ids.UnproxiedMcpServerID,
		ToolsetID:            ids.ToolsetID,
	}); err != nil {
		return nil, err
	}

	mode, err := networkaccess.ParseRequested(payload.NetworkAccessMode, networkaccess.Storage(networkaccess.ModePublicOnly))
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid network access mode").LogError(ctx, logger)
	}
	finalizeNetworkAccess, err := s.prepareNetworkAccessMode(ctx, authCtx.ActiveOrganizationID, mode, ids.UnproxiedMcpServerID.Valid)
	if err != nil {
		return nil, err
	}
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	if err := finalizeNetworkAccess.Finalize(ctx, dbtx); err != nil {
		return nil, fmt.Errorf("finalize network access admission: %w", err)
	}
	if err := verifyTunneledPublicConsent(ctx, dbtx, *authCtx.ProjectID, ids.TunneledMcpServerID, string(payload.Visibility)); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp server").LogWarn(ctx, logger)
	}

	server, err := createProjectMCPServerInTransaction(ctx, dbtx, s.audit, MCPServerTransactionInput{
		OrganizationID:        authCtx.ActiveOrganizationID,
		ProjectID:             *authCtx.ProjectID,
		ActorUserID:           authCtx.UserID,
		ActorEmail:            authCtx.Email,
		Name:                  name,
		Visibility:            string(payload.Visibility),
		NetworkAccessMode:     mode,
		EnvironmentID:         ids.EnvironmentID,
		UserSessionIssuerID:   ids.UserSessionIssuerID,
		RemoteMCPServerID:     ids.RemoteMcpServerID,
		TunneledMCPServerID:   ids.TunneledMcpServerID,
		ToolsetID:             ids.ToolsetID,
		UnproxiedMCPServerID:  ids.UnproxiedMcpServerID,
		ToolVariationsGroupID: ids.ToolVariationsGroupID,
	}, true)
	if err != nil {
		if errors.Is(err, errProviderSetupPending) {
			return nil, oops.E(oops.CodeInvalid, err, "%s", err).LogError(ctx, logger)
		}
		if errors.Is(err, serverissuer.ErrMissingOrganizationIssuer) {
			return nil, oops.E(oops.CodeInvalid, err, "%s", err).LogWarn(ctx, logger)
		}
		if errors.Is(err, ErrServerReferenceOutsideProject) {
			return nil, oops.E(oops.CodeInvalid, err, "invalid mcp server").LogError(ctx, logger)
		}
		if errors.Is(err, publicsecrets.ErrNotPublishable) {
			// The refusal is already an oops error; pass it through unchanged.
			return nil, err
		}
		if errors.Is(err, usersessionbindings.ErrNotFound) {
			return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "mcp server slug already in use").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "create mcp server").LogError(ctx, logger)
	}
	// A server over an existing toolset shares its identity, which the caller
	// already manages; a grant would make that access permanent.
	if !server.ToolsetID.Valid {
		if err := creator.Grant(ctx, dbtx, authz.MCPServerIDOf(server.ID)); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "grant creator access").LogError(ctx, logger)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}
	s.scheduleDefaultServerIcon(ctx, *authCtx.ProjectID, server.ID, ids)

	view, _ := s.buildMcpServerView(ctx, authCtx.ActiveOrganizationID, server)
	return view, nil
}

// DefaultServerIconSetter runs best-effort post-create icon discovery for
// remote-backed MCP servers.
type DefaultServerIconSetter interface {
	ScheduleDefaultRemoteServerIcon(ctx context.Context, projectID, mcpServerID, remoteMCPServerID uuid.UUID)
	SetDefaultRemoteServerIcon(ctx context.Context, projectID, mcpServerID, remoteMCPServerID uuid.UUID)
}

// defaultServerIconWait bounds how long a caller waits for an icon it needs
// in its own response.
const defaultServerIconWait = 5 * time.Second

// SetDefaultRemoteServerIcon is ScheduleDefaultRemoteServerIcon for a caller
// that shows the icon in its own response: it waits up to
// defaultServerIconWait for the icon to be stored. The fetch itself stays
// detached, so a slow fetch or a cancelled request still stores the icon.
func (s *Service) SetDefaultRemoteServerIcon(ctx context.Context, projectID, mcpServerID, remoteMCPServerID uuid.UUID) {
	if s == nil {
		return
	}
	done := s.startDefaultServerIcon(ctx, projectID, mcpServerID, remoteServerIconIDs(remoteMCPServerID))
	timer := time.NewTimer(defaultServerIconWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	case <-ctx.Done():
	}
}

func remoteServerIconIDs(remoteMCPServerID uuid.UUID) serverIDs {
	return serverIDs{
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: remoteMCPServerID, Valid: true},
		TunneledMcpServerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	}
}

// ScheduleDefaultRemoteServerIcon gives remote-MCP provisioning the same
// post-commit icon behavior as CreateMcpServer without exposing its transaction
// command or requiring the remote workflow to duplicate favicon logic.
func (s *Service) ScheduleDefaultRemoteServerIcon(ctx context.Context, projectID, mcpServerID, remoteMCPServerID uuid.UUID) {
	if s == nil {
		return
	}
	s.scheduleDefaultServerIcon(ctx, projectID, mcpServerID, serverIDs{
		EnvironmentID:         uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UserSessionIssuerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		RemoteMcpServerID:     uuid.NullUUID{UUID: remoteMCPServerID, Valid: true},
		TunneledMcpServerID:   uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolsetID:             uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		UnproxiedMcpServerID:  uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		ToolVariationsGroupID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
	})
}

// scheduleDefaultServerIcon starts best-effort icon discovery after the create
// transaction commits. It uses a detached bounded context so the request can
// complete without waiting for a vendor favicon.
func (s *Service) scheduleDefaultServerIcon(ctx context.Context, projectID, mcpServerID uuid.UUID, ids serverIDs) {
	s.startDefaultServerIcon(ctx, projectID, mcpServerID, ids)
}

// startDefaultServerIcon runs icon discovery detached and closes the returned
// channel when it finishes.
func (s *Service) startDefaultServerIcon(ctx context.Context, projectID, mcpServerID uuid.UUID, ids serverIDs) <-chan struct{} {
	done := make(chan struct{})
	// Unproxied servers are skipped: Speakeasy never connects to them, and
	// their host is often reachable only from the client's network.
	if !ids.RemoteMcpServerID.Valid {
		close(done)
		return done
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	logger := s.logger.With(attr.SlogProjectID(projectID.String()))
	go func() {
		defer close(done)
		defer cancel()
		s.setDefaultServerIcon(bgCtx, logger, projectID, mcpServerID, ids)
	}()
	return done
}

// setDefaultServerIcon fetches the vendor's favicon and sets it as the
// newly-created server's icon. Best-effort: any failure is logged and
// swallowed rather than surfaced, since a missing icon is cosmetic and must
// never fail the create call it's attached to.
func (s *Service) setDefaultServerIcon(ctx context.Context, logger *slog.Logger, projectID uuid.UUID, mcpServerID uuid.UUID, ids serverIDs) {
	var sourceURL string
	switch {
	case ids.RemoteMcpServerID.Valid:
		source, err := remotemcprepo.New(s.db).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{
			ID:        ids.RemoteMcpServerID.UUID,
			ProjectID: projectID,
		})
		if err != nil {
			logger.ErrorContext(ctx, "load remote mcp server for default icon", attr.SlogError(err))
			return
		}
		sourceURL = source.Url
	default:
		return
	}

	if isPendingProviderSetupURL(sourceURL) {
		// Setup replaces this temporary URL; skip outbound favicon discovery for it.
		return
	}

	vendorURL, err := url.Parse(sourceURL)
	if err != nil {
		logger.ErrorContext(ctx, "parse mcp server url for default icon", attr.SlogError(err))
		return
	}

	asset, err := s.assets.FetchImageAssetFromURL(ctx, vendorFaviconURL(vendorURL.Scheme, vendorURL.Host))
	if err != nil {
		// Some vendors only register a favicon against their registrable
		// domain, not the specific subdomain hosting the MCP endpoint (e.g.
		// mcp.figma.com has none, figma.com does) -- retry once against that
		// before giving up.
		if registrable, rErr := publicsuffix.EffectiveTLDPlusOne(vendorURL.Hostname()); rErr == nil && registrable != vendorURL.Host {
			asset, err = s.assets.FetchImageAssetFromURL(ctx, vendorFaviconURL(vendorURL.Scheme, registrable))
		}
	}
	if err != nil {
		logger.WarnContext(ctx, "fetch default favicon for mcp server", attr.SlogError(err))
		return
	}

	assetID, err := uuid.Parse(asset.ID)
	if err != nil {
		logger.ErrorContext(ctx, "parse default favicon asset id", attr.SlogError(err))
		return
	}

	// Writes mcp_metadata directly rather than through the mcpMetadata
	// service (which already imports this package, so importing it back here
	// would cycle) and skips its audit trail accordingly: this is a system
	// default, not a user-initiated edit. Uses the logo-only conditional
	// query rather than the general upsert: this runs on a detached
	// goroutine racing the create response, so a user could already be
	// saving Branding edits (or their own icon) by the time this lands, and
	// a full-record upsert would clobber them. pgx.ErrNoRows here just means
	// the row already had a logo (or a user edit raced ahead) -- not a
	// failure.
	if _, err := mcpmetadatarepo.New(s.db).SetDefaultLogoIfUnset(ctx, mcpmetadatarepo.SetDefaultLogoIfUnsetParams{
		McpServerID: mcpServerID,
		ProjectID:   projectID,
		LogoID:      uuid.NullUUID{UUID: assetID, Valid: true},
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		logger.ErrorContext(ctx, "save default favicon for mcp server", attr.SlogError(err))
	}
}

func vendorFaviconURL(scheme, host string) string {
	return fmt.Sprintf(
		"https://t0.gstatic.com/faviconV2?client=SOCIAL&type=FAVICON&fallback_opts=TYPE,SIZE,URL&url=%s&size=128",
		url.QueryEscape(scheme+"://"+host),
	)
}

func isCanonicalHostedWrapper(server repo.McpServer) bool {
	return server.ToolsetID.Valid && server.ToolsetID.UUID == server.ID
}

// requireServerWriteUnlocked rejects a caller lacking mcp:write on the server
// before the mutation transaction takes any FOR UPDATE locks, so an
// unauthorized member cannot contend server-lifecycle locks. It keys on a
// non-locking read; UpdateMcpServer/DeleteMcpServer re-check against the
// locked row, which is authoritative if the backing changes concurrently.
func (s *Service) requireServerWriteUnlocked(ctx context.Context, serverID uuid.UUID, projectID uuid.UUID, logger *slog.Logger) (repo.McpServer, error) {
	server, err := repo.New(s.db).GetMCPServerByIDAndProjectID(ctx, repo.GetMCPServerByIDAndProjectIDParams{
		ID:        serverID,
		ProjectID: projectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return repo.McpServer{}, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return repo.McpServer{}, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}

	if err := s.authz.Require(ctx, authz.MCPServer(serveraccess.ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(projectID)).Write()); err != nil {
		return repo.McpServer{}, err
	}
	return server, nil
}

func (s *Service) GetMcpServer(ctx context.Context, payload *gen.GetMcpServerPayload) (*types.McpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	idProvided := payload.ID != nil && *payload.ID != ""
	slugProvided := payload.Slug != nil && *payload.Slug != ""
	toolsetProvided := payload.ToolsetID != nil && *payload.ToolsetID != ""
	selectors := 0
	for _, provided := range []bool{idProvided, slugProvided, toolsetProvided} {
		if provided {
			selectors++
		}
	}
	if selectors != 1 {
		return nil, oops.E(oops.CodeBadRequest, nil, "exactly one of id, slug, or toolset_id is required").LogError(ctx, s.logger)
	}

	r := repo.New(s.db)

	var server repo.McpServer
	var err error
	if idProvided {
		serverID, parseErr := uuid.Parse(*payload.ID)
		if parseErr != nil {
			return nil, oops.E(oops.CodeBadRequest, parseErr, "invalid mcp server id").LogError(ctx, s.logger)
		}
		server, err = r.GetMCPServerByIDAndProjectID(ctx, repo.GetMCPServerByIDAndProjectIDParams{
			ID:        serverID,
			ProjectID: *authCtx.ProjectID,
		})
	} else if toolsetProvided {
		toolsetID, parseErr := uuid.Parse(*payload.ToolsetID)
		if parseErr != nil {
			return nil, oops.E(oops.CodeBadRequest, parseErr, "invalid toolset id").LogError(ctx, s.logger)
		}
		server, err = r.GetMCPServerByToolsetID(ctx, repo.GetMCPServerByToolsetIDParams{
			ToolsetID: toolsetID,
			ProjectID: *authCtx.ProjectID,
		})
	} else {
		server, err = r.GetMCPServerBySlug(ctx, repo.GetMCPServerBySlugParams{
			Slug:      conv.ToPGText(*payload.Slug),
			ProjectID: *authCtx.ProjectID,
		})
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogWarn(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.MCPServer(serveraccess.ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	view, endpointsResolved := s.buildMcpServerView(ctx, authCtx.ActiveOrganizationID, server)
	// The toolset selector exists to find a connectable address, so it fails closed.
	if toolsetProvided && !endpointsResolved {
		return nil, oops.E(oops.CodeUnexpected, nil, "resolve mcp server platform endpoint").LogError(ctx, s.logger, attr.SlogMcpServerID(server.ID.String()))
	}
	return view, nil
}

func (s *Service) ListToolFilters(ctx context.Context, payload *gen.ListToolFiltersPayload) (*types.ListToolFiltersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	idProvided := payload.ID != nil && *payload.ID != ""
	slugProvided := payload.Slug != nil && *payload.Slug != ""
	if !idProvided && !slugProvided {
		return nil, oops.E(oops.CodeBadRequest, nil, "id or slug is required").LogError(ctx, s.logger)
	}
	if idProvided && slugProvided {
		return nil, oops.E(oops.CodeBadRequest, nil, "id and slug are mutually exclusive").LogError(ctx, s.logger)
	}

	r := repo.New(s.db)

	var server repo.McpServer
	var err error
	if idProvided {
		serverID, parseErr := uuid.Parse(*payload.ID)
		if parseErr != nil {
			return nil, oops.E(oops.CodeBadRequest, parseErr, "invalid mcp server id").LogError(ctx, s.logger)
		}
		server, err = r.GetMCPServerByIDAndProjectID(ctx, repo.GetMCPServerByIDAndProjectIDParams{
			ID:        serverID,
			ProjectID: *authCtx.ProjectID,
		})
	} else {
		server, err = r.GetMCPServerBySlug(ctx, repo.GetMCPServerBySlugParams{
			Slug:      conv.ToPGText(*payload.Slug),
			ProjectID: *authCtx.ProjectID,
		})
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, s.logger)
	}

	if err := s.authz.Require(ctx, authz.MCPServer(serveraccess.ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	// Only toolset-backed servers expose a tool list to filter. Remote-backed
	// servers have no toolset tools here (their Tools tab is separate, future
	// work), so report filtering disabled with no scopes.
	if !server.ToolsetID.Valid {
		return toolfilter.BuildView(nil, nil, nil), nil
	}

	toolset, err := toolsetsrepo.New(s.db).GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{
		ID:        server.ToolsetID.UUID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server backing toolset not found").LogError(ctx, s.logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server backing toolset").LogError(ctx, s.logger)
	}

	// Resolution chain: the mcp_servers value takes precedence over the
	// toolset's own column.
	var mcpServerGroupID *uuid.UUID
	if server.ToolVariationsGroupID.Valid {
		mcpServerGroupID = &server.ToolVariationsGroupID.UUID
	}
	var toolsetGroupID *uuid.UUID
	if toolset.ToolVariationsGroupID.Valid {
		toolsetGroupID = &toolset.ToolVariationsGroupID.UUID
	}
	resolved := toolfilter.ResolveGroupID(mcpServerGroupID, toolsetGroupID)
	if resolved == nil {
		return toolfilter.BuildView(nil, nil, nil), nil
	}

	// DescribeToolset applies the resolved group's variation overrides to the
	// tools, so the derived effective tags match the runtime ?tags= result.
	described, err := mv.DescribeToolset(ctx, s.logger, s.db, mv.ProjectID(*authCtx.ProjectID), mv.ToolsetSlug(toolset.Slug), nil, resolved)
	if err != nil {
		return nil, err
	}

	groupName, err := mv.ToolVariationsGroupName(ctx, s.logger, s.db, *resolved, *authCtx.ProjectID)
	if err != nil {
		return nil, err
	}

	return toolfilter.BuildView(described.Tools, resolved, groupName), nil
}

func (s *Service) ListMcpServers(ctx context.Context, payload *gen.ListMcpServersPayload) (*gen.ListMcpServersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	remoteMcpServerID, err := conv.PtrToNullUUID(payload.RemoteMcpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid remote_mcp_server_id").LogError(ctx, logger)
	}
	tunneledMcpServerID, err := conv.PtrToNullUUID(payload.TunneledMcpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid tunneled_mcp_server_id").LogWarn(ctx, logger)
	}
	toolsetID, err := conv.PtrToNullUUID(payload.ToolsetID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid toolset_id").LogError(ctx, logger)
	}
	unproxiedMcpServerID, err := conv.PtrToNullUUID(payload.UnproxiedMcpServerID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid unproxied_mcp_server_id").LogError(ctx, logger)
	}
	if backendFilterCount(remoteMcpServerID, tunneledMcpServerID, toolsetID, unproxiedMcpServerID) > 1 {
		return nil, oops.E(oops.CodeInvalid, nil, "at most one of remote_mcp_server_id, tunneled_mcp_server_id, toolset_id, or unproxied_mcp_server_id may be provided").LogWarn(ctx, logger)
	}

	servers, err := readmodel.New(s.db).ListMCPServers(ctx, *authCtx.ProjectID, repo.ListMCPServersByProjectIDParams{
		ProjectID:            uuid.Nil,
		RemoteMcpServerID:    remoteMcpServerID,
		TunneledMcpServerID:  tunneledMcpServerID,
		ToolsetID:            toolsetID,
		UnproxiedMcpServerID: unproxiedMcpServerID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers").LogError(ctx, logger)
	}

	checks := make([]authz.Check, len(servers))
	for i, server := range servers {
		checks[i] = authz.MCPServer(serveraccess.ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Read()
	}
	decisions, err := s.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, err
	}
	allowed := make([]repo.McpServer, 0, len(servers))
	for i, server := range servers {
		if decisions.Each[i].Allowed {
			allowed = append(allowed, server)
		}
	}

	views := mv.BuildMcpServerListView(allowed)
	EnrichViews(ctx, logger, s.db, s.serverURL, authCtx.ActiveOrganizationID, allowed, views)

	return &gen.ListMcpServersResult{McpServers: views}, nil
}

func (s *Service) ListMcpServersForOrg(ctx context.Context, payload *gen.ListMcpServersForOrgPayload) (*gen.ListMcpServersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}

	logger := s.logger.With(attr.SlogOrganizationID(authCtx.ActiveOrganizationID))

	servers, err := readmodel.New(s.db).ListMCPServersForOrganization(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers for organization").LogError(ctx, logger)
	}

	views := mv.BuildMcpServerListView(servers)

	// org:read lists every server; only mcp:read readers get the server details.
	checks := make([]authz.Check, len(servers))
	for i, server := range servers {
		checks[i] = authz.MCPServer(serveraccess.ResourceID(server.ID, server.ToolsetID), authz.ProjectIDOf(server.ProjectID)).Read()
	}
	decisions, err := s.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, err
	}
	readable := make([]repo.McpServer, 0, len(servers))
	readableViews := make([]*types.McpServer, 0, len(servers))
	for i, server := range servers {
		if decisions.Each[i].Allowed {
			readable = append(readable, server)
			readableViews = append(readableViews, views[i])
			continue
		}
		// Setup readiness is a server detail, so organization readers without
		// mcp:read don't see it.
		views[i].SetupGuideCompletedAt = nil
	}
	EnrichViews(ctx, logger, s.db, s.serverURL, authCtx.ActiveOrganizationID, readable, readableViews)

	return &gen.ListMcpServersResult{McpServers: views}, nil
}

// ListPublicSecretServers lists the organization's public MCP servers that use
// stored secrets, for the organization setting that blocks them. Only
// organization admins may read it. It names no secrets: an admin may not read
// the projects' environments.
//
// The caller names the organization whose setting it is about to change. A
// session whose active organization has since changed is refused rather than
// answered for the other organization, so the confirmation can never describe
// a different organization than the one it changes.
func (s *Service) ListPublicSecretServers(ctx context.Context, payload *gen.ListPublicSecretServersPayload) (*gen.ListPublicSecretServersResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if payload.OrganizationID != authCtx.ActiveOrganizationID {
		return nil, oops.E(oops.CodeConflict, nil, "this page is for another organization than your session's. Reload the page and try again")
	}

	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}

	servers, err := publicsecrets.ListPublicServers(ctx, s.db, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list public MCP servers that use stored secrets").LogError(ctx, s.logger, attr.SlogOrganizationID(authCtx.ActiveOrganizationID))
	}

	views := make([]*gen.PublicSecretServer, 0, len(servers))
	for _, server := range servers {
		views = append(views, &gen.PublicSecretServer{
			ID:          server.ID.String(),
			Name:        server.Name,
			Slug:        conv.PtrEmpty(server.Slug),
			ProjectID:   server.ProjectID.String(),
			ProjectSlug: server.ProjectSlug,
			ProjectName: server.ProjectName,
		})
	}
	return &gen.ListPublicSecretServersResult{Servers: views}, nil
}

func (s *Service) UpdateMcpServer(ctx context.Context, payload *gen.UpdateMcpServerPayload) (*types.McpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}
	clearIssuer := payload.ClearUserSessionIssuer != nil && *payload.ClearUserSessionIssuer
	if clearIssuer && payload.UserSessionIssuerID != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "user_session_issuer_id and clear_user_session_issuer cannot be set together").LogWarn(ctx, logger)
	}

	ids, err := parseServerIDs(serverIDStrings{
		EnvironmentID:         payload.EnvironmentID,
		UserSessionIssuerID:   payload.UserSessionIssuerID,
		RemoteMcpServerID:     payload.RemoteMcpServerID,
		TunneledMcpServerID:   payload.TunneledMcpServerID,
		ToolsetID:             payload.ToolsetID,
		UnproxiedMcpServerID:  payload.UnproxiedMcpServerID,
		ToolVariationsGroupID: payload.ToolVariationsGroupID,
	})
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server").LogError(ctx, logger)
	}
	if err := validateServerBackendExclusivity(ids); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp server").LogError(ctx, logger)
	}

	unlocked, err := s.requireServerWriteUnlocked(ctx, serverID, *authCtx.ProjectID, logger)
	if err != nil {
		return nil, err
	}
	if payload.UserSessionIssuerID != nil || clearIssuer {
		if err := authz.RefuseImpersonatedSession(ctx, "MCP server identity configuration"); err != nil {
			return nil, err
		}
	}

	if isCanonicalHostedWrapper(unlocked) {
		return s.updateHostedServer(ctx, logger, authCtx.ActiveOrganizationID, unlocked, payload, ids)
	}
	if ids.ToolsetID.Valid && ids.ToolsetID.UUID == serverID {
		return nil, oops.E(oops.CodeInvalid, nil, "an MCP server cannot take over its toolset's hosted MCP identity").LogWarn(ctx, logger)
	}
	preflightMode, err := networkaccess.ParseRequested(payload.NetworkAccessMode, unlocked.NetworkAccessMode)
	if err != nil {
		if payload.NetworkAccessMode == nil {
			return nil, oops.E(oops.CodeUnexpected, err, "invalid stored network access mode").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeBadRequest, err, "invalid network access mode").LogError(ctx, logger)
	}
	finalizeNetworkAccess, err := s.prepareNetworkAccessMode(ctx, authCtx.ActiveOrganizationID, preflightMode, ids.UnproxiedMcpServerID.Valid)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	if err := finalizeNetworkAccess.Finalize(ctx, dbtx); err != nil {
		return nil, fmt.Errorf("finalize network access admission: %w", err)
	}
	if err := tombstone.LockPackageWrites(ctx, dbtx, *authCtx.ProjectID); err != nil {
		return nil, err //nolint:wrapcheck // oops errors pass through.
	}
	txRepo := repo.New(dbtx)
	if err := admission.LockProject(ctx, dbtx, *authCtx.ProjectID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock distribution admission").LogError(ctx, logger)
	}

	if payload.Visibility == VisibilityDisabled {
		if err := LockMCPServerVisibilityDependencies(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, serverID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock mcp server visibility dependencies").LogError(ctx, logger)
		}
	}
	// Both credential sources a backend switch moves this server between,
	// before the server lock, so the auth client sync below never waits on a
	// source lock in the opposite order to the source's own writers. The ids
	// come from the payload and from a read taken before the lock, so the
	// locked row is checked against them below.
	writtenSources := credentialSourcesOf(
		[]uuid.NullUUID{unlocked.RemoteMcpServerID, ids.RemoteMcpServerID},
		[]uuid.NullUUID{unlocked.TunneledMcpServerID, ids.TunneledMcpServerID},
	)
	if err := lockCredentialSources(ctx, dbtx, authCtx.ActiveOrganizationID, writtenSources); err != nil {
		if errors.Is(err, authclientbackfill.ErrSourceNotFound) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server backend not found").LogWarn(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock source for auth clients").LogError(ctx, logger)
	}
	if unlocked.RemoteMcpServerID != ids.RemoteMcpServerID ||
		unlocked.TunneledMcpServerID != ids.TunneledMcpServerID ||
		unlocked.ToolsetID != ids.ToolsetID ||
		unlocked.UnproxiedMcpServerID != ids.UnproxiedMcpServerID {
		// Take the tool-metadata advisory lock before the server row lock so
		// clearing stale tool metadata on a backend switch follows the same
		// advisory -> mcp_servers lock order as toolmetadata and tooldisposition.
		if err := txRepo.LockMCPServerToolMetadataWrite(ctx, serverID.String()); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock tool metadata for write").LogError(ctx, logger)
		}
	}
	existing, err := txRepo.LockMCPServerByIDAndProjectID(ctx, repo.LockMCPServerByIDAndProjectIDParams{
		ID:        serverID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}

	if isCanonicalHostedWrapper(existing) {
		return nil, oops.E(oops.CodeConflict, nil, "mcp server changed concurrently; retry the update").LogWarn(ctx, logger)
	}
	if existing.RemoteMcpServerID != unlocked.RemoteMcpServerID ||
		existing.TunneledMcpServerID != unlocked.TunneledMcpServerID ||
		existing.ToolsetID != unlocked.ToolsetID ||
		existing.UnproxiedMcpServerID != unlocked.UnproxiedMcpServerID {
		return nil, oops.E(oops.CodeConflict, nil, "mcp server backend changed concurrently; retry the update").LogWarn(ctx, logger)
	}
	// Authorization keys on the row as it exists, not the backing the payload
	// may switch it to.
	if err := s.authz.Require(ctx, authz.MCPServer(serveraccess.ResourceID(existing.ID, existing.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	// Only gate on staff when the unproxied backend reference is actually
	// changing: a non-staff project member with write access must still be
	// able to manage (rename, re-publish, delete) a server staff already
	// attached to an unproxied backend.
	if ids.UnproxiedMcpServerID != existing.UnproxiedMcpServerID {
		if err := requireStaffForUnproxiedBackend(ctx, authCtx, ids.UnproxiedMcpServerID, logger); err != nil {
			return nil, err
		}
	}
	// A bound environment's values reach whatever backend the server runs, so
	// pointing a server that keeps its environment at a different backend is
	// as much a new selection as choosing a different environment.
	backendChanged := ids.RemoteMcpServerID != existing.RemoteMcpServerID ||
		ids.TunneledMcpServerID != existing.TunneledMcpServerID ||
		ids.ToolsetID != existing.ToolsetID ||
		ids.UnproxiedMcpServerID != existing.UnproxiedMcpServerID
	if ids.EnvironmentID != existing.EnvironmentID || backendChanged {
		targetWrite := authz.MCPServer(serveraccess.ResourceID(existing.ID, existing.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()
		if err := s.requireReadableEnvironment(ctx, *authCtx.ProjectID, ids.EnvironmentID, targetWrite); err != nil {
			return nil, err
		}
	}
	// Managing one server is not a way into a backend another server uses.
	if backendChanged {
		creator, err := serveraccess.ManagerOf(ctx, s.authz, *authCtx.ProjectID)
		if err != nil {
			return nil, err
		}
		if err := creator.RequireUnusedBackends(ctx, logger, dbtx, s.authz, serveraccess.Backends{
			RemoteMCPServerID:    changedBackend(existing.RemoteMcpServerID, ids.RemoteMcpServerID),
			TunneledMCPServerID:  changedBackend(existing.TunneledMcpServerID, ids.TunneledMcpServerID),
			UnproxiedMCPServerID: changedBackend(existing.UnproxiedMcpServerID, ids.UnproxiedMcpServerID),
			ToolsetID:            changedBackend(existing.ToolsetID, ids.ToolsetID),
		}); err != nil {
			return nil, err
		}
	}

	mode, err := networkaccess.ParseRequested(payload.NetworkAccessMode, existing.NetworkAccessMode)
	if err != nil {
		if payload.NetworkAccessMode == nil {
			return nil, oops.E(oops.CodeUnexpected, err, "invalid stored network access mode").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeBadRequest, err, "invalid network access mode").LogError(ctx, logger)
	}
	if mode != preflightMode {
		return nil, oops.E(oops.CodeConflict, nil, "mcp server network access mode changed concurrently; retry the update")
	}

	if err := verifyServerReferenceOwnership(ctx, dbtx, *authCtx.ProjectID, ids); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp server").LogError(ctx, logger)
	}
	// The organization may block public servers that use stored secrets. A
	// public server moved onto a different toolset is checked like a new one.
	if payload.Visibility == VisibilityPublic && ids.ToolsetID.Valid && (existing.Visibility != VisibilityPublic || ids.ToolsetID != existing.ToolsetID) {
		if err := publicsecrets.CheckPublishable(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, ids.ToolsetID.UUID); err != nil {
			return nil, err //nolint:wrapcheck // oops errors pass through.
		}
	}
	// The same holds for a server over a remote MCP server, whose stored
	// credential headers it sends upstream.
	if payload.Visibility == VisibilityPublic && ids.RemoteMcpServerID.Valid && (existing.Visibility != VisibilityPublic || ids.RemoteMcpServerID != existing.RemoteMcpServerID) {
		if err := publicsecrets.CheckRemotePublishable(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, ids.RemoteMcpServerID.UUID); err != nil {
			return nil, err //nolint:wrapcheck // oops errors pass through.
		}
	}
	if payload.Visibility != VisibilityDisabled && (backendChanged || existing.Visibility == VisibilityDisabled) {
		proposedURL := ""
		if ids.RemoteMcpServerID.Valid {
			remote, remoteErr := remotemcprepo.New(dbtx).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{ID: ids.RemoteMcpServerID.UUID, ProjectID: *authCtx.ProjectID})
			if remoteErr != nil {
				return nil, oops.E(oops.CodeUnexpected, remoteErr, "resolve proposed remote MCP target").LogError(ctx, logger)
			}
			proposedURL = remote.Url
			if isPendingProviderSetupURL(proposedURL) {
				return nil, oops.E(oops.CodeInvalid, errProviderSetupPending, "%s", errProviderSetupPending).LogError(ctx, logger)
			}
		}
		if err := s.checkDistributionAdmission(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, serverID, proposedURL, backendChanged); err != nil {
			return nil, err
		}
	}

	if err := verifyMetaMcpBackendUniqueness(ctx, dbtx, *authCtx.ProjectID, serverID, existing, ids, logger); err != nil {
		return nil, err
	}

	// A nil name leaves the existing one; a given name must not be blank.
	if payload.Name != nil && strings.TrimSpace(*payload.Name) == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "name must be non-empty").LogError(ctx, logger)
	}

	// NULL leaves the stored issuer untouched (the update query COALESCEs).
	// A backend switch onto remote/tunneled from a backend that never carried
	// one (toolset, unproxied) takes the organization's MCP sign-in, and is
	// refused when the organization has none or several. A server whose
	// issuer was detached keeps none.
	issuerID := ids.UserSessionIssuerID
	switchesOntoSignIn := ((ids.RemoteMcpServerID.Valid && ids.RemoteMcpServerID != existing.RemoteMcpServerID) || (ids.TunneledMcpServerID.Valid && ids.TunneledMcpServerID != existing.TunneledMcpServerID)) && !existing.UserSessionIssuerID.Valid
	if !clearIssuer && !issuerID.Valid && switchesOntoSignIn {
		defaultID, err := serverissuer.OrganizationDefault(ctx, dbtx, authCtx.ActiveOrganizationID)
		if errors.Is(err, serverissuer.ErrMissingOrganizationIssuer) {
			return nil, oops.E(oops.CodeInvalid, err, "%s", err).LogWarn(ctx, logger)
		}
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve default mcp server issuer").LogError(ctx, logger)
		}
		issuerID = uuid.NullUUID{UUID: defaultID, Valid: true}
	}
	if clearIssuer && existing.UserSessionIssuerID.Valid {
		if err := lifecycle.GuardServerIssuerEMABindings(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, existing.UserSessionIssuerID.UUID); err != nil {
			return nil, err //nolint:wrapcheck // oops errors pass through.
		}
	}
	switch {
	case clearIssuer:
	case issuerID.Valid:
		if _, err := usersessionbindings.ValidateAndLock(ctx, dbtx, issuerID.UUID, *authCtx.ProjectID, authCtx.ActiveOrganizationID); err != nil {
			if errors.Is(err, usersessionbindings.ErrNotFound) {
				return nil, oops.E(oops.CodeNotFound, err, "MCP sign-in not found").LogError(ctx, logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "validate inbound session issuer").LogError(ctx, logger)
		}
	}

	lifecycleInput := LifecycleUpdateInput{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		ActorUserID:            authCtx.UserID,
		ActorEmail:             authCtx.Email,
		ServerID:               serverID,
		Name:                   payload.Name,
		Visibility:             string(payload.Visibility),
		NetworkAccessMode:      networkAccessModeUpdate(payload.NetworkAccessMode, mode),
		EnvironmentID:          ids.EnvironmentID,
		UserSessionIssuerID:    issuerID,
		ClearUserSessionIssuer: clearIssuer,
		RemoteMcpServerID:      ids.RemoteMcpServerID,
		TunneledMcpServerID:    ids.TunneledMcpServerID,
		ToolsetID:              ids.ToolsetID,
		UnproxiedMcpServerID:   ids.UnproxiedMcpServerID,
		ToolVariationsGroupID:  ids.ToolVariationsGroupID,
	}
	var clearedRootDomainIDs []uuid.UUID
	var updated repo.McpServer
	if payload.Visibility == VisibilityDisabled {
		visibilityResult, updateErr := UpdateMCPServerVisibilityInTransaction(ctx, dbtx, s.audit, existing, lifecycleInput)
		updated, clearedRootDomainIDs, err = visibilityResult.Server, visibilityResult.ClearedRootDomainIDs, updateErr
	} else {
		updated, err = UpdateMCPServerLifecycleInTransaction(ctx, dbtx, s.audit, existing, lifecycleInput)
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "mcp server slug already in use").LogError(ctx, logger)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update mcp server").LogError(ctx, logger)
	}
	if configwrite.Refusal(ctx) != nil && changesPluginServerEntry(existing, updated) {
		carried, err := pluginsrepo.New(dbtx).HasPluginMembershipForMCPServer(ctx, pluginsrepo.HasPluginMembershipForMCPServerParams{
			ProjectID: *authCtx.ProjectID, McpServerID: serverID,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "check server plugin membership").LogError(ctx, logger)
		}
		if carried {
			if err := configwrite.Require(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID); err != nil {
				return nil, err //nolint:wrapcheck // oops errors pass through.
			}
		}
	}
	if err := authclientbackfill.SyncEMAServers(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{updated.ID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "sync EMA server reach").LogError(ctx, logger)
	}
	if updated.RemoteMcpServerID != existing.RemoteMcpServerID || updated.TunneledMcpServerID != existing.TunneledMcpServerID {
		if err := syncCredentialSources(ctx, dbtx, authCtx.ActiveOrganizationID, writtenSources); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "sync source auth clients").LogError(ctx, logger)
		}
		// The sources only name their own servers, so a server that has just
		// left one is reached through itself: its outbound OAuth and EMA
		// clients must stop carrying the headers of the source it left.
		if err := authclientbackfill.SyncServerDerivedCopies(ctx, dbtx, authCtx.ActiveOrganizationID, updated.ID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "sync mcp server auth client headers").LogError(ctx, logger)
		}
	}
	reboundBackend := updated.RemoteMcpServerID != existing.RemoteMcpServerID ||
		updated.TunneledMcpServerID != existing.TunneledMcpServerID ||
		updated.ToolsetID != existing.ToolsetID ||
		updated.UnproxiedMcpServerID != existing.UnproxiedMcpServerID
	if reboundBackend {
		// Stored tool metadata and dispositions describe the previous backend's
		// tool inventory; retire them so calls against the newly bound backend
		// re-discover fresh annotations rather than authorizing against stale ones.
		beforeTools, err := listToolMetadataViews(ctx, txRepo, updated.ID, *authCtx.ProjectID, logger)
		if err != nil {
			return nil, err
		}
		if len(beforeTools) > 0 {
			if _, err := txRepo.SetMCPServerToolMetadata(ctx, repo.SetMCPServerToolMetadataParams{
				PreserveUnlisted: false,
				Tools:            []byte("[]"),
				ProjectID:        *authCtx.ProjectID,
				McpServerID:      updated.ID,
			}); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "clear tool metadata on backend change").LogError(ctx, logger)
			}
			if err := s.logToolMetadataChange(ctx, dbtx, authCtx, updated, beforeTools, []*types.ToolMetadata{}); err != nil {
				return nil, oops.E(oops.CodeUnexpected, err, "log tool metadata clear on backend change").LogError(ctx, logger)
			}
		}
	}
	// Check against the post-update row (not the payload): the update query
	// COALESCEs unset backend references, so this is the only state that
	// reliably says whether the server is now tunneled + public.
	if err := verifyTunneledPublicConsent(ctx, dbtx, *authCtx.ProjectID, updated.TunneledMcpServerID, updated.Visibility); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp server").LogWarn(ctx, logger)
	}

	// A server that was just enabled is publishable if it already has an
	// endpoint — attach it to the Default plugin so it reaches the
	// auto-published marketplace. This is the counterpart to
	// mcpendpoints.CreateMcpEndpoint's attach-on-first-endpoint, which skips
	// servers still disabled at endpoint-creation time (the dashboard's
	// remote MCP flow pre-stages an endpoint while the server is parked
	// disabled for auth configuration, so enabling is what completes
	// publishability there).
	attached, pluginCreated := false, false
	if existing.Visibility == VisibilityDisabled && updated.Visibility != VisibilityDisabled {
		attached, pluginCreated, err = s.attachToDefaultPlugin(ctx, dbtx, authCtx, updated)
		if err != nil {
			return nil, err
		}
	}

	if err := s.publicationRequests.Project(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "enqueue MCP server publication").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}
	if reboundBackend {
		s.invalidateDispositionCache(ctx, *authCtx.ProjectID, serverID, logger)
	}
	if ids.UserSessionIssuerID.Valid {
		remotesessions.BestEffortRestampMCPServerRemoteSessionIssuers(ctx, logger, s.db, authCtx.ActiveOrganizationID, *authCtx.ProjectID, []uuid.UUID{ids.UserSessionIssuerID.UUID})
		refreshed, refreshErr := repo.New(s.db).GetMCPServerByIDAndProjectID(ctx, repo.GetMCPServerByIDAndProjectIDParams{
			ID:        serverID,
			ProjectID: *authCtx.ProjectID,
		})
		if refreshErr != nil {
			logger.ErrorContext(ctx, "reload MCP server after issuer sync", attr.SlogError(refreshErr))
		} else {
			updated = refreshed
		}
	} else {
		// Refresh the stamp for other servers if this server left their issuer.
		var detached []uuid.UUID
		if clearIssuer && existing.UserSessionIssuerID.Valid {
			detached = []uuid.UUID{existing.UserSessionIssuerID.UUID}
		}
		remotesessions.BestEffortRestampMCPServerRemoteSessionIssuers(ctx, logger, s.db, authCtx.ActiveOrganizationID, *authCtx.ProjectID, detached)
	}
	afterView, _ := s.buildMcpServerView(ctx, authCtx.ActiveOrganizationID, updated)

	// A live server's mode, name or visibility can change generated package
	// bytes; let the existing publisher coalesce and fingerprint unchanged ones.
	if authz.RefuseImpersonatedSession(ctx, "plugin publishing") == nil && (attached || existing.Visibility != VisibilityDisabled) {
		connected, connectionErr := pluginsrepo.New(s.db).HasPluginGithubConnectionForProject(ctx, *authCtx.ProjectID)
		if connectionErr != nil {
			logger.WarnContext(ctx, "check marketplace connection after MCP update", attr.SlogError(connectionErr))
		} else {
			s.triggerPluginPublish(ctx, authCtx, attached || connected, pluginCreated)
		}
	}
	if err := s.reconcileMcpServerCustomDomains(ctx, clearedRootDomainIDs); err != nil {
		return nil, err
	}

	return afterView, nil
}

// changesPluginServerEntry compares the locked rows so a no-op payload or a
// change confined to runtime configuration does not require marketplace access.
func changesPluginServerEntry(before, after repo.McpServer) bool {
	if before.Visibility == VisibilityDisabled && after.Visibility == VisibilityDisabled {
		return false
	}
	return before.Name != after.Name || before.Slug != after.Slug ||
		before.Visibility != after.Visibility || before.NetworkAccessMode != after.NetworkAccessMode ||
		before.UserSessionIssuerID.Valid != after.UserSessionIssuerID.Valid ||
		before.RemoteMcpServerID != after.RemoteMcpServerID || before.TunneledMcpServerID != after.TunneledMcpServerID ||
		before.ToolsetID != after.ToolsetID || before.UnproxiedMcpServerID != after.UnproxiedMcpServerID
}

// attachToDefaultPlugin adds a just-enabled mcp_server to the project's
// Default plugin so it's included in the auto-published marketplace without
// a human visiting the Plugins page. Mirrors AddPluginServer's own
// publishability check: a server with no live endpoint isn't publishable and
// is skipped (mcpendpoints.CreateMcpEndpoint attaches it later when it gets
// its first endpoint while enabled). Already-attached servers are an
// idempotent no-op. Returns attached=true when the server is now a member of
// the Default plugin (so a publish is worth enqueuing) and pluginCreated=true
// if this call lazily created that plugin (project predates the feature) —
// callers should enqueue the publish for it, but only after their own
// transaction commits, since this runs pre-commit and the DB writes could
// still roll back.
func (s *Service) attachToDefaultPlugin(ctx context.Context, dbtx pgx.Tx, authCtx *contextvalues.AuthContext, server repo.McpServer) (bool, bool, error) {
	endpoints, err := mcpendpointsrepo.New(dbtx).ListMCPEndpointsByMCPServerID(ctx, mcpendpointsrepo.ListMCPEndpointsByMCPServerIDParams{
		ProjectID:   *authCtx.ProjectID,
		McpServerID: server.ID,
	})
	if err != nil {
		return false, false, oops.E(oops.CodeUnexpected, err, "list mcp server endpoints").LogError(ctx, s.logger)
	}
	if len(endpoints) == 0 {
		return false, false, nil
	}

	admissionCtx, err := admission.AdministratorWriteContext(ctx, s.authz, authCtx.ActiveOrganizationID)
	if err != nil {
		return false, false, oops.E(oops.CodeUnavailable, err, "distribution approval could not be verified safely").LogError(ctx, s.logger)
	}
	if err := s.distributionAdmission.CheckProspectiveDefaultAttachment(admissionCtx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, server.ID); err != nil {
		if errors.Is(err, admission.ErrApprovalRequired) {
			return false, false, oops.E(oops.CodeConflict, err, "direct-remote distribution is not admitted")
		}
		return false, false, oops.E(oops.CodeUnexpected, err, "check direct-remote distribution admission").LogError(ctx, s.logger)
	}

	// Role plugins are checked by the same guard inside the attachment, so the
	// administrator's write must be marked there too.
	outcome, err := plugins.AttachToDefaultAndRolePluginsAuditedWithOutcome(admissionCtx, dbtx, s.audit, authCtx, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		McpServerID:    uuid.NullUUID{UUID: server.ID, Valid: true},
		DisplayName:    ServerDisplayName(server),
	}, s.distributionAdmission)
	if err != nil {
		if errors.Is(err, admission.ErrApprovalRequired) {
			return false, false, oops.E(oops.CodeConflict, err, "direct-remote distribution is not admitted")
		}
		return false, false, oops.E(oops.CodeUnexpected, err, "attach mcp server to default plugin").LogError(ctx, s.logger)
	}

	return outcome.Attached, outcome.PluginCreated, nil
}

// triggerPluginPublish enqueues the marketplace publish for the project whose
// Default plugin membership just changed. attached is false when the mutation
// could not have changed generated plugin output (a Meta-MCP endpoint, a
// non-MCP toolset, a disabled or endpointless server): those paths must not
// enqueue at all, since a project with no GitHub connection yet treats any
// publish as its first and would get a marketplace repo it has no packages
// for.
func (s *Service) triggerPluginPublish(ctx context.Context, authCtx *contextvalues.AuthContext, attached, pluginCreated bool) {
	if !attached || !s.pluginsGitHubEnabled || authz.RefuseImpersonatedSession(ctx, "plugin publishing") != nil {
		return
	}

	background.TriggerPluginPublish(ctx, s.temporalEnv, s.logger, *authCtx.ProjectID, authCtx.UserID, pluginCreated)
}

func networkAccessModeUpdate(requested *types.NetworkAccessMode, mode networkaccess.Mode) *networkaccess.Mode {
	if requested == nil {
		return nil
	}
	return &mode
}

func (s *Service) prepareNetworkAccessMode(ctx context.Context, organizationID string, mode networkaccess.Mode, unproxied bool) (networkaccess.AdmissionFinalizer, error) {
	if mode.IsPublicOnly() {
		return networkaccess.NewAdmissionFinalizer(func(context.Context, pgx.Tx) error { return nil }), nil
	}
	if unproxied {
		return networkaccess.AdmissionFinalizer{}, oops.E(oops.CodeInvalid, nil, "unproxied MCP servers support only public_only network access")
	}
	if s.networkAccessEligibility == nil {
		return networkaccess.AdmissionFinalizer{}, oops.E(oops.CodeForbidden, nil, "private network access is not enabled for this organization")
	}
	finalize, err := s.networkAccessEligibility.PrepareNetworkAccess(ctx, networkaccess.EligibilityInput{OrganizationID: organizationID, Mode: mode})
	if err != nil {
		return networkaccess.AdmissionFinalizer{}, oops.E(oops.CodeForbidden, err, "private network access is not enabled for this organization")
	}
	return networkaccess.NewAdmissionFinalizer(func(ctx context.Context, tx pgx.Tx) error {
		if err := finalize.Finalize(ctx, tx); err != nil {
			return oops.E(oops.CodeForbidden, err, "private network access is not enabled for this organization")
		}
		return nil
	}), nil
}

// ServerDisplayName derives a default plugin-server display name from an
// mcp_server, preferring its name, then slug, then id.
func ServerDisplayName(server repo.McpServer) string {
	if name := conv.FromPGText[string](server.Name); name != nil && *name != "" {
		return *name
	}
	if slug := conv.FromPGText[string](server.Slug); slug != nil && *slug != "" {
		return *slug
	}
	return server.ID.String()
}

func (s *Service) DeleteMcpServer(ctx context.Context, payload *gen.DeleteMcpServerPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}

	preexisting, err := s.requireServerWriteUnlocked(ctx, serverID, *authCtx.ProjectID, logger)
	if err != nil {
		return err
	}
	if isCanonicalHostedWrapper(preexisting) {
		return s.deleteHostedServer(ctx, preexisting.ID)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if err := authclientbackfill.LockEMAWriterScope(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock EMA writer scope").LogError(ctx, logger)
	}

	// The auth client sync after the tombstone locks the server's credential
	// source, and a source's own writers lock it before touching its servers.
	// Taking it here, before the server lock, keeps every path's lock order
	// source-then-server. The ids come from a read taken before the lock, so
	// the tombstoned row is checked against them below.
	deletedSources := credentialSourcesOf(
		[]uuid.NullUUID{preexisting.RemoteMcpServerID},
		[]uuid.NullUUID{preexisting.TunneledMcpServerID},
	)
	if err := lockCredentialSources(ctx, dbtx, authCtx.ActiveOrganizationID, deletedSources); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock source for auth clients").LogError(ctx, logger)
	}

	lockedServer, err := tombstone.Lock(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, serverID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "lock mcp server").LogError(ctx, logger)
	}
	if lockedServer.Server.RemoteMcpServerID != preexisting.RemoteMcpServerID || lockedServer.Server.TunneledMcpServerID != preexisting.TunneledMcpServerID {
		return oops.E(oops.CodeConflict, nil, "mcp server backend changed concurrently; retry the deletion").LogWarn(ctx, logger)
	}
	if isCanonicalHostedWrapper(lockedServer.Server) {
		return oops.E(oops.CodeConflict, nil, "mcp server changed concurrently; retry the deletion").LogWarn(ctx, logger)
	}
	if err := s.authz.Require(ctx, authz.MCPServer(serveraccess.ResourceID(lockedServer.Server.ID, lockedServer.Server.ToolsetID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return err
	}

	tombstoned, err := tombstone.Tombstone(ctx, dbtx, s.audit, lockedServer, tombstone.Input{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ActorUserID:    authCtx.UserID,
		ActorEmail:     authCtx.Email,
		ActorSystem:    "",
		TracerProvider: s.tracerProvider,
		Logger:         logger,
	})
	if err != nil {
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
			return shareable
		}
		return oops.E(oops.CodeUnexpected, err, "delete mcp server").LogError(ctx, logger)
	}
	deleted := tombstoned.Server

	// Remote- and tunneled-backed servers own the issuer minted with them.
	// An issuer may also be referenced by another server or toolset, so only
	// cascade once this deletion leaves it without an active owner.
	var orphanCreds []remotesessions.RevokedCredentials
	if deleted.UserSessionIssuerID.Valid {
		orphanCreds, err = lifecycle.ReleaseUnownedIssuer(ctx, dbtx, logger, s.revoker, s.audit, lifecycle.ReleaseActor{
			Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
			DisplayName: authCtx.Email,
		}, authCtx.ActiveOrganizationID, *authCtx.ProjectID, deleted.UserSessionIssuerID.UUID)
		if err != nil {
			return err //nolint:wrapcheck // oops errors pass through.
		}
	}

	// After the issuer cascade above, so this path takes the user session
	// issuer row ahead of the header copy rows, as an identity commit does.
	if err := syncCredentialSources(ctx, dbtx, authCtx.ActiveOrganizationID, deletedSources); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync source auth clients").LogError(ctx, logger)
	}
	// The deleted server's own outbound OAuth and EMA clients may have been
	// the only ones on its source, or may now serve another source's servers
	// alone: either way their header copies are re-decided from itself.
	if err := authclientbackfill.SyncEMAServers(ctx, dbtx, authCtx.ActiveOrganizationID, []uuid.UUID{deleted.ID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync EMA server reach").LogError(ctx, logger)
	}
	if err := authclientbackfill.SyncServerDerivedCopies(ctx, dbtx, authCtx.ActiveOrganizationID, deleted.ID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "sync mcp server auth client headers").LogError(ctx, logger)
	}
	// The deleted server's associations, and any the cascaded issuer served,
	// go with it, and so do the typed links derived from them.
	if err := upstreamclients.ReconcileInLockedTransaction(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, nil); err != nil {
		return oops.E(oops.CodeUnexpected, err, "prune deleted server outbound clients").LogError(ctx, logger)
	}

	if err := s.audit.LogMcpServerDelete(ctx, dbtx, audit.LogMcpServerDeleteEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		McpServerURN:     urn.NewMcpServer(deleted.ID),
		McpServerName:    conv.FromPGTextOrEmpty[string](deleted.Name),
		McpServerSlug:    conv.FromPGTextOrEmpty[string](deleted.Slug),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log mcp server deletion").LogError(ctx, logger)
	}

	if err := s.publicationRequests.Project(ctx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "enqueue MCP server publication").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}
	// Restamps the denormalized issuer column of servers left on the shared
	// issuer after commit, like every client binding writer, and lets one left
	// alone there pick up its bindings.
	var releasedIssuers []uuid.UUID
	if deleted.UserSessionIssuerID.Valid {
		releasedIssuers = []uuid.UUID{deleted.UserSessionIssuerID.UUID}
	}
	remotesessions.BestEffortRestampMCPServerRemoteSessionIssuers(ctx, logger, s.db, authCtx.ActiveOrganizationID, *authCtx.ProjectID, releasedIssuers)
	if tombstoned.DetachedPluginServers > 0 {
		connected, connectionErr := pluginsrepo.New(s.db).HasPluginGithubConnectionForProject(ctx, *authCtx.ProjectID)
		if connectionErr != nil {
			logger.WarnContext(ctx, "check marketplace connection after MCP deletion", attr.SlogError(connectionErr))
		} else {
			s.triggerPluginPublish(ctx, authCtx, connected, false)
		}
	}

	// Post-commit, best-effort: RFC 7009 for the orphaned grants.
	s.revoker.RevokeAllDetached(ctx, orphanCreds)

	resultsCleaner := background.TemporalRiskPolicyResultsCleaner{TemporalEnv: s.temporalEnv, Logger: logger}
	resultsCleaner.CleanAll(ctx, *authCtx.ProjectID, tombstoned.DeletedRiskPolicies)

	if err := s.reconcileMcpServerCustomDomains(ctx, tombstone.RootDomainIDs(lockedServer.RootEndpoints)); err != nil {
		return err
	}

	return nil
}

func (s *Service) reconcileMcpServerCustomDomains(ctx context.Context, customDomainIDs []uuid.UUID) error {
	if s.temporalEnv == nil {
		return nil
	}
	var reconcileErrors []error
	for _, customDomainID := range customDomainIDs {
		_, err := (&background.CustomDomainRegistrationClient{TemporalEnv: s.temporalEnv}).ExecuteCustomDomainReconcile(ctx, customDomainID)
		if err != nil {
			reconcileErrors = append(reconcileErrors, oops.E(oops.CodeUnexpected, err, "start custom domain reconciliation").LogError(ctx, s.logger))
		}
	}
	return errors.Join(reconcileErrors...)
}

// serverIDs bundles the optional UUID references on the mcp_servers
// create/update payloads so they can be passed around without a long
// positional argument list.
type serverIDs struct {
	EnvironmentID         uuid.NullUUID
	UserSessionIssuerID   uuid.NullUUID
	RemoteMcpServerID     uuid.NullUUID
	TunneledMcpServerID   uuid.NullUUID
	ToolsetID             uuid.NullUUID
	UnproxiedMcpServerID  uuid.NullUUID
	ToolVariationsGroupID uuid.NullUUID
}

// serverIDStrings bundles the optional UUID payload fields shared by the
// create/update forms, as raw strings straight off the wire, so
// parseServerIDs takes one labeled argument instead of a positional run of
// same-typed *string parameters.
type serverIDStrings struct {
	EnvironmentID         *string
	UserSessionIssuerID   *string
	RemoteMcpServerID     *string
	TunneledMcpServerID   *string
	ToolsetID             *string
	UnproxiedMcpServerID  *string
	ToolVariationsGroupID *string
}

// parseServerIDs parses the optional UUID payload fields into a
// serverIDs struct. Any malformed UUID surfaces with a field-specific error.
func parseServerIDs(in serverIDStrings) (serverIDs, error) {
	var (
		ids serverIDs
		err error
	)

	if ids.EnvironmentID, err = conv.PtrToNullUUID(in.EnvironmentID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid environment_id: %w", err)
	}
	if ids.UserSessionIssuerID, err = conv.PtrToNullUUID(in.UserSessionIssuerID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid user_session_issuer_id: %w", err)
	}
	if ids.RemoteMcpServerID, err = conv.PtrToNullUUID(in.RemoteMcpServerID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid remote_mcp_server_id: %w", err)
	}
	if ids.TunneledMcpServerID, err = conv.PtrToNullUUID(in.TunneledMcpServerID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid tunneled_mcp_server_id: %w", err)
	}
	if ids.ToolsetID, err = conv.PtrToNullUUID(in.ToolsetID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid toolset_id: %w", err)
	}
	if ids.UnproxiedMcpServerID, err = conv.PtrToNullUUID(in.UnproxiedMcpServerID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid unproxied_mcp_server_id: %w", err)
	}
	if ids.ToolVariationsGroupID, err = conv.PtrToNullUUID(in.ToolVariationsGroupID); err != nil {
		return serverIDs{}, fmt.Errorf("invalid tool_variations_group_id: %w", err)
	}

	return ids, nil
}

func validateServerBackendExclusivity(ids serverIDs) error {
	if backendFilterCount(ids.RemoteMcpServerID, ids.TunneledMcpServerID, ids.ToolsetID, ids.UnproxiedMcpServerID) != 1 {
		return fmt.Errorf("exactly one of remote_mcp_server_id, tunneled_mcp_server_id, toolset_id, or unproxied_mcp_server_id must be provided")
	}
	return nil
}

// verifyTunneledPublicConsent enforces the double opt-in for anonymous public
// serving of tunneled backends: an mcp_server may only take public visibility
// when the tunneled source's owner has set allow_public. Runs inside the
// create/update transaction against the authoritative post-write state so no
// payload permutation can slip a public tunneled server past the check.
func verifyTunneledPublicConsent(ctx context.Context, dbtx pgx.Tx, projectID uuid.UUID, tunneledMcpServerID uuid.NullUUID, visibility string) error {
	if !tunneledMcpServerID.Valid || visibility != VisibilityPublic {
		return nil
	}
	source, err := tunneledmcprepo.New(dbtx).GetServerByID(ctx, tunneledmcprepo.GetServerByIDParams{
		ID:        tunneledMcpServerID.UUID,
		ProjectID: projectID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("tunneled_mcp_server_id does not reference a resource in this project")
	}
	if err != nil {
		return fmt.Errorf("check tunneled mcp server public consent: %w", err)
	}
	if !source.AllowPublic {
		return fmt.Errorf("tunneled MCP servers cannot be public until the tunnel source enables public serving")
	}
	return nil
}

// verifyMetaMcpBackendUniqueness rejects repointing a server onto a backend a
// co-member of one of its meta MCP servers already fronts, the state
// metamcp.AddMetaMcpMember refuses at attach time. Running after the server
// lock leaves nowhere to also take the meta lock without inverting that path's
// meta-then-server order, so a simultaneous attach can still slip past.
func verifyMetaMcpBackendUniqueness(
	ctx context.Context,
	dbtx pgx.Tx,
	projectID uuid.UUID,
	serverID uuid.UUID,
	existing repo.McpServer,
	ids serverIDs,
	logger *slog.Logger,
) error {
	if ids.RemoteMcpServerID == existing.RemoteMcpServerID &&
		ids.TunneledMcpServerID == existing.TunneledMcpServerID &&
		ids.ToolsetID == existing.ToolsetID &&
		ids.UnproxiedMcpServerID == existing.UnproxiedMcpServerID {
		return nil
	}

	metaName, err := metamcprepo.New(dbtx).FindMetaMCPSiblingSharingBackend(ctx, metamcprepo.FindMetaMCPSiblingSharingBackendParams{
		McpServerID:          serverID,
		ProjectID:            projectID,
		RemoteMcpServerID:    ids.RemoteMcpServerID,
		TunneledMcpServerID:  ids.TunneledMcpServerID,
		ToolsetID:            ids.ToolsetID,
		UnproxiedMcpServerID: ids.UnproxiedMcpServerID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "check meta mcp members sharing a backend").LogError(ctx, logger)
	default:
		return oops.E(oops.CodeConflict, nil, "another member of meta mcp server %q already fronts this backend", metaName).LogError(ctx, logger)
	}
}

func backendFilterCount(ids ...uuid.NullUUID) int {
	count := 0
	for _, id := range ids {
		if id.Valid {
			count++
		}
	}
	return count
}

// requireStaffForUnproxiedBackend rejects attaching an mcp_servers row to an
// unproxied backend unless the caller is Speakeasy staff. Unproxied MCP
// servers are a staff-curated catalog (see unproxiedmcp.CreateServer); without
// this check, any project member could wrap an existing unproxied_mcp_servers
// row in their own mcp_servers entry and distribute it, bypassing the
// staff-only restriction on that catalog.
func requireStaffForUnproxiedBackend(ctx context.Context, authCtx *contextvalues.AuthContext, unproxiedMcpServerID uuid.NullUUID, logger *slog.Logger) error {
	if !unproxiedMcpServerID.Valid {
		return nil
	}

	return access.RequireStaffForUnproxiedMcp(ctx, authCtx, "attached", logger)
}

// requireReadableEnvironment authorizes attaching an environment to an MCP
// server: enforced RBAC, target write access, and environment:read on the
// environment.
func (s *Service) requireReadableEnvironment(ctx context.Context, projectID uuid.UUID, environmentID uuid.NullUUID, targetWrite ...authz.Check) error {
	if !environmentID.Valid {
		return nil
	}
	_, err := envattach.Authorize(ctx, s.logger, s.authz, s.db, projectID, toolconfig.ID(environmentID.UUID), targetWrite...)
	return err
}

// verifyServerReferenceOwnership checks that every non-null referenced
// resource belongs to the caller's project. The raw FK constraints only
// enforce existence, not tenancy, so this closes a cross-project leak.
//
// Each check delegates to the owning package's project-scoped Get*ByID query
// and treats sql.ErrNoRows as "not in this project", matching the pattern used
// elsewhere in the codebase (e.g. toolsets -> environments).
func verifyServerReferenceOwnership(
	ctx context.Context,
	dbtx pgx.Tx,
	projectID uuid.UUID,
	ids serverIDs,
) error {
	if ids.EnvironmentID.Valid {
		if _, err := environmentsrepo.New(dbtx).GetEnvironmentByID(ctx, environmentsrepo.GetEnvironmentByIDParams{
			ID:        ids.EnvironmentID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: environment_id does not reference a resource in this project", ErrServerReferenceOutsideProject)
			}
			return fmt.Errorf("check environment ownership: %w", err)
		}
	}

	if ids.RemoteMcpServerID.Valid {
		if _, err := remotemcprepo.New(dbtx).GetServerByID(ctx, remotemcprepo.GetServerByIDParams{
			ID:        ids.RemoteMcpServerID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: remote_mcp_server_id does not reference a resource in this project", ErrServerReferenceOutsideProject)
			}
			return fmt.Errorf("check remote mcp server ownership: %w", err)
		}
	}

	if ids.TunneledMcpServerID.Valid {
		if _, err := tunneledmcprepo.New(dbtx).GetServerByID(ctx, tunneledmcprepo.GetServerByIDParams{
			ID:        ids.TunneledMcpServerID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: tunneled_mcp_server_id does not reference a resource in this project", ErrServerReferenceOutsideProject)
			}
			return fmt.Errorf("check tunneled mcp server ownership: %w", err)
		}
	}

	if ids.ToolsetID.Valid {
		if _, err := toolsetsrepo.New(dbtx).GetToolsetByIDAndProject(ctx, toolsetsrepo.GetToolsetByIDAndProjectParams{
			ID:        ids.ToolsetID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: toolset_id does not reference a resource in this project", ErrServerReferenceOutsideProject)
			}
			return fmt.Errorf("check toolset ownership: %w", err)
		}
	}

	if ids.UnproxiedMcpServerID.Valid {
		if _, err := unproxiedmcprepo.New(dbtx).GetServerByID(ctx, unproxiedmcprepo.GetServerByIDParams{
			ID:        ids.UnproxiedMcpServerID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: unproxied_mcp_server_id does not reference a resource in this project", ErrServerReferenceOutsideProject)
			}
			return fmt.Errorf("check unproxied mcp server ownership: %w", err)
		}
	}

	if ids.ToolVariationsGroupID.Valid {
		if _, err := variationsrepo.New(dbtx).GetToolVariationsGroupByID(ctx, variationsrepo.GetToolVariationsGroupByIDParams{
			ID:        ids.ToolVariationsGroupID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: tool_variations_group_id does not reference a resource in this project", ErrServerReferenceOutsideProject)
			}
			return fmt.Errorf("check tool variations group ownership: %w", err)
		}
	}

	return nil
}

func changedBackend(current, next uuid.NullUUID) uuid.NullUUID {
	if next == current {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}
	}
	return next
}
