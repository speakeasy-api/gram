package analytics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/analytics"
	srv "github.com/speakeasy-api/gram/server/gen/http/analytics/server"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	signalquery "github.com/speakeasy-api/gram/server/internal/telemetry/analytics/signals"
)

// Service is the analytics query API: query and describe over the catalog.
type Service struct {
	tracer             trace.Tracer
	logger             *slog.Logger
	auth               *auth.Auth
	authz              *authz.Engine
	engine             *Engine
	signalFeatures     SignalFeatures
	conversationAccess ConversationAccess
}

// SignalFeatures resolves the durable organization entitlement shared by surfaces.
type SignalFeatures interface {
	IsFeatureEnabled(context.Context, string, productfeatures.Feature) (bool, error)
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, ch Querier, aiCatalog *aivendors.Store, sessions *sessions.Manager, authzEngine *authz.Engine, signalFeatures SignalFeatures) *Service {
	logger = logger.With(attr.SlogComponent("analytics"))
	engine, err := NewEngine(db, ch, aiCatalog)
	if err != nil {
		panic(err)
	}
	return &Service{
		tracer:             tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/telemetry/analytics"),
		logger:             logger,
		auth:               auth.New(logger, db, sessions, authzEngine),
		authz:              authzEngine,
		engine:             engine,
		signalFeatures:     signalFeatures,
		conversationAccess: nil,
	}
}

// WithConversationAccess binds the same exact-resource gate as transcript reads.
func (s *Service) WithConversationAccess(access ConversationAccess) *Service {
	s.conversationAccess = access
	return s
}

// Engine is the query path this service answers through, for a surface that
// authorizes its own callers.
func (s *Service) Engine() *Engine {
	return s.engine
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

// authorize resolves the one project a request runs against. Organization
// comes from the session and project from the project header; neither is
// ever caller-supplied in the body.
func (s *Service) authorize(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ActiveOrganizationID == "" || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}
	return authCtx, nil
}

// authorizeDataset requires what a dataset asks of its readers beyond reading
// the project. An unknown dataset is left for the compiler to name.
func (s *Service) authorizeDataset(ctx context.Context, authCtx *contextvalues.AuthContext, dataset string) error {
	ds, ok := s.engine.Catalog().Dataset(dataset)
	if !ok {
		return nil
	}
	check, restricted := ds.AccessCheck(authCtx.ActiveOrganizationID)
	if !restricted {
		return nil
	}
	return s.authz.Require(ctx, check)
}

// readableDatasets splits the catalog's datasets, in declaration order, into
// the ones the caller may read and the names of the rest. A dataset they
// cannot read is not described to them, only named.
func (s *Service) readableDatasets(ctx context.Context, authCtx *contextvalues.AuthContext) ([]*Dataset, []string, error) {
	datasets := s.engine.Catalog().Datasets()
	readable := make([]*Dataset, 0, len(datasets))
	restricted := make([]string, 0)
	for _, ds := range datasets {
		check, needsCheck := ds.AccessCheck(authCtx.ActiveOrganizationID)
		if needsCheck {
			decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), check)
			if err != nil {
				return nil, nil, fmt.Errorf("evaluate dataset %s access: %w", ds.Name, err)
			}
			if !decision.AllAllowed {
				restricted = append(restricted, ds.Name)
				continue
			}
		}
		readable = append(readable, ds)
	}
	return readable, restricted, nil
}

// failure maps an engine error onto the API: a request the compiler rejected
// is the caller's to correct, anything else is unexpected and logged.
func (s *Service) failure(ctx context.Context, err error, message string) error {
	if invalid, ok := errors.AsType[*Error](err); ok {
		return oops.E(oops.CodeBadRequest, err, "%s", invalid.Error())
	}
	return oops.E(oops.CodeUnexpected, err, "%s", message).LogError(ctx, s.logger)
}

// Query compiles the request against the catalog and runs it.
func (s *Service) Query(ctx context.Context, payload *gen.QueryPayload) (*gen.AnalyticsQueryResult, error) {
	authCtx, err := s.authorize(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.authorizeDataset(ctx, authCtx, payload.Dataset); err != nil {
		return nil, err
	}
	if payload.Dataset == signalquery.Dataset {
		if err := s.requireSignals(ctx, authCtx.ActiveOrganizationID); err != nil {
			return nil, err
		}
	}

	req, err := requestFromPayload(payload)
	if err != nil {
		return nil, s.failure(ctx, err, "failed to read analytics query")
	}
	tenant := Tenant{OrganizationID: authCtx.ActiveOrganizationID, ProjectID: authCtx.ProjectID.String()}
	result, err := s.engine.Query(ctx, tenant, req)
	if err != nil {
		return nil, s.failure(ctx, err, "failed to run analytics query")
	}

	out := make([]map[string]any, len(result.Rows))
	for i, row := range result.Rows {
		out[i] = row
	}
	return &gen.AnalyticsQueryResult{Dataset: result.Dataset, Plan: result.Plan, Rows: out, SignalResult: signalResultView(result.SignalResult)}, nil
}

// Describe serves the catalog: every dataset and what each field admits.
func (s *Service) Describe(ctx context.Context, _ *gen.DescribePayload) (*gen.AnalyticsDescribeResult, error) {
	authCtx, err := s.authorize(ctx)
	if err != nil {
		return nil, err
	}
	datasets, restricted, err := s.readableDatasets(ctx, authCtx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to read the analytics catalog").LogError(ctx, s.logger)
	}
	out := &gen.AnalyticsDescribeResult{Datasets: describeDatasets(s.engine.Catalog(), datasets), RestrictedDatasets: restricted, SignalMetrics: nil}
	enabled, err := s.signalsEnabled(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, err
	}
	if enabled {
		catalog, err := s.engine.DescribeSignals(ctx, Tenant{OrganizationID: authCtx.ActiveOrganizationID, ProjectID: authCtx.ProjectID.String()})
		if err != nil {
			return nil, s.failure(ctx, err, "could not describe signal measurements")
		}
		out.SignalMetrics = signalCatalogView(catalog)
	}
	return out, nil
}

func requestFromPayload(payload *gen.QueryPayload) (Request, error) {
	var zero Request

	from, to, err := ParseWindow(payload.From, payload.To)
	if err != nil {
		return zero, err
	}

	req := Request{
		Dataset:      payload.Dataset,
		FromUnixNano: from,
		ToUnixNano:   to,
		Grain:        TimeGrainNone,
		Dimensions:   payload.Dimensions,
		Measures:     make([]Measure, 0, len(payload.Measures)),
		Filters:      make([]Filter, 0, len(payload.Filters)),
		OrderBy:      make([]OrderBy, 0, len(payload.OrderBy)),
		Limit:        payload.Limit,
		Ungrouped:    payload.Ungrouped,
		SignalQuery:  nil,
	}
	req.SignalQuery, err = signalRequestFromPayload(payload.SignalQuery)
	if err != nil {
		return zero, err
	}
	if payload.Grain != nil {
		req.Grain = TimeGrain(*payload.Grain)
	} else if req.SignalQuery != nil {
		req.Grain = ""
	}
	for _, m := range payload.Measures {
		if m == nil {
			return zero, newError(ErrUnsatisfiable, payload.Dataset, "measures", "", "measures must not contain null entries")
		}
		req.Measures = append(req.Measures, Measure{Op: m.Op, Field: deref(m.Field), Alias: deref(m.Alias)})
	}
	for _, f := range payload.Filters {
		if f == nil {
			return zero, newError(ErrUnsatisfiable, payload.Dataset, "filters", "", "filters must not contain null entries")
		}
		req.Filters = append(req.Filters, Filter{Field: f.Field, Operator: f.Operator, Values: f.Values})
	}
	for _, o := range payload.OrderBy {
		if o == nil {
			return zero, newError(ErrUnsatisfiable, payload.Dataset, "order_by", "", "order_by must not contain null entries")
		}
		req.OrderBy = append(req.OrderBy, OrderBy{Measure: o.Measure, Direction: o.Direction})
	}
	return req, nil
}

func describeDatasets(catalog *Catalog, datasets []*Dataset) []*gen.AnalyticsDataset {
	out := make([]*gen.AnalyticsDataset, 0, len(datasets))
	for _, ds := range datasets {
		fields := make([]*gen.AnalyticsField, 0, len(ds.Fields))
		for _, f := range ds.Fields {
			field := &gen.AnalyticsField{
				Name:         f.Name,
				Type:         string(f.Type),
				Role:         string(f.Role),
				Default:      f.Default,
				Unit:         nil,
				Operators:    nil,
				Aggregations: nil,
				Description:  nil,
				Lookup:       nil,
			}
			if f.Unit != "" {
				unit := f.Unit
				field.Unit = &unit
			}
			if f.Description != "" {
				description := f.Description
				field.Description = &description
			}
			if lookup, ok := catalog.Lookup(f.Lookup); ok {
				field.Lookup = &gen.AnalyticsLookup{Name: lookup.Name, Description: lookup.Description}
			}
			for _, op := range f.Operators {
				field.Operators = append(field.Operators, string(op))
			}
			for _, agg := range f.Aggregations {
				field.Aggregations = append(field.Aggregations, string(agg))
			}
			fields = append(fields, field)
		}
		out = append(out, &gen.AnalyticsDataset{
			Name:        ds.Name,
			Kind:        string(ds.Kind),
			Grain:       ds.Grain,
			Description: ds.Description,
			Fields:      fields,
		})
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
