package externalmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/mcp_registries/server"
	gen "github.com/speakeasy-api/gram/server/gen/mcp_registries"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogreader"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
)

type Service struct {
	tracer  trace.Tracer
	logger  *slog.Logger
	db      *pgxpool.Pool
	auth    *auth.Auth
	authz   *authz.Engine
	catalog *catalogreader.Service
	// callbackOrigins resolves new-client redirect URIs shown in setup guides.
	callbackOrigins remotesessions.CallbackOrigins
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, sessions *sessions.Manager, catalog *catalogreader.Service, authzEngine *authz.Engine, callbackOrigin *url.URL) *Service {
	logger = logger.With(attr.SlogComponent("external_mcp"))

	return &Service{
		tracer:          tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/externalmcp"),
		logger:          logger,
		db:              db,
		auth:            auth.New(logger, db, sessions, authzEngine),
		authz:           authzEngine,
		catalog:         catalog,
		callbackOrigins: remotesessions.DefaultCallbackOrigins(callbackOrigin),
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

func (s *Service) ListCatalog(ctx context.Context, payload *gen.ListCatalogPayload) (*gen.ListCatalogResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, fmt.Errorf("require build read: %w", err)
	}

	var registryID *uuid.UUID
	if payload.RegistryID != nil {
		parsed, err := uuid.Parse(*payload.RegistryID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid registry_id").LogError(ctx, s.logger)
		}
		registryID = &parsed
	}
	if s.catalog == nil {
		return nil, oops.E(oops.CodeUnexpected, nil, "catalogue service is not configured").LogError(ctx, s.logger)
	}
	servers, err := s.catalog.List(ctx, payload.Search, registryID)
	if err != nil {
		if errors.Is(err, catalogreader.ErrCatalogSourceNotFound) || errors.Is(err, catalogreader.ErrCatalogSourceDisabled) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "list reviewed catalogue").LogError(ctx, s.logger)
	}

	// Preserve the existing public cap until cursor pagination is upgraded.
	if len(servers) > 100 {
		s.logger.WarnContext(ctx, "catalog result truncated to cap",
			attr.SlogStatsMCPServerCount(len(servers)),
			attr.SlogPaginationLimit(100),
		)
		servers = servers[:100]
	}
	return &gen.ListCatalogResult{Servers: servers, NextCursor: nil}, nil
}

func (s *Service) GetServerDetails(ctx context.Context, payload *gen.GetServerDetailsPayload) (*types.ExternalMCPServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, fmt.Errorf("require build read: %w", err)
	}

	registryID, err := uuid.Parse(payload.RegistryID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid registry_id").LogError(ctx, s.logger)
	}

	if s.catalog == nil {
		return nil, oops.E(oops.CodeUnexpected, nil, "catalogue service is not configured").LogError(ctx, s.logger)
	}
	// Admit the source through the same boundary as listCatalog, while keeping
	// the dashboard's full-detail shape.
	details, err := s.catalog.DashboardDetails(ctx, registryID, payload.ServerSpecifier)
	if err != nil {
		if errors.Is(err, catalogreader.ErrCatalogSourceNotFound) || errors.Is(err, catalogreader.ErrCatalogSourceDisabled) {
			return nil, oops.C(oops.CodeNotFound)
		}
		return nil, oops.E(oops.CodeUnexpected, err, "failed to fetch server details from registry").LogError(ctx, s.logger)
	}

	registryIDStr := registryID.String()
	return &types.ExternalMCPServer{
		RegistrySpecifier: details.Name,
		Version:           details.Version,
		Description:       details.Description,
		ToolsetID:         nil,
		McpServerID:       nil,
		RegistryID:        &registryIDStr,
		Title:             details.Title,
		IconURL:           details.IconURL,
		Meta:              details.Meta,
		Tools:             nil,
		Remotes:           details.Remotes,
	}, nil
}

func (s *Service) SetCallbackOrigins(origins remotesessions.CallbackOrigins) {
	s.callbackOrigins = origins
}

func (s *Service) GetSetupDocs(ctx context.Context, payload *gen.GetSetupDocsPayload) (*gen.GetSetupDocsResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, fmt.Errorf("require project read: %w", err)
	}

	registrySpecifier := strings.TrimSpace(conv.PtrValOr(payload.RegistrySpecifier, ""))
	serverURL := strings.TrimSpace(conv.PtrValOr(payload.ServerURL, ""))
	if registrySpecifier == "" && serverURL == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "at least one of server_url or registry_specifier must be provided").LogError(ctx, s.logger)
	}

	// The redirect_uri a newly created client registers, for every provider
	// and slug. remotesessions and the dashboard derive it the same way.
	base, err := s.callbackOrigins.ResolveNewClientBaseURL(ctx, s.db, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve organization callback origin").LogError(ctx, s.logger)
	}
	callbackURL := remotesessions.RemoteLoginCallbackURL(s.callbackOrigins.ForClient(base))

	return &gen.GetSetupDocsResult{
		Guides: resolveSetupGuides(registrySpecifier, serverURL, callbackURL),
	}, nil
}
