package otel

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5/pgxpool"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	srv "github.com/speakeasy-api/gram/server/gen/http/otel/server"
	gen "github.com/speakeasy-api/gram/server/gen/otel"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/otel/chrepo"
)

// maxOTLPExportBytes bounds an OTLP export both as sent and after gzip
// decompression. On the wire the listener's constants.MaxRequestBodyBytes is
// the lower ceiling; this value is what a gzip export may expand to.
const maxOTLPExportBytes = 20 * constants.MiB

// ProvenanceSource is the provenance source stamped on every record entering
// the OTel pipeline through a Speakeasy-operated ingest edge (/otel/v1/* and the
// hooks OTLP tee).
const ProvenanceSource = "speakeasy"

// FeatureChecker reports whether a product feature is enabled for an
// organization.
type FeatureChecker func(ctx context.Context, organizationID string) (bool, error)

type Service struct {
	logger          *slog.Logger
	tracer          trace.Tracer
	auth            *auth.Auth
	authz           *authz.Engine
	chRepo          *chrepo.Queries
	logsEnabled     FeatureChecker
	logPublisher    gcp.Publisher[*otelv1.InboundLogRecord]
	metricPublisher gcp.Publisher[*otelv1.InboundMetric]
	spanPublisher   gcp.Publisher[*otelv1.InboundSpan]
	hooksSink       HooksSink
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	chConn clickhouse.Conn,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	logsEnabled FeatureChecker,
	spanPublisher gcp.Publisher[*otelv1.InboundSpan],
	logPublisher gcp.Publisher[*otelv1.InboundLogRecord],
	metricPublisher gcp.Publisher[*otelv1.InboundMetric],
) *Service {
	return &Service{
		logger:          logger,
		tracer:          tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/otel"),
		auth:            auth.New(logger, db, sessions, authzEngine),
		authz:           authzEngine,
		chRepo:          chrepo.New(chConn),
		logsEnabled:     logsEnabled,
		logPublisher:    logPublisher,
		metricPublisher: metricPublisher,
		spanPublisher:   spanPublisher,
		hooksSink:       nil,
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
	var err error
	if schema.Name == constants.ProjectSlugSecuritySchema {
		// Every method that names a project here ingests telemetry, which
		// org:hooks_ingest decides rather than project:read.
		ctx, err = s.auth.AuthorizeWithHandlerProjectAccess(ctx, key, schema)
		if err == nil {
			err = auth.RequireHooksIngest(ctx, s.authz)
		}
	} else {
		ctx, err = s.auth.Authorize(ctx, key, schema)
	}
	if err != nil {
		return ctx, fmt.Errorf("authorize otel request: %w", err)
	}
	// Agent-principal keys ingest through the hooks service, which enforces their grant.
	if mode, ok := contextvalues.APIKeyAuthorization(ctx); ok && mode == contextvalues.APIKeyAuthorizationModePrincipal {
		return ctx, oops.C(oops.CodeForbidden)
	}
	return ctx, nil
}
