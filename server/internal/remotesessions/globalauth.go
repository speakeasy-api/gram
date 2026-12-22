package remotesessions

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// globalActor is audit metadata, never a dashboard credential.
type globalActor struct{ email string }

// authorizeGlobalOperation accepts trusted transport context only for global operations.
// Tenant handlers continue to require their existing AuthContext and RBAC grants.
func authorizeGlobalOperation(ctx context.Context, logger *slog.Logger) (globalActor, *slog.Logger, error) {
	email, logger, err := auth.RequireGlobalAdmin(ctx, logger)
	if err != nil {
		return globalActor{email: email}, logger, fmt.Errorf("authorize global operation: %w", err)
	}
	return globalActor{email: email}, logger, nil
}

// NewGlobalService deliberately omits tenant authentication and mounts no routes.
func NewGlobalService(logger *slog.Logger, tp trace.TracerProvider, mp metric.MeterProvider, db *pgxpool.Pool, enc *encryption.Client, secrets *clientsecrets.Secrets, policy *guardian.Policy) *Service {
	logger = logger.With(attr.SlogComponent("remotesessions"))
	return &Service{
		connectionTester:          nil,
		bindingRefresh:            nil,
		bindingAuthorizer:         nil,
		speakeasySigningAvailable: false,
		speakeasyReadiness:        nil,
		featureFlags:              nil,
		auth:                      nil,
		sessions:                  nil,
		authz:                     nil,
		environments:              nil,
		auditLogger:               nil,
		// Global operations never register a client or build its callback.
		origins:               CallbackOrigins{Outbound: nil, Registration: nil, OrganizationHosts: nil},
		identity:              nil,
		refresher:             nil,
		registrationTelemetry: nil,
		rotator:               nil,
		resources:             nil,
		productFeatures:       nil,
		logger:                logger,
		tracer:                tp.Tracer("github.com/speakeasy-api/gram/server/internal/remotesessions"),
		db:                    db,
		enc:                   enc,
		secrets:               secrets,
		policy:                policy,
		tunnels:               nil,
		jwksResolver:          jwks.NewResolver(policy, mp, logger),
		// No tunnel transport: a global authorization server cannot be bound to a
		// project tunnel, so revocation always dials directly. A binding that
		// somehow existed would fail closed rather than silently dial out.
		revoker:               NewUpstreamRevoker(logger, tp, mp, db, enc, secrets, nil, policy, nil),
		createDiscoveryBudget: defaultCreateDiscoveryBudget,
		afterLimitStore:       nil,
		limitLockBudget:       defaultLimitLockBudget,
		limitLockOnBusy:       nil,
	}
}
