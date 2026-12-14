package chatsessions

import (
	"context"
	"log/slog"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/chat_sessions"
	srv "github.com/speakeasy-api/gram/server/gen/http/chat_sessions/server"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

type Service struct {
	tracer              trace.Tracer
	logger              *slog.Logger
	db                  *pgxpool.Pool
	auth                *auth.Auth
	chatSessionsManager *chatsessions.Manager
}

var _ gen.Service = (*Service)(nil)

func NewService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, sessions *sessions.Manager, chatSessionsManager *chatsessions.Manager, authzEngine *authz.Engine) *Service {
	logger = logger.With(attr.SlogComponent("chat_sessions"))

	return &Service{
		tracer:              tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/chatsessions"),
		logger:              logger,
		db:                  db,
		auth:                auth.New(logger, db, sessions, authzEngine),
		chatSessionsManager: chatSessionsManager,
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

func (s *Service) APIKeyAuth(ctx context.Context, key string, scheme *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, scheme)
}

func (s *Service) ProjectSlugAuth(ctx context.Context, slug string, scheme *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, slug, scheme)
}

func (s *Service) Create(ctx context.Context, p *gen.CreatePayload) (*gen.CreateResult, error) {
	ctx, span := s.tracer.Start(ctx, "chatsessions.create")
	defer span.End()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" {
		return nil, oops.C(oops.CodeUnauthorized).LogError(ctx, s.logger)
	}
	if authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized).LogError(ctx, s.logger)
	}
	// A legacy impersonated session acts as the customer's user, and the token
	// would carry that user's identity with no impersonation marker for as long
	// as it lives. A support session mints a token for the staff member's own
	// user, which carries none of the support session's grants.
	if contextvalues.IsLegacyImpersonatedSession(ctx) {
		return nil, oops.E(oops.CodeForbidden, nil, "chat session creation is not available while impersonating a user").LogWarn(ctx, s.logger)
	}

	// Extract user identity from the caller's auth context. When the dashboard
	// user creates a chat session, their UserID and SessionID are carried into
	// the JWT so the MCP gateway can enforce RBAC on tool calls.
	var sessionID *string
	if authCtx.SessionID != nil {
		sid := *authCtx.SessionID
		sessionID = &sid
	}

	sessionProvenance := ""
	if authCtx.APIKeyID == "" && authCtx.UserID != "" {
		switch {
		case contextvalues.IsLegacyImpersonatedSession(ctx) || contextvalues.IsSupportSession(ctx):
			sessionProvenance = chatsessions.SessionProvenanceImpersonated
		case contextvalues.HasValidatedGramSession(ctx) && sessionID != nil && *sessionID != "":
			sessionProvenance = chatsessions.SessionProvenanceOrdinary
		}
	}

	claims := chatsessions.ChatSessionClaims{
		OrgID:             authCtx.ActiveOrganizationID,
		ProjectID:         authCtx.ProjectID.String(),
		OrganizationSlug:  authCtx.OrganizationSlug,
		ProjectSlug:       *authCtx.ProjectSlug,
		ExternalUserID:    p.UserIdentifier,
		APIKeyID:          authCtx.APIKeyID,
		UserID:            authCtx.UserID,
		SessionID:         sessionID,
		AccountType:       authCtx.AccountType,
		SessionProvenance: sessionProvenance,
		RegisteredClaims:  jwt.RegisteredClaims{}, //nolint:exhaustruct_v5 // to be populated by chatSessionsManager
	}

	token, _, err := s.chatSessionsManager.GenerateToken(
		ctx,
		claims,
		p.EmbedOrigin,
		p.ExpiresAfter, // Min/max validated by Goa
	)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to generate chat session token").LogError(ctx, s.logger)
	}

	result := &gen.CreateResult{
		ClientToken:    token,
		ExpiresAfter:   p.ExpiresAfter,
		Status:         "active",
		UserIdentifier: p.UserIdentifier,
		EmbedOrigin:    p.EmbedOrigin,
	}

	s.logger.InfoContext(ctx, "created chat session",
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)

	return result, nil
}

func (s *Service) Revoke(ctx context.Context, p *gen.RevokePayload) error {
	ctx, span := s.tracer.Start(ctx, "chatsessions.revoke")
	defer span.End()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" {
		return oops.C(oops.CodeUnauthorized).LogError(ctx, s.logger)
	}
	if authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized).LogError(ctx, s.logger)
	}

	// Validate the token and extract JTI
	claims, invalidToken, err := s.chatSessionsManager.ValidateToken(ctx, p.Token)
	if invalidToken {
		return oops.E(oops.CodeBadRequest, err, "invalid token").LogError(ctx, s.logger)
	}
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to validate token").LogError(ctx, s.logger)
	}

	// Verify the token belongs to the same org/project
	if claims.OrgID != authCtx.ActiveOrganizationID || claims.ProjectID != authCtx.ProjectID.String() {
		return oops.E(oops.CodeForbidden, nil, "token does not belong to this project").LogError(ctx, s.logger)
	}

	// Revoke the token
	err = s.chatSessionsManager.RevokeToken(ctx, claims.ID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "failed to revoke token").LogError(ctx, s.logger)
	}

	s.logger.InfoContext(ctx, "revoked chat session",
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogProjectID(authCtx.ProjectID.String()),
	)

	return nil
}
