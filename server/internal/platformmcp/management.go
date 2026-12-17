//nolint:exhaustruct_v5 // Management projections intentionally omit documented optional fields.
package platformmcp

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	platformmcphttp "github.com/speakeasy-api/gram/server/gen/http/platform_mcp/server"
	platformmcpgen "github.com/speakeasy-api/gram/server/gen/platform_mcp"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// ManagementService serves the dashboard's getting-started progress. It reads
// what exists now and returns no OAuth values or provider material.
type ManagementService struct {
	auth        *auth.Auth
	authz       *authz.Engine
	publication ManualSyncEvidence
	db          *pgxpool.Pool
	authorizer  Authorizer
	gate        Gate
	mcpURL      string
	tracer      trace.Tracer
}

var _ platformmcpgen.Service = (*ManagementService)(nil)
var _ platformmcpgen.Auther = (*ManagementService)(nil)

func NewManagementService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, sessionManager *sessions.Manager, authzEngine *authz.Engine, gate Gate, authorizer Authorizer, mcpURL string) *ManagementService {
	return &ManagementService{
		auth:        auth.New(logger, db, sessionManager, authzEngine),
		authz:       authzEngine,
		publication: nil,
		db:          db,
		authorizer:  authorizer,
		gate:        gate,
		mcpURL:      mcpURL,
		tracer:      tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/platformmcp"),
	}
}

// WithPluginPublication lets getting-started progress say whether the plugin
// carrying the user's server waits for a manual sync.
func (s *ManagementService) WithPluginPublication(plugins *PluginsService) *ManagementService {
	if plugins != nil {
		s.publication = plugins
	}
	return s
}

func AttachManagement(mux goahttp.Muxer, service *ManagementService) {
	endpoints := platformmcpgen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))

	httpServer := platformmcphttp.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
	httpServer.Use(noStoreHeaders)
	platformmcphttp.Mount(mux, httpServer)
}

func (s *ManagementService) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	if s == nil || s.auth == nil {
		return ctx, oops.C(oops.CodeUnexpected)
	}
	return s.auth.Authorize(ctx, key, schema)
}

// GetOnboarding reads getting-started progress from what exists now: the
// caller's connection, the newest server they can read, its readiness and the
// plugin carrying it. Nothing about onboarding is stored.
func (s *ManagementService) GetOnboarding(ctx context.Context, _ *platformmcpgen.GetOnboardingPayload) (*platformmcpgen.PlatformMCPOnboarding, error) {
	authCtx, admin, err := s.memberContext(ctx)
	if err != nil {
		return nil, err
	}
	enabled, err := s.enabled(ctx, authCtx)
	if err != nil {
		return nil, err
	}
	if !enabled {
		return onboardingProgress(false, s.requestMCPURL(ctx), onboardingFacts{ConnectionAuthState: ConnectionAuthStateNotConnected}, admin), nil
	}
	facts, err := s.readOnboardingFacts(ctx, authCtx.ActiveOrganizationID, authCtx.UserID, admin, time.Now())
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read platform mcp onboarding progress")
	}
	return onboardingProgress(true, s.requestMCPURL(ctx), facts, admin), nil
}

func (s *ManagementService) memberContext(ctx context.Context) (*contextvalues.AuthContext, bool, error) {
	if s == nil || s.authorizer == nil || s.gate == nil {
		return nil, false, oops.C(oops.CodeUnexpected)
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.UserID == "" || authCtx.ActiveOrganizationID == "" {
		return nil, false, oops.C(oops.CodeUnauthorized)
	}
	principal := Principal{UserID: authCtx.UserID, OrganizationID: authCtx.ActiveOrganizationID}
	if err := s.authorizer.RequireLiveMembership(ctx, principal); err != nil {
		if isAuthorizationDenied(err) {
			return nil, false, oops.C(oops.CodeForbidden)
		}
		return nil, false, oops.E(oops.CodeUnexpected, err, "authorize platform mcp member access")
	}
	if capability, ok := s.authorizer.(interface {
		HasLiveOrgAdmin(context.Context, Principal) (bool, error)
	}); ok {
		admin, err := capability.HasLiveOrgAdmin(ctx, principal)
		if err != nil {
			return nil, false, oops.E(oops.CodeUnexpected, err, "check platform mcp management capability")
		}
		return authCtx, admin, nil
	}
	// Test and alternate authorizers may not expose the presentation-only probe.
	// Their required check remains fail-closed; production uses the branch above
	// so opening member onboarding does not create a denied admin challenge.
	if err := s.authorizer.RequireLiveOrgAdmin(ctx, principal); err == nil {
		return authCtx, true, nil
	} else if !isAuthorizationDenied(err) {
		return nil, false, oops.E(oops.CodeUnexpected, err, "authorize platform mcp management access")
	}
	return authCtx, false, nil
}

func (s *ManagementService) enabled(ctx context.Context, authCtx *contextvalues.AuthContext) (bool, error) {
	enabled, err := s.gate.Enabled(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return false, oops.E(oops.CodeUnexpected, err, "check platform mcp management gate")
	}
	return enabled, nil
}

func (s *ManagementService) requestMCPURL(ctx context.Context) string {
	if base := requestPlatformBaseURL(ctx); base != nil {
		return platformResource(base)
	}
	return s.mcpURL
}

func noStoreHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Pragma", "no-cache")
		next.ServeHTTP(w, r)
	})
}
