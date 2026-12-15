package mcpendpoints

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/mcp_endpoints/server"
	gen "github.com/speakeasy-api/gram/server/gen/mcp_endpoints"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	customdomainsrepo "github.com/speakeasy-api/gram/server/internal/customdomains/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/tombstone"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	metamcprepo "github.com/speakeasy-api/gram/server/internal/metamcp/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	networkingressrepo "github.com/speakeasy-api/gram/server/internal/networkingress/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type Service struct {
	tracer                trace.Tracer
	logger                *slog.Logger
	db                    *pgxpool.Pool
	auth                  *auth.Auth
	authz                 *authz.Engine
	audit                 *audit.Logger
	temporalEnv           *tenv.Environment
	pluginsGitHubEnabled  bool
	distributionAdmission *admission.Guard
	publicationRequests   plugins.PublicationRequests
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
	pluginsGitHubEnabled bool,
) *Service {
	logger = logger.With(attr.SlogComponent("mcpendpoints"))

	return &Service{
		tracer:                tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/mcpendpoints"),
		logger:                logger,
		db:                    db,
		auth:                  auth.New(logger, db, sessions, authzEngine),
		authz:                 authzEngine,
		audit:                 auditLogger,
		temporalEnv:           temporalEnv,
		pluginsGitHubEnabled:  pluginsGitHubEnabled,
		distributionAdmission: admission.NewGuard(),
		publicationRequests:   plugins.PublicationRequests{Enabled: false},
	}
}

func (s *Service) WithPublicationRequests(enabled bool) *Service {
	s.publicationRequests.Enabled = enabled
	return s
}

func (s *Service) WithDistributionAdmission(guard *admission.Guard) *Service {
	if s != nil {
		s.distributionAdmission = guard
	}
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

func (s *Service) CreateMcpEndpoint(ctx context.Context, payload *gen.CreateMcpEndpointPayload) (*types.McpEndpoint, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil || authCtx.OrganizationSlug == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	customDomainID, err := conv.PtrToNullUUID(payload.CustomDomainID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid custom_domain_id").LogError(ctx, logger)
	}

	mcpServerID, metaMcpServerID, err := s.parseEndpointBackendIDs(ctx, logger, payload.McpServerID, payload.MetaMcpServerID)
	if err != nil {
		return nil, err
	}

	// Like updates, a hosted endpoint create checks mcp:write on its server instead of the project, and so does one
	// by a caller who manages only the server or gateway.
	authorized, err := s.requireEndpointCreateWrite(ctx, s.db, logger, authCtx, mcpServerID, metaMcpServerID)
	if err != nil {
		return nil, err
	}
	if authorized.ServerOnly && customDomainID.Valid {
		return nil, oops.E(oops.CodeForbidden, nil, "a custom-domain address needs Manage on every MCP server in the project").LogWarn(ctx, logger)
	}

	slug := string(payload.Slug)

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if err := ValidateSlugOwnership(ctx, dbtx, slug, customDomainID, authCtx.ActiveOrganizationID, authCtx.OrganizationSlug); err != nil {
		return nil, slugOwnershipOopsError(ctx, logger, err)
	}

	txRepo := repo.New(dbtx)
	if err := lockEndpointMutationScope(ctx, dbtx, authCtx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock endpoint mutation scope").LogError(ctx, logger)
	}
	if mcpServerID.Valid {
		if err := lockHostedToolset(ctx, dbtx, *authCtx.ProjectID, mcpServerID.UUID); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock hosted toolset").LogError(ctx, logger)
		}
	}

	// Match the deletion and update paths' lock order — custom domains before
	// backend rows — so a create racing a backend deletion cannot deadlock:
	// the insert's FK share on the domain row must not be requested while
	// this transaction already holds the backend row a deleter is waiting on.
	if err := lockCustomDomainsForOrganization(ctx, dbtx, authCtx.ActiveOrganizationID, uniqueIDs(customDomainID)); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeInvalid, err, "custom_domain_id does not reference a live custom domain").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock custom domain").LogError(ctx, logger)
	}

	// Lock the backend row before validating and inserting. Backend deletion
	// tombstones the backend and cascades a soft delete over its endpoints in
	// one transaction, so an unlocked create could validate a live backend,
	// then insert after that cascade commits, leaving a live endpoint pointing
	// at a tombstoned backend.
	var mcpServer mcpserversrepo.McpServer
	if mcpServerID.Valid {
		mcpServer, err = mcpserversrepo.New(dbtx).LockMCPServerByIDAndProjectID(ctx, mcpserversrepo.LockMCPServerByIDAndProjectIDParams{
			ID:        mcpServerID.UUID,
			ProjectID: *authCtx.ProjectID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, oops.E(oops.CodeInvalid, err, "mcp_server_id does not reference a resource in this project").LogError(ctx, logger)
			}
			return nil, oops.E(oops.CodeUnexpected, err, "lock mcp server").LogError(ctx, logger)
		}
	}
	if err := s.lockMetaMcpServers(ctx, dbtx, authCtx, uniqueIDs(metaMcpServerID), metaMcpServerID); err != nil {
		return nil, err
	}

	if err := verifyEndpointReferenceOwnership(ctx, dbtx, *authCtx.ProjectID, authCtx.ActiveOrganizationID, mcpServerID, metaMcpServerID, customDomainID); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp endpoint").LogError(ctx, logger)
	}
	hosted := mcpServerID.Valid && isCanonicalHosted(mcpServer)
	if hosted != authorized.Hosted || (authorized.ServerOnly && mcpServerID.Valid && serveraccess.ResourceID(mcpServer.ID, mcpServer.ToolsetID).String() != authorized.Server) {
		return nil, oops.E(oops.CodeConflict, nil, "mcp server changed while creating its endpoint").LogWarn(ctx, logger)
	}
	if hosted {
		if err := checkHostedNewAddress(ctx, dbtx, logger, authCtx, mcpServer, slug, customDomainID); err != nil {
			return nil, err
		}
	}

	if err := LockSlugScope(ctx, dbtx, customDomainID, slug); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock mcp endpoint slug scope").LogError(ctx, logger)
	}
	available, err := CheckSlugAvailable(ctx, dbtx, SlugAvailabilityCheck{
		ProjectID:                *authCtx.ProjectID,
		Slug:                     slug,
		CustomDomainID:           customDomainID,
		OrganizationID:           authCtx.ActiveOrganizationID,
		SkipDomainOwnershipCheck: false,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check mcp endpoint slug availability").LogError(ctx, logger)
	}
	if !available {
		return nil, oops.E(oops.CodeConflict, nil, "mcp endpoint slug already exists for this domain").LogError(ctx, logger)
	}

	if err := requireEndpointPackageWrite(ctx, dbtx, authCtx, []uuid.NullUUID{mcpServerID}, metaMcpServerID); err != nil {
		return nil, err
	}
	created, err := txRepo.CreateMCPEndpoint(ctx, repo.CreateMCPEndpointParams{
		ProjectID:       *authCtx.ProjectID,
		CustomDomainID:  customDomainID,
		McpServerID:     mcpServerID,
		MetaMcpServerID: metaMcpServerID,
		Slug:            slug,
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "mcp endpoint slug already exists for this domain").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "create mcp endpoint").LogError(ctx, logger)
	}

	if err := s.audit.LogMcpEndpointCreate(ctx, dbtx, audit.LogMcpEndpointCreateEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		McpEndpointURN:   urn.NewMcpEndpoint(created.ID),
		Slug:             created.Slug,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log mcp endpoint creation").LogError(ctx, logger)
	}

	// Meta-MCP-backed endpoints never participate in default-plugin attachment
	// or marketplace publishing; that flow is exclusive to generic MCP servers.
	attached, pluginCreated := false, false
	if mcpServerID.Valid && !authorized.ServerOnly && mcpServer.Visibility != mcpservers.VisibilityDisabled {
		admissionCtx, err := admission.AdministratorWriteContext(ctx, s.authz, authCtx.ActiveOrganizationID)
		if err != nil {
			return nil, oops.E(oops.CodeUnavailable, err, "distribution approval could not be verified safely").LogError(ctx, logger)
		}
		if err := s.distributionAdmission.CheckProspectiveDefaultAttachment(admissionCtx, dbtx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, mcpServerID.UUID); err != nil {
			if errors.Is(err, admission.ErrApprovalRequired) {
				return nil, oops.E(oops.CodeConflict, err, "direct-remote distribution is not admitted")
			}
			return nil, oops.E(oops.CodeUnexpected, err, "check direct-remote distribution admission").LogError(ctx, logger)
		}
		// Role plugins are checked by the same guard inside the attachment, so
		// the administrator's write must be marked there too.
		attached, pluginCreated, err = s.attachToDefaultPlugin(admissionCtx, dbtx, authCtx, mcpServer)
		if err != nil {
			return nil, err
		}
	}

	if err := s.requestPublicationForMCPMembership(ctx, dbtx, authCtx, []uuid.NullUUID{mcpServerID}, metaMcpServerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "enqueue endpoint publication").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	s.triggerPluginPublish(ctx, authCtx, attached, pluginCreated)
	if !attached {
		s.publishForMCPMembership(ctx, authCtx, []uuid.NullUUID{mcpServerID}, metaMcpServerID)
	}

	return mv.BuildMcpEndpointView(created), nil
}

// attachToDefaultPlugin adds an mcp_server to the project's Default plugin
// the first time it gets a usable endpoint (this is what AddPluginServer's
// own publishability check requires), so it's included in the
// auto-published marketplace without a human visiting the Plugins page.
// The caller supplies the locked, enabled server row. Already-attached servers
// are an idempotent no-op (e.g. a second endpoint). Returns pluginCreated=true
// if this call lazily created the Default plugin (project predates this feature).
// callers should enqueue an initial publish for it, but only after their
// own transaction commits, since this runs pre-commit and the DB writes
// could still roll back.
func (s *Service) attachToDefaultPlugin(ctx context.Context, dbtx pgx.Tx, authCtx *contextvalues.AuthContext, server mcpserversrepo.McpServer) (bool, bool, error) {
	outcome, err := plugins.AttachToDefaultAndRolePluginsAuditedWithOutcome(ctx, dbtx, s.audit, authCtx, plugins.AttachToDefaultPluginParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		ToolsetID:      uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		McpServerID:    uuid.NullUUID{UUID: server.ID, Valid: true},
		DisplayName:    mcpservers.ServerDisplayName(server),
	}, s.distributionAdmission)
	if err != nil {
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

func (s *Service) GetMcpEndpoint(ctx context.Context, payload *gen.GetMcpEndpointPayload) (*types.McpEndpoint, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	hasID := payload.ID != nil && *payload.ID != ""
	hasSlug := payload.Slug != nil && *payload.Slug != ""

	if hasID == hasSlug {
		return nil, oops.E(oops.CodeInvalid, nil, "provide exactly one of id or slug").LogError(ctx, s.logger)
	}

	if hasID && payload.CustomDomainID != nil {
		return nil, oops.E(oops.CodeInvalid, nil, "custom_domain_id cannot be combined with id").LogError(ctx, s.logger)
	}

	txRepo := repo.New(s.db)

	if hasID {
		endpointID, err := uuid.Parse(*payload.ID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp endpoint id").LogError(ctx, s.logger)
		}

		row, err := txRepo.GetMCPEndpointByID(ctx, repo.GetMCPEndpointByIDParams{
			ID:        endpointID,
			ProjectID: *authCtx.ProjectID,
		})
		return s.readableEndpointView(ctx, *authCtx.ProjectID, row, err)
	}

	customDomainID, err := conv.PtrToNullUUID(payload.CustomDomainID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid custom_domain_id").LogError(ctx, s.logger)
	}

	row, err := txRepo.GetMCPEndpointByProjectAndCustomDomainAndSlug(ctx, repo.GetMCPEndpointByProjectAndCustomDomainAndSlugParams{
		ProjectID:      *authCtx.ProjectID,
		Slug:           string(*payload.Slug),
		CustomDomainID: customDomainID,
	})
	return s.readableEndpointView(ctx, *authCtx.ProjectID, row, err)
}

// readableEndpointView answers one endpoint lookup with the same rule the
// endpoint list filters by: read on its server or gateway. Only callers who
// can read every server learn that an endpoint does not exist.
func (s *Service) readableEndpointView(ctx context.Context, projectID uuid.UUID, row repo.McpEndpoint, err error) (*types.McpEndpoint, error) {
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if err := s.authz.Require(ctx, authz.MCPServers(authz.ProjectIDOf(projectID)).Read()); err != nil {
			return nil, err
		}
		return nil, oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, s.logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp endpoint").LogError(ctx, s.logger)
	}
	checks, err := s.endpointReadChecks(ctx, projectID, []repo.McpEndpoint{row})
	if err != nil {
		return nil, err
	}
	if err := s.authz.Require(ctx, checks...); err != nil {
		return nil, err
	}
	return mv.BuildMcpEndpointView(row), nil
}

func (s *Service) ListMcpEndpoints(ctx context.Context, payload *gen.ListMcpEndpointsPayload) (*gen.ListMcpEndpointsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	project := authz.ProjectIDOf(*authCtx.ProjectID)

	r := repo.New(s.db)

	hasServerFilter := payload.McpServerID != nil && *payload.McpServerID != ""
	hasMetaFilter := payload.MetaMcpServerID != nil && *payload.MetaMcpServerID != ""
	if hasServerFilter && hasMetaFilter {
		return nil, oops.E(oops.CodeInvalid, nil, "provide at most one of mcp_server_id or meta_mcp_server_id").LogError(ctx, s.logger)
	}

	if hasServerFilter {
		serverID, err := uuid.Parse(*payload.McpServerID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp_server_id").LogError(ctx, s.logger)
		}

		// A role limited to some servers reads their addresses too, so the
		// check names the server rather than every server of the project. An
		// unknown id asks for read on every server, so the answer does not
		// reveal whether the server exists in another project.
		server, err := mcpserversrepo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
			ID:        serverID,
			ProjectID: *authCtx.ProjectID,
		})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			if err := s.authz.Require(ctx, authz.MCPServers(project).Read()); err != nil {
				return nil, err
			}
			return &gen.ListMcpEndpointsResult{McpEndpoints: []*types.McpEndpoint{}}, nil
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, s.logger)
		}
		if err := s.authz.Require(ctx, serveraccess.ReadCheck(*authCtx.ProjectID, server.ID, server.ToolsetID)); err != nil {
			return nil, err
		}

		rows, err := r.ListMCPEndpointsByMCPServerID(ctx, repo.ListMCPEndpointsByMCPServerIDParams{
			ProjectID:   *authCtx.ProjectID,
			McpServerID: serverID,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list mcp endpoints by server").LogError(ctx, s.logger)
		}

		return &gen.ListMcpEndpointsResult{McpEndpoints: mv.BuildMcpEndpointListView(rows)}, nil
	}

	if hasMetaFilter {
		metaID, err := uuid.Parse(*payload.MetaMcpServerID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid meta_mcp_server_id").LogError(ctx, s.logger)
		}

		if err := s.authz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(metaID), project).Read()); err != nil {
			return nil, err
		}

		rows, err := r.ListMCPEndpointsByMetaMCPServerID(ctx, repo.ListMCPEndpointsByMetaMCPServerIDParams{
			ProjectID:       *authCtx.ProjectID,
			MetaMcpServerID: metaID,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list mcp endpoints by meta server").LogError(ctx, s.logger)
		}

		return &gen.ListMcpEndpointsResult{McpEndpoints: mv.BuildMcpEndpointListView(rows)}, nil
	}

	rows, err := r.ListMCPEndpointsByProject(ctx, *authCtx.ProjectID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp endpoints").LogError(ctx, s.logger)
	}
	allowed, err := s.readableEndpoints(ctx, *authCtx.ProjectID, rows)
	if err != nil {
		return nil, err
	}

	return &gen.ListMcpEndpointsResult{McpEndpoints: mv.BuildMcpEndpointListView(allowed)}, nil
}

// endpointReadChecks is the read check for each endpoint: read on its server
// or gateway, or on every server when it has neither.
func (s *Service) endpointReadChecks(ctx context.Context, projectID uuid.UUID, rows []repo.McpEndpoint) ([]authz.Check, error) {
	project := authz.ProjectIDOf(projectID)

	serverIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		if row.McpServerID.Valid {
			serverIDs = append(serverIDs, row.McpServerID.UUID)
		}
	}
	serverByID := make(map[uuid.UUID]mcpserversrepo.McpServer, len(serverIDs))
	if len(serverIDs) > 0 {
		servers, err := mcpserversrepo.New(s.db).ListMCPServersByIDsAndProjectID(ctx, mcpserversrepo.ListMCPServersByIDsAndProjectIDParams{
			Ids:       serverIDs,
			ProjectID: projectID,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers").LogError(ctx, s.logger)
		}
		for _, server := range servers {
			serverByID[server.ID] = server
		}
	}

	checks := make([]authz.Check, len(rows))
	for i, row := range rows {
		server, found := serverByID[row.McpServerID.UUID]
		switch {
		case row.McpServerID.Valid && found:
			checks[i] = serveraccess.ReadCheck(projectID, server.ID, server.ToolsetID)
		case !row.McpServerID.Valid && row.MetaMcpServerID.Valid:
			checks[i] = authz.MCPServer(authz.MCPServerIDOf(row.MetaMcpServerID.UUID), project).Read()
		default:
			checks[i] = authz.MCPServers(project).Read()
		}
	}
	return checks, nil
}

// readableEndpoints keeps the endpoints whose owner the caller can read, with
// one check per endpoint in a single authz batch. An endpoint whose owner the
// project no longer holds, or that has no owner, needs read on every server.
func (s *Service) readableEndpoints(ctx context.Context, projectID uuid.UUID, rows []repo.McpEndpoint) ([]repo.McpEndpoint, error) {
	if len(rows) == 0 {
		return rows, nil
	}
	checks, err := s.endpointReadChecks(ctx, projectID, rows)
	if err != nil {
		return nil, err
	}
	decisions, err := s.authz.Decide(ctx, checks...)
	if err != nil {
		return nil, err
	}
	allowed := make([]repo.McpEndpoint, 0, len(rows))
	for i, row := range rows {
		if decisions.Each[i].Allowed {
			allowed = append(allowed, row)
		}
	}
	return allowed, nil
}

func (s *Service) UpdateMcpEndpoint(ctx context.Context, payload *gen.UpdateMcpEndpointPayload) (*types.McpEndpoint, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil || authCtx.OrganizationSlug == "" {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))
	requireProjectWrite := func() error {
		return s.authz.Require(ctx, authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write())
	}

	endpointID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid mcp endpoint id").LogError(ctx, logger)
	}

	customDomainID, err := conv.PtrToNullUUID(payload.CustomDomainID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid custom_domain_id").LogError(ctx, logger)
	}

	mcpServerID, metaMcpServerID, err := s.parseEndpointBackendIDs(ctx, logger, payload.McpServerID, payload.MetaMcpServerID)
	if err != nil {
		return nil, err
	}

	slug := string(payload.Slug)
	preexisting, err := repo.New(s.db).GetMCPEndpointByID(ctx, repo.GetMCPEndpointByIDParams{
		ID:        endpointID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if authErr := requireProjectWrite(); authErr != nil {
				return nil, authErr
			}
			return nil, oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp endpoint").LogError(ctx, logger)
	}
	// A hosted endpoint update checks mcp:write on its server instead of the project.
	if preexisting.McpServerID.Valid {
		server, err := mcpserversrepo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: preexisting.McpServerID.UUID, ProjectID: *authCtx.ProjectID})
		switch {
		case err == nil && server.ToolsetID.Valid && server.ToolsetID.UUID == server.ID && mcpServerID.Valid && mcpServerID.UUID == server.ID:
			return s.updateHostedEndpoint(ctx, logger, authCtx, preexisting, customDomainID, slug)
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeUnexpected, err, "get endpoint backing server").LogError(ctx, logger)
		}
	}
	if err := s.requireEndpointWrite(ctx, s.db, logger, *authCtx.ProjectID,
		[]uuid.NullUUID{preexisting.CustomDomainID, customDomainID},
		[]endpointOwner{{server: preexisting.McpServerID, gateway: preexisting.MetaMcpServerID}, {server: mcpServerID, gateway: metaMcpServerID}},
	); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	if err := lockEndpointMutationScope(ctx, dbtx, authCtx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock endpoint mutation scope").LogError(ctx, logger)
	}

	domainIDs := uniqueIDs(preexisting.CustomDomainID, customDomainID)
	if err := lockCustomDomainsForOrganization(ctx, dbtx, authCtx.ActiveOrganizationID, domainIDs); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeInvalid, err, "custom_domain_id does not reference a live custom domain").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "lock custom domains").LogError(ctx, logger)
	}

	existing, err := txRepo.LockMCPEndpointByID(ctx, repo.LockMCPEndpointByIDParams{
		ID:        endpointID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "get mcp endpoint").LogError(ctx, logger)
	}
	if endpointMoved(existing, preexisting) {
		return nil, oops.E(oops.CodeConflict, nil, "mcp endpoint changed concurrently; retry the request").LogError(ctx, logger)
	}
	// An unchanged address keeps its slug, so an endpoint created before the prefix rule can still be saved.
	if slug != existing.Slug || customDomainID != existing.CustomDomainID {
		if err := ValidateSlugOwnership(ctx, dbtx, slug, customDomainID, authCtx.ActiveOrganizationID, authCtx.OrganizationSlug); err != nil {
			return nil, slugOwnershipOopsError(ctx, logger, err)
		}
	}

	beforeView := mv.BuildMcpEndpointView(existing)

	var targetServer *mcpserversrepo.McpServer
	if serverIDs := uniqueIDs(existing.McpServerID, mcpServerID); len(serverIDs) > 0 {
		lockedServers, err := mcpserversrepo.New(dbtx).LockMCPServersByIDs(ctx, mcpserversrepo.LockMCPServersByIDsParams{
			ProjectID: *authCtx.ProjectID,
			Ids:       serverIDs,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock mcp servers").LogError(ctx, logger)
		}
		for i := range lockedServers {
			if mcpServerID.Valid && lockedServers[i].ID == mcpServerID.UUID {
				targetServer = &lockedServers[i]
				break
			}
		}
	}
	if mcpServerID.Valid && targetServer == nil {
		return nil, oops.E(oops.CodeInvalid, nil, "mcp_server_id does not reference a resource in this project").LogError(ctx, logger)
	}
	// A hosted server's endpoints stay its own: create or delete them instead of moving them between backends.
	if serverIDs := uniqueIDs(existing.McpServerID, mcpServerID); len(serverIDs) > 0 && (existing.McpServerID != mcpServerID || metaMcpServerID.Valid) {
		lockedServers, err := mcpserversrepo.New(dbtx).LockMCPServersByIDs(ctx, mcpserversrepo.LockMCPServersByIDsParams{ProjectID: *authCtx.ProjectID, Ids: serverIDs})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock mcp servers").LogError(ctx, logger)
		}
		if slices.ContainsFunc(lockedServers, isCanonicalHosted) {
			return nil, oops.E(oops.CodeInvalid, nil, "a hosted MCP server's endpoints cannot move to or from another backend; create or delete endpoints instead").LogWarn(ctx, logger)
		}
	}
	if err := s.lockMetaMcpServers(ctx, dbtx, authCtx, uniqueIDs(existing.MetaMcpServerID, metaMcpServerID), metaMcpServerID); err != nil {
		return nil, err
	}

	if err := verifyEndpointReferenceOwnership(ctx, dbtx, *authCtx.ProjectID, authCtx.ActiveOrganizationID, mcpServerID, metaMcpServerID, customDomainID); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid mcp endpoint").LogError(ctx, logger)
	}

	// Only an actual address change is probed: an unchanged (domain, slug)
	// pair would collide with the endpoint itself.
	if slug != existing.Slug || customDomainID != existing.CustomDomainID {
		if err := LockSlugScope(ctx, dbtx, customDomainID, slug); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "lock mcp endpoint slug scope").LogError(ctx, logger)
		}
		available, err := CheckSlugAvailable(ctx, dbtx, SlugAvailabilityCheck{
			ProjectID:                *authCtx.ProjectID,
			Slug:                     slug,
			CustomDomainID:           customDomainID,
			OrganizationID:           authCtx.ActiveOrganizationID,
			SkipDomainOwnershipCheck: false,
		})
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "check mcp endpoint slug availability").LogError(ctx, logger)
		}
		if !available {
			return nil, oops.E(oops.CodeConflict, nil, "mcp endpoint slug already exists for this domain").LogError(ctx, logger)
		}
	}

	wasRoot := existing.IsDomainRoot.Valid && existing.IsDomainRoot.Bool
	sameDomain := existing.CustomDomainID == customDomainID
	// Meta-MCP-backed endpoints have no visibility notion, so a meta target
	// keeps an existing root marker whenever the domain is unchanged.
	keepRoot := wasRoot && sameDomain && (targetServer == nil || targetServer.Visibility != mcpservers.VisibilityDisabled)
	rootMarker := pgtype.Bool{Bool: false, Valid: false}
	if keepRoot {
		rootMarker = pgtype.Bool{Bool: true, Valid: true}
	}

	if err := requireEndpointPackageWrite(ctx, dbtx, authCtx, []uuid.NullUUID{existing.McpServerID, mcpServerID}, existing.MetaMcpServerID, metaMcpServerID); err != nil {
		return nil, err
	}
	updated, err := txRepo.UpdateMCPEndpoint(ctx, repo.UpdateMCPEndpointParams{
		CustomDomainID:  customDomainID,
		McpServerID:     mcpServerID,
		MetaMcpServerID: metaMcpServerID,
		Slug:            slug,
		IsDomainRoot:    rootMarker,
		ID:              endpointID,
		ProjectID:       *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, logger)
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
			return nil, oops.E(oops.CodeConflict, err, "mcp endpoint slug already exists for this domain").LogError(ctx, logger)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "update mcp endpoint").LogError(ctx, logger)
	}

	afterView := mv.BuildMcpEndpointView(updated)

	if err := s.audit.LogMcpEndpointUpdate(ctx, dbtx, audit.LogMcpEndpointUpdateEvent{
		OrganizationID:            authCtx.ActiveOrganizationID,
		ProjectID:                 *authCtx.ProjectID,
		Actor:                     urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:          authCtx.Email,
		ActorSlug:                 nil,
		McpEndpointURN:            urn.NewMcpEndpoint(updated.ID),
		Slug:                      updated.Slug,
		McpEndpointSnapshotBefore: beforeView,
		McpEndpointSnapshotAfter:  afterView,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log mcp endpoint update").LogError(ctx, logger)
	}

	if wasRoot && !keepRoot {
		if err := s.logRootAutoClear(ctx, dbtx, authCtx, existing.CustomDomainID.UUID, existing.ID); err != nil {
			return nil, err
		}
	}

	if err := s.requestPublicationForMCPMembership(ctx, dbtx, authCtx, []uuid.NullUUID{existing.McpServerID, updated.McpServerID}, existing.MetaMcpServerID, updated.MetaMcpServerID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "enqueue endpoint publication").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}
	s.publishForMCPMembership(ctx, authCtx, []uuid.NullUUID{existing.McpServerID, updated.McpServerID}, existing.MetaMcpServerID, updated.MetaMcpServerID)

	if wasRoot && existing.CustomDomainID.Valid {
		if err := s.reconcileCustomDomains(ctx, []uuid.UUID{existing.CustomDomainID.UUID}); err != nil {
			return nil, err
		}
	}

	return afterView, nil
}

func (s *Service) CheckMcpEndpointSlugAvailability(ctx context.Context, payload *gen.CheckMcpEndpointSlugAvailabilityPayload) (bool, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return false, oops.C(oops.CodeUnauthorized)
	}

	// Asked while adding a server, before it exists, so creators may ask too.
	servers := authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID))
	if err := s.authz.Require(ctx, authz.Either(servers.Create(), servers.Read())); err != nil {
		return false, err
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	customDomainID, err := conv.PtrToNullUUID(payload.CustomDomainID)
	if err != nil {
		return false, oops.E(oops.CodeBadRequest, err, "invalid custom_domain_id").LogError(ctx, logger)
	}

	// A platform slug outside the caller's organization namespace reads as
	// "unavailable" so callers cannot treat another organization's namespace as free.
	if !customDomainID.Valid {
		if err := ValidateSlugOwnership(ctx, s.db, string(payload.Slug), customDomainID, authCtx.ActiveOrganizationID, authCtx.OrganizationSlug); err != nil {
			if IsSlugOwnershipError(err) {
				return false, nil
			}
			return false, oops.E(oops.CodeUnexpected, err, "validate mcp endpoint slug ownership").LogError(ctx, logger)
		}
	}

	// A foreign or unknown domain reads as "unavailable" so slugs can't be
	// probed under domains the caller doesn't own.
	available, err := CheckSlugAvailable(ctx, s.db, SlugAvailabilityCheck{
		ProjectID:                *authCtx.ProjectID,
		Slug:                     string(payload.Slug),
		CustomDomainID:           customDomainID,
		OrganizationID:           authCtx.ActiveOrganizationID,
		SkipDomainOwnershipCheck: false,
	})
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "check mcp endpoint slug availability").LogError(ctx, logger)
	}

	return available, nil
}

func (s *Service) DeleteMcpEndpoint(ctx context.Context, payload *gen.DeleteMcpEndpointPayload) error {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))

	endpointID, err := uuid.Parse(payload.ID)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid mcp endpoint id").LogError(ctx, logger)
	}

	preexisting, err := repo.New(s.db).GetMCPEndpointByID(ctx, repo.GetMCPEndpointByIDParams{
		ID:        endpointID,
		ProjectID: *authCtx.ProjectID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Only callers who manage every server learn that it does not exist.
		if err := s.authz.Require(ctx, authz.MCPServers(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
			return err
		}
		return oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, logger)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "get mcp endpoint").LogError(ctx, logger)
	}
	if err := s.requireEndpointWrite(ctx, s.db, logger, *authCtx.ProjectID,
		[]uuid.NullUUID{preexisting.CustomDomainID},
		[]endpointOwner{{server: preexisting.McpServerID, gateway: preexisting.MetaMcpServerID}},
	); err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	txRepo := repo.New(dbtx)
	if err := lockEndpointMutationScope(ctx, dbtx, authCtx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock endpoint mutation scope").LogError(ctx, logger)
	}
	if preexisting.McpServerID.Valid {
		if err := lockHostedToolset(ctx, dbtx, *authCtx.ProjectID, preexisting.McpServerID.UUID); err != nil {
			return oops.E(oops.CodeUnexpected, err, "lock hosted toolset").LogError(ctx, logger)
		}
	}

	if err := lockCustomDomainsForOrganization(ctx, dbtx, authCtx.ActiveOrganizationID, uniqueIDs(preexisting.CustomDomainID)); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock custom domain").LogError(ctx, logger)
	}
	existing, err := txRepo.LockMCPEndpointByID(ctx, repo.LockMCPEndpointByIDParams{
		ID:        endpointID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "lock mcp endpoint").LogError(ctx, logger)
	}
	if endpointMoved(existing, preexisting) {
		return oops.E(oops.CodeConflict, nil, "mcp endpoint changed concurrently; retry the request").LogError(ctx, logger)
	}
	if existing.McpServerID.Valid {
		server, err := mcpserversrepo.New(dbtx).LockMCPServerByIDAndProjectID(ctx, mcpserversrepo.LockMCPServerByIDAndProjectIDParams{ID: existing.McpServerID.UUID, ProjectID: *authCtx.ProjectID})
		switch {
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			return oops.E(oops.CodeUnexpected, err, "lock mcp server").LogError(ctx, logger)
		case err == nil:
			if err := rejectLastHostedAddress(ctx, dbtx, logger, authCtx, server, existing.ID); err != nil {
				return err
			}
		}
	}
	if err := requireEndpointPackageWrite(ctx, dbtx, authCtx, []uuid.NullUUID{existing.McpServerID}, existing.MetaMcpServerID); err != nil {
		return err
	}
	deleted, err := txRepo.DeleteMCPEndpoint(ctx, repo.DeleteMCPEndpointParams{
		ID:        endpointID,
		ProjectID: *authCtx.ProjectID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeNotFound, err, "mcp endpoint not found").LogError(ctx, logger)
		}
		return oops.E(oops.CodeUnexpected, err, "delete mcp endpoint").LogError(ctx, logger)
	}

	if err := s.audit.LogMcpEndpointDelete(ctx, dbtx, audit.LogMcpEndpointDeleteEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        *authCtx.ProjectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		McpEndpointURN:   urn.NewMcpEndpoint(deleted.ID),
		Slug:             deleted.Slug,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log mcp endpoint deletion").LogError(ctx, logger)
	}

	wasRoot := existing.IsDomainRoot.Valid && existing.IsDomainRoot.Bool
	if wasRoot {
		if err := s.logRootAutoClear(ctx, dbtx, authCtx, existing.CustomDomainID.UUID, existing.ID); err != nil {
			return err
		}
	}

	if err := s.requestPublicationForMCPMembership(ctx, dbtx, authCtx, []uuid.NullUUID{existing.McpServerID}, existing.MetaMcpServerID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "enqueue endpoint publication").LogError(ctx, logger)
	}
	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}
	s.publishForMCPMembership(ctx, authCtx, []uuid.NullUUID{existing.McpServerID}, existing.MetaMcpServerID)

	if wasRoot {
		if err := s.reconcileCustomDomains(ctx, []uuid.UUID{existing.CustomDomainID.UUID}); err != nil {
			return err
		}
	}

	return nil
}

// parseEndpointBackendIDs parses the two mutually exclusive backend id fields
// and enforces that exactly one is provided. Returned errors are fully formed
// oops errors, already logged; callers return them as-is.
func (s *Service) parseEndpointBackendIDs(ctx context.Context, logger *slog.Logger, mcpServerID *string, metaMcpServerID *string) (uuid.NullUUID, uuid.NullUUID, error) {
	serverID, err := conv.PtrToNullUUID(mcpServerID)
	if err != nil {
		return uuid.NullUUID{}, uuid.NullUUID{}, oops.E(oops.CodeBadRequest, err, "invalid mcp_server_id").LogError(ctx, logger)
	}

	metaID, err := conv.PtrToNullUUID(metaMcpServerID)
	if err != nil {
		return uuid.NullUUID{}, uuid.NullUUID{}, oops.E(oops.CodeBadRequest, err, "invalid meta_mcp_server_id").LogError(ctx, logger)
	}

	if serverID.Valid == metaID.Valid {
		return uuid.NullUUID{}, uuid.NullUUID{}, oops.E(oops.CodeInvalid, nil, "provide exactly one of mcp_server_id or meta_mcp_server_id").LogError(ctx, logger)
	}

	return serverID, metaID, nil
}

// lockMetaMcpServers locks the given meta MCP server rows in sorted order. A
// row that no longer exists is only an error when it is the endpoint's target
// backend; a vanished previous backend just has nothing left to lock.
func (s *Service) lockMetaMcpServers(ctx context.Context, dbtx pgx.Tx, authCtx *contextvalues.AuthContext, metaIDs []uuid.UUID, target uuid.NullUUID) error {
	metaRepo := metamcprepo.New(dbtx)
	for _, metaID := range metaIDs {
		if _, err := metaRepo.LockMetaMCPServer(ctx, metamcprepo.LockMetaMCPServerParams{
			ID:             metaID,
			OrganizationID: authCtx.ActiveOrganizationID,
			ProjectID:      *authCtx.ProjectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				if target.Valid && target.UUID == metaID {
					return oops.E(oops.CodeInvalid, err, "meta_mcp_server_id does not reference a resource in this project").LogError(ctx, s.logger)
				}
				continue
			}
			return oops.E(oops.CodeUnexpected, err, "lock meta mcp server").LogError(ctx, s.logger)
		}
	}
	return nil
}

func uniqueIDs(ids ...uuid.NullUUID) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(ids))
	result := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if !id.Valid {
			continue
		}
		if _, ok := seen[id.UUID]; ok {
			continue
		}
		seen[id.UUID] = struct{}{}
		result = append(result, id.UUID)
	}
	slices.SortFunc(result, func(a, b uuid.UUID) int {
		return strings.Compare(a.String(), b.String())
	})
	return result
}

func lockEndpointMutationScope(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext) error {
	if tx == nil || authCtx == nil || authCtx.ActiveOrganizationID == "" || authCtx.ProjectID == nil {
		return fmt.Errorf("invalid MCP endpoint mutation scope")
	}
	if err := authclientbackfill.LockEMAWriterScope(ctx, tx, authCtx.ActiveOrganizationID, []uuid.UUID{*authCtx.ProjectID}); err != nil {
		return fmt.Errorf("lock endpoint EMA scope: %w", err)
	}
	if err := networkingressrepo.New(tx).AcquireNetworkIngressOrganizationLock(ctx, authCtx.ActiveOrganizationID); err != nil {
		return fmt.Errorf("lock network ingress lifecycle: %w", err)
	}
	if err := tombstone.LockPackageWrites(ctx, tx, *authCtx.ProjectID); err != nil {
		return fmt.Errorf("lock marketplace package writes: %w", err)
	}
	if err := admission.LockProject(ctx, tx, *authCtx.ProjectID); err != nil {
		return fmt.Errorf("lock distribution admission: %w", err)
	}
	return nil
}

func (s *Service) logRootAutoClear(
	ctx context.Context,
	dbtx pgx.Tx,
	authCtx *contextvalues.AuthContext,
	customDomainID uuid.UUID,
	rootEndpointID uuid.UUID,
) error {
	domain, err := customdomainsrepo.New(dbtx).GetCustomDomainByID(ctx, customDomainID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "load custom domain for root cleanup audit").LogError(ctx, s.logger)
	}
	if err := s.audit.LogCustomDomainUpdate(ctx, dbtx, audit.LogCustomDomainUpdateEvent{
		OrganizationID:             authCtx.ActiveOrganizationID,
		Actor:                      urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:           authCtx.Email,
		ActorSlug:                  nil,
		CustomDomainURN:            urn.NewCustomDomain(domain.ID),
		DomainName:                 domain.Domain,
		CustomDomainSnapshotBefore: mv.BuildCustomDomainView(domain, false, rootEndpointID),
		CustomDomainSnapshotAfter:  mv.BuildCustomDomainView(domain, false, uuid.Nil),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log automatic root endpoint cleanup").LogError(ctx, s.logger)
	}
	return nil
}

func (s *Service) reconcileCustomDomains(ctx context.Context, customDomainIDs []uuid.UUID) error {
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

// verifyEndpointReferenceOwnership checks that the referenced backend (an
// mcp_server or a meta_mcp_server) lives in the caller's project and that the
// optional custom_domain is registered to the caller's organization. The raw
// FK constraints only enforce existence, not tenancy, so this closes a
// cross-tenant leak.
//
// Each check delegates to the owning package's scoped Get*ByID query and
// treats sql.ErrNoRows as "not in this project/organization".
func verifyEndpointReferenceOwnership(
	ctx context.Context,
	dbtx pgx.Tx,
	projectID uuid.UUID,
	organizationID string,
	mcpServerID uuid.NullUUID,
	metaMcpServerID uuid.NullUUID,
	customDomainID uuid.NullUUID,
) error {
	if mcpServerID.Valid {
		if _, err := mcpserversrepo.New(dbtx).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{
			ID:        mcpServerID.UUID,
			ProjectID: projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("mcp_server_id does not reference a resource in this project")
			}
			return fmt.Errorf("check mcp server ownership: %w", err)
		}
	}

	if metaMcpServerID.Valid {
		if _, err := metamcprepo.New(dbtx).GetMetaMCPServer(ctx, metamcprepo.GetMetaMCPServerParams{
			ID:             metaMcpServerID.UUID,
			OrganizationID: organizationID,
			ProjectID:      projectID,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("meta_mcp_server_id does not reference a resource in this project")
			}
			return fmt.Errorf("check meta mcp server ownership: %w", err)
		}
	}

	if !customDomainID.Valid {
		return nil
	}

	if _, err := customdomainsrepo.New(dbtx).GetCustomDomainByIDAndOrganization(ctx, customdomainsrepo.GetCustomDomainByIDAndOrganizationParams{
		ID:             customDomainID.UUID,
		OrganizationID: organizationID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("custom_domain_id does not reference a resource in this organization")
		}
		return fmt.Errorf("check custom domain ownership: %w", err)
	}

	return nil
}

// endpointOwner is the MCP server or gateway an endpoint serves.
type endpointOwner struct {
	server  uuid.NullUUID
	gateway uuid.NullUUID
}

// requireEndpointWrite lets a caller change or remove a platform address when
// they manage each server or gateway it serves, before and after the change.
// An address on a custom domain, or one that serves nothing, needs Manage on
// every server in the project, as creating one does.
func (s *Service) requireEndpointWrite(ctx context.Context, db repo.DBTX, logger *slog.Logger, projectID uuid.UUID, domains []uuid.NullUUID, owners []endpointOwner) error {
	project := authz.ProjectIDOf(projectID)
	servers := make([]authz.Check, 0, len(owners))
	gateways := make([]authz.Check, 0, len(owners))
	needsAll := slices.ContainsFunc(domains, func(d uuid.NullUUID) bool { return d.Valid })
	for _, owner := range owners {
		switch {
		case owner.server.Valid:
			server, err := mcpserversrepo.New(db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: owner.server.UUID, ProjectID: projectID})
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				needsAll = true
			case err != nil:
				return oops.E(oops.CodeUnexpected, err, "get endpoint backing server").LogError(ctx, logger)
			default:
				servers = append(servers, authz.MCPServer(serveraccess.ResourceID(server.ID, server.ToolsetID), project).Write())
			}
		case owner.gateway.Valid:
			gateways = append(gateways, authz.MCPServer(authz.MCPServerIDOf(owner.gateway.UUID), project).Write())
		}
	}
	checks := gateways
	if len(servers) > 0 {
		checks = append(checks, serveraccess.WriteChecks(projectID, servers)...)
	}
	if needsAll || len(checks) == 0 {
		checks = append(checks, authz.MCPServers(project).Write())
	}
	return s.authz.Require(ctx, checks...)
}

// endpointMoved reports whether an endpoint changed domain, server or gateway
// between the access check and the row lock.
func endpointMoved(locked, checked repo.McpEndpoint) bool {
	return locked.CustomDomainID != checked.CustomDomainID ||
		locked.McpServerID != checked.McpServerID ||
		locked.MetaMcpServerID != checked.MetaMcpServerID
}
