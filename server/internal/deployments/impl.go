package deployments

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	temporalSDK "go.temporal.io/sdk/temporal"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/deployments"
	srv "github.com/speakeasy-api/gram/server/gen/http/deployments/server"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/annotations"
	"github.com/speakeasy-api/gram/server/internal/assets"
	assetsRepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/functions"
	"github.com/speakeasy-api/gram/server/internal/inv"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/posthog"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type Service struct {
	annotations.Service[gen.Service, gen.Auther]

	logger       *slog.Logger
	tracer       trace.Tracer
	db           *pgxpool.Pool
	repo         *repo.Queries
	auth         *auth.Auth
	authz        *authz.Engine
	assets       *assetsRepo.Queries
	assetStorage assets.BlobStore
	temporalEnv  *temporal.Environment
	posthog      *posthog.Posthog
	siteURL      *url.URL
	audit        *audit.Logger

	// functionsAvailable is whether this deployment can run Functions. It
	// comes from the Functions provider, so it is the same for every
	// organization.
	functionsAvailable bool
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	temporalEnv *temporal.Environment,
	sessions *sessions.Manager,
	assetStorage assets.BlobStore,
	posthog *posthog.Posthog,
	siteURL *url.URL,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	functionsAvailable bool,
) *Service {
	logger = logger.With(attr.SlogComponent("deployments"))
	tracer := tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/deployments")

	return &Service{
		logger:       logger,
		tracer:       tracer,
		db:           db,
		repo:         repo.New(db),
		auth:         auth.New(logger, db, sessions, authzEngine),
		authz:        authzEngine,
		assets:       assetsRepo.New(db),
		assetStorage: assetStorage,
		temporalEnv:  temporalEnv,
		posthog:      posthog,
		siteURL:      siteURL,
		audit:        auditLogger,
		Service:      annotations.Service[gen.Service, gen.Auther]{},

		functionsAvailable: functionsAvailable,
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

func (s *Service) GetDeployment(ctx context.Context, form *gen.GetDeploymentPayload) (res *gen.GetDeploymentResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(form.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "error parsing deployment id").LogError(ctx, s.logger)
	}

	dep, err := mv.DescribeDeployment(ctx, s.logger, s.repo, mv.ProjectID(*authCtx.ProjectID), mv.DeploymentID(id))
	if err != nil {
		return nil, err
	}

	if dep == nil {
		return nil, oops.C(oops.CodeNotFound)
	}

	return &gen.GetDeploymentResult{
		ID:                   dep.ID,
		CreatedAt:            dep.CreatedAt,
		OrganizationID:       dep.OrganizationID,
		ProjectID:            dep.ProjectID,
		UserID:               dep.UserID,
		IdempotencyKey:       dep.IdempotencyKey,
		Status:               dep.Status,
		ExternalID:           dep.ExternalID,
		ExternalURL:          dep.ExternalURL,
		GithubRepo:           dep.GithubRepo,
		GithubPr:             dep.GithubPr,
		GithubSha:            dep.GithubSha,
		ClonedFrom:           dep.ClonedFrom,
		Packages:             dep.Packages,
		Openapiv3Assets:      dep.Openapiv3Assets,
		Openapiv3ToolCount:   dep.Openapiv3ToolCount,
		FunctionsToolCount:   dep.FunctionsToolCount,
		ExternalMcpToolCount: dep.ExternalMcpToolCount,
		FunctionsAssets:      dep.FunctionsAssets,
	}, nil
}

func (s *Service) GetDeploymentLogs(ctx context.Context, form *gen.GetDeploymentLogsPayload) (res *gen.GetDeploymentLogsResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(form.DeploymentID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "bad deployment id").LogError(ctx, s.logger)
	}

	var cursorSeq pgtype.Int8
	if form.Cursor != nil && *form.Cursor != "" {
		seq, _, err := decodeCursor(*form.Cursor)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
		}
		cursorSeq = pgtype.Int8{Int64: seq, Valid: true}
	}

	rows, err := s.repo.GetDeploymentLogs(ctx, repo.GetDeploymentLogsParams{
		DeploymentID: id,
		ProjectID:    *authCtx.ProjectID,
		CursorSeq:    cursorSeq,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error getting deployment logs").LogError(ctx, s.logger)
	}

	status := "unknown"
	if len(rows) > 0 {
		status = rows[0].Status
	}

	items := make([]*gen.DeploymentLogEvent, 0, len(rows))
	for _, r := range rows {
		var attachmentID *string
		if r.AttachmentID.Valid {
			attachmentID = new(r.AttachmentID.UUID.String())
		}
		items = append(items, &gen.DeploymentLogEvent{
			ID:             r.ID.String(),
			Event:          r.Event,
			Message:        r.Message,
			AttachmentID:   attachmentID,
			AttachmentType: conv.FromPGText[string](r.AttachmentType),
			CreatedAt:      r.CreatedAt.Time.Format(time.RFC3339),
		})
	}

	var nextCursor *string
	limit := 50
	if len(rows) >= limit+1 {
		nextCursor = new(encodeCursor(rows[limit].Seq, rows[limit].ID))
		items = items[:limit]
	}

	return &gen.GetDeploymentLogsResult{
		Events:     items,
		Status:     status,
		NextCursor: nextCursor,
	}, nil
}

func (s *Service) GetLatestDeployment(ctx context.Context, _ *gen.GetLatestDeploymentPayload) (res *gen.GetLatestDeploymentResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing deployments").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error {
		return dbtx.Rollback(ctx)
	})

	tx := s.repo.WithTx(dbtx)

	id, err := tx.GetLatestDeploymentID(ctx, *authCtx.ProjectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return &gen.GetLatestDeploymentResult{
				Deployment: nil,
			}, nil
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error getting latest deployment id").LogError(ctx, s.logger)
	}

	if id == uuid.Nil {
		return &gen.GetLatestDeploymentResult{
			Deployment: nil,
		}, nil
	}

	dep, err := mv.DescribeDeployment(ctx, s.logger, tx, mv.ProjectID(*authCtx.ProjectID), mv.DeploymentID(id))
	if err != nil {
		return nil, err
	}

	return &gen.GetLatestDeploymentResult{
		Deployment: dep,
	}, nil
}

func (s *Service) GetActiveDeployment(ctx context.Context, _ *gen.GetActiveDeploymentPayload) (res *gen.GetActiveDeploymentResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing deployments").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error {
		return dbtx.Rollback(ctx)
	})

	tx := s.repo.WithTx(dbtx)

	id, err := tx.GetActiveDeploymentID(ctx, *authCtx.ProjectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return &gen.GetActiveDeploymentResult{
				Deployment: nil,
			}, nil
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error getting active deployment id").LogError(ctx, s.logger)
	}

	if id == uuid.Nil {
		return &gen.GetActiveDeploymentResult{
			Deployment: nil,
		}, nil
	}

	dep, err := mv.DescribeDeployment(ctx, s.logger, tx, mv.ProjectID(*authCtx.ProjectID), mv.DeploymentID(id))
	if err != nil {
		return nil, err
	}

	return &gen.GetActiveDeploymentResult{
		Deployment: dep,
	}, nil
}

func (s *Service) ListDeployments(ctx context.Context, form *gen.ListDeploymentsPayload) (res *gen.ListDeploymentResult, err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Read()); err != nil {
		return nil, err
	}

	var cursor uuid.NullUUID
	if form.Cursor != nil {
		c, err := uuid.Parse(*form.Cursor)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "invalid cursor").LogError(ctx, s.logger)
		}

		cursor = uuid.NullUUID{UUID: c, Valid: true}
	}

	rows, err := s.repo.ListDeployments(ctx, repo.ListDeploymentsParams{
		ProjectID: *authCtx.ProjectID,
		Cursor:    cursor,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error listing deployments").LogError(ctx, s.logger)
	}

	items := make([]*gen.DeploymentSummary, 0, len(rows))
	for _, r := range rows {
		items = append(items, &gen.DeploymentSummary{
			ID:                    r.ID.String(),
			UserID:                r.UserID,
			Status:                r.Status,
			CreatedAt:             r.CreatedAt.Time.Format(time.RFC3339),
			Openapiv3AssetCount:   r.Openapiv3AssetCount,
			Openapiv3ToolCount:    r.Openapiv3ToolCount,
			FunctionsAssetCount:   r.FunctionsAssetCount,
			FunctionsToolCount:    r.FunctionsToolCount,
			ExternalMcpAssetCount: new(int64(0)),
			ExternalMcpToolCount:  new(int64(0)),
		})
	}

	var nextCursor *string
	limit := 50
	if len(items) >= limit+1 {
		nextCursor = new(items[limit].ID)
		items = items[:limit]
	}

	return &gen.ListDeploymentResult{
		NextCursor: nextCursor,
		Items:      items,
	}, nil
}

func (s *Service) CreateDeployment(ctx context.Context, form *gen.CreateDeploymentPayload) (*gen.CreateDeploymentResult, error) {
	logger := s.logger
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	organizationID := authCtx.ActiveOrganizationID
	projectID := *authCtx.ProjectID

	if err := validateIdempotencyKey(form.IdempotencyKey); err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid idempotency key: %s", constants.DeploymentIdempotencyKeyMessage).LogWarn(ctx, logger)
	}

	if !s.functionsAvailable && len(form.Functions) > 0 {
		return nil, functionsDisabledError(ctx, logger)
	}

	span := trace.SpanFromContext(ctx)
	span.SetAttributes(
		attr.OrganizationID(organizationID),
		attr.ProjectID(projectID.String()),
		attr.UserID(authCtx.UserID),
		attr.SessionID(conv.PtrValOr(authCtx.SessionID, "")),
	)

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing deployments").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error {
		return dbtx.Rollback(ctx)
	})

	tx := s.repo.WithTx(dbtx)

	newOpenAPIAssets := make([]upsertOpenAPIv3, 0, len(form.Openapiv3Assets))
	for _, add := range form.Openapiv3Assets {
		assetID, err := uuid.Parse(add.AssetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "error parsing openapi asset id").LogError(ctx, s.logger)
		}

		newOpenAPIAssets = append(newOpenAPIAssets, upsertOpenAPIv3{
			assetID: assetID,
			name:    add.Name,
			slug:    string(add.Slug),
		})
	}

	newFunctions := make([]upsertFunctions, 0, len(form.Functions))
	for _, add := range form.Functions {
		assetID, err := uuid.Parse(add.AssetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "error parsing functions asset id").LogError(ctx, s.logger)
		}

		newFunctions = append(newFunctions, upsertFunctions{
			assetID:   assetID,
			name:      add.Name,
			slug:      string(add.Slug),
			runtime:   add.Runtime,
			memoryMiB: add.MemoryMib,
			scale:     add.Scale,
		})
	}

	if len(newOpenAPIAssets) == 0 && len(newFunctions) == 0 {
		return nil, oops.E(oops.CodeInvalid, nil, "at least one openapi document or functions file is required").LogError(ctx, logger)
	}

	newID, err := createDeployment(
		ctx, s.tracer, logger, tx,
		IdempotencyKey(&form.IdempotencyKey),
		deploymentFields{
			projectID:      projectID,
			userID:         authCtx.UserID,
			organizationID: authCtx.ActiveOrganizationID,
			externalID:     conv.PtrValOr(form.ExternalID, ""),
			externalURL:    conv.PtrValOr(form.ExternalURL, ""),
			githubRepo:     conv.PtrValOr(form.GithubRepo, ""),
			githubPr:       conv.PtrValOr(form.GithubPr, ""),
			githubSha:      conv.PtrValOr(form.GithubSha, ""),
		},
		newOpenAPIAssets,
		newFunctions,
	)
	if err != nil {
		return nil, err
	}

	logger = logger.With(attr.SlogDeploymentID(newID.String()))
	span.SetAttributes(attr.DeploymentID(newID.String()))

	dep, err := mv.DescribeDeployment(ctx, logger, tx, mv.ProjectID(projectID), mv.DeploymentID(newID))
	if err != nil {
		return nil, err
	}

	if err := s.audit.LogDeploymentCreate(ctx, dbtx, audit.LogDeploymentCreateEvent{
		OrganizationID:   organizationID,
		ProjectID:        projectID,
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,
		DeploymentURN:    urn.NewDeployment(newID),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error adding deployment creation audit log").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving deployment").LogError(ctx, logger)
	}

	status := dep.Status
	if status == "created" {
		s, err := s.startDeployment(ctx, logger, projectID, newID, dep, form.NonBlocking != nil && *form.NonBlocking)
		if err != nil {
			return nil, err
		}

		status = s
		if status == "" {
			return nil, oops.E(oops.CodeInvariantViolation, nil, "error resolving deployment status").LogError(ctx, logger)
		}

		dep.Status = status
	}

	// Re-read the deployment to get the latest status, tool count etc
	dep, err = mv.DescribeDeployment(ctx, logger, s.repo, mv.ProjectID(projectID), mv.DeploymentID(newID))
	if err != nil {
		return nil, err
	}

	s.captureDeploymentProcessedEvent(ctx, logger, authCtx.OrganizationSlug, *authCtx.ProjectSlug, "create", dep, nil)

	return &gen.CreateDeploymentResult{
		Deployment: dep,
	}, nil
}

func (s *Service) Evolve(ctx context.Context, form *gen.EvolvePayload) (*gen.EvolveResult, error) {
	span := trace.SpanFromContext(ctx)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	organizationID := authCtx.ActiveOrganizationID
	projectID := *authCtx.ProjectID

	logger := s.logger.With(attr.SlogProjectID(projectID.String()), attr.SlogOrganizationID(organizationID))
	span.SetAttributes(attr.ProjectID(projectID.String()), attr.OrganizationID(organizationID))

	// Only new function sources are refused. Excluding functions still works,
	// and functions carried over from the previous deployment fail the new
	// deployment when it tries to deploy their runners.
	if !s.functionsAvailable && len(form.UpsertFunctions) > 0 {
		return nil, functionsDisabledError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing deployments").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error {
		return dbtx.Rollback(ctx)
	})

	tx := s.repo.WithTx(dbtx)

	openapiv3ToUpsert := make([]upsertOpenAPIv3, 0, len(form.UpsertOpenapiv3Assets))
	for _, add := range form.UpsertOpenapiv3Assets {
		assetID, err := uuid.Parse(add.AssetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "error parsing openapiv3 asset id to upsert").LogError(ctx, s.logger)
		}

		openapiv3ToUpsert = append(openapiv3ToUpsert, upsertOpenAPIv3{
			assetID: assetID,
			name:    add.Name,
			slug:    string(add.Slug),
		})
	}

	openapiv3ToExclude := make([]uuid.UUID, 0, len(form.ExcludeOpenapiv3Assets))
	for _, assetID := range form.ExcludeOpenapiv3Assets {
		id, err := uuid.Parse(assetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "error parsing openapiv3 asset id to exclude").LogError(ctx, s.logger)
		}
		openapiv3ToExclude = append(openapiv3ToExclude, id)
	}

	functionsToUpsert := make([]upsertFunctions, 0, len(form.UpsertFunctions))
	for _, add := range form.UpsertFunctions {
		assetID, err := uuid.Parse(add.AssetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "error parsing functions asset id to upsert").LogError(ctx, s.logger)
		}

		functionsToUpsert = append(functionsToUpsert, upsertFunctions{
			assetID:   assetID,
			name:      add.Name,
			slug:      string(add.Slug),
			runtime:   add.Runtime,
			memoryMiB: add.MemoryMib,
			scale:     add.Scale,
		})
	}

	functionsToExclude := make([]uuid.UUID, 0, len(form.ExcludeFunctions))
	for _, assetID := range form.ExcludeFunctions {
		id, err := uuid.Parse(assetID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "error parsing functions asset id to exclude").LogError(ctx, s.logger)
		}
		functionsToExclude = append(functionsToExclude, id)
	}

	openapiChanged := len(openapiv3ToUpsert) > 0 || len(openapiv3ToExclude) > 0
	functionsChanged := len(functionsToUpsert) > 0 || len(functionsToExclude) > 0

	if !openapiChanged && !functionsChanged {
		return nil, oops.E(oops.CodeInvalid, nil, "at least one asset to upsert or exclude is required").LogError(ctx, logger)
	}

	var cloneID uuid.UUID
	var previousDeployment *types.Deployment

	latestDeploymentID, err := tx.GetLatestDeploymentID(ctx, projectID)
	switch {
	// 1️⃣ Project has no deployments, we need to create an initial one instead of cloning
	case errors.Is(err, pgx.ErrNoRows), latestDeploymentID == uuid.Nil:
		newID, err := createDeployment(
			ctx, s.tracer, logger, tx,
			IdempotencyKey(nil),
			deploymentFields{
				projectID:      projectID,
				userID:         authCtx.UserID,
				organizationID: authCtx.ActiveOrganizationID,
				externalID:     "",
				externalURL:    "",
				githubRepo:     "",
				githubPr:       "",
				githubSha:      "",
			},
			openapiv3ToUpsert,
			functionsToUpsert,
		)
		if err != nil {
			return nil, err
		}

		ierr := inv.Check("initial deployment state", "deployment id cannot be nil", newID != uuid.Nil)
		if ierr != nil {
			return nil, oops.E(oops.CodeInvariantViolation, ierr, "error cloning deployment").LogError(ctx, logger)
		}

		logger = logger.With(attr.SlogDeploymentID(newID.String()))
		span.SetAttributes(attr.DeploymentID(newID.String()))

		cloneID = newID
	// 2️⃣ Something went wrong querying for the latest deployment
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "error getting latest deployment").LogError(ctx, logger)
	// 3️⃣ We found a latest deployment, we need to clone it
	default:
		previousDeployment, err = mv.DescribeDeployment(ctx, logger, tx, mv.ProjectID(projectID), mv.DeploymentID(latestDeploymentID))
		if err != nil {
			return nil, err
		}

		newID, err := cloneDeployment(
			ctx, s.tracer, logger, tx,
			ProjectID(projectID), DeploymentID(latestDeploymentID),
			openapiv3ToUpsert,
			functionsToUpsert,
			openapiv3ToExclude,
			functionsToExclude,
		)
		if err != nil {
			if _, ok := errors.AsType[*oops.ShareableError](err); ok {
				return nil, err
			}
			return nil, oops.E(oops.CodeUnexpected, err, "error cloning deployment").LogError(ctx, logger)
		}

		ierr := inv.Check("cloned deployment state", "deployment id cannot be nil", newID != uuid.Nil)
		if ierr != nil {
			return nil, oops.E(oops.CodeInvariantViolation, ierr, "error cloning deployment").LogError(ctx, logger)
		}

		logger = logger.With(attr.SlogDeploymentID(newID.String()))
		span.SetAttributes(attr.DeploymentID(newID.String()))

		cloneID = newID
	}

	dep, err := mv.DescribeDeployment(ctx, logger, tx, mv.ProjectID(projectID), mv.DeploymentID(cloneID))
	if err != nil {
		return nil, err
	}

	if err := s.audit.LogDeploymentEvolve(ctx, dbtx, audit.LogDeploymentEvolveEvent{
		OrganizationID: organizationID,
		ProjectID:      projectID,

		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName: authCtx.Email,
		ActorSlug:        nil,

		DeploymentURN: urn.NewDeployment(cloneID),

		Ancestor: previousDeployment,
		Current:  dep,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error adding deployment evolve audit log").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving deployment").LogError(ctx, logger)
	}

	status := dep.Status
	if status == "created" {
		s, err := s.startDeployment(ctx, logger, projectID, cloneID, dep, form.NonBlocking != nil && *form.NonBlocking)
		if err != nil {
			return nil, err
		}

		status = s
		if status == "" {
			return nil, oops.E(oops.CodeInvariantViolation, nil, "unable to resolve deployment status").LogError(ctx, logger)
		}

		dep.Status = status
	}

	// Re-read the deployment to get the latest status, tool count etc
	dep, err = mv.DescribeDeployment(ctx, logger, s.repo, mv.ProjectID(projectID), mv.DeploymentID(cloneID))
	if err != nil {
		return nil, err
	}

	s.captureDeploymentProcessedEvent(ctx, logger, authCtx.OrganizationSlug, *authCtx.ProjectSlug, "evolve", dep, previousDeployment)

	return &gen.EvolveResult{Deployment: dep}, nil
}

// PrepareRedeploy clones and audits a project snapshot in the caller transaction.
// The caller must commit before processing; this method starts no workflows.
func (s *Service) PrepareRedeploy(ctx context.Context, dbtx pgx.Tx, payload *gen.RedeployPayload) (*types.Deployment, error) {
	span := trace.SpanFromContext(ctx)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	if payload == nil || payload.DeploymentID == "" {
		return nil, oops.E(oops.CodeInvalid, nil, "deployment id is required").LogError(ctx, s.logger)
	}

	organizationID := authCtx.ActiveOrganizationID
	projectID := *authCtx.ProjectID

	logger := s.logger.With(attr.SlogProjectID(projectID.String()), attr.SlogOrganizationID(organizationID))
	span.SetAttributes(attr.ProjectID(projectID.String()))

	deploymentID, err := uuid.Parse(payload.DeploymentID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid deployment id").LogError(ctx, logger)
	}

	return prepareRedeploy(ctx, s.tracer, logger, s.audit, dbtx, redeployRequest{
		OrganizationID:     organizationID,
		ProjectID:          projectID,
		SourceDeploymentID: deploymentID,
		Actor:              urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		ActorDisplayName:   authCtx.Email,
	})
}

// redeployRequest names the deployment to clone and who is cloning it.
type redeployRequest struct {
	// OrganizationID owns the project; it scopes the audit entry.
	OrganizationID string

	// ProjectID must own SourceDeploymentID.
	ProjectID uuid.UUID

	// SourceDeploymentID is the deployment cloned.
	SourceDeploymentID uuid.UUID

	// Actor is who the audit entry names.
	Actor urn.Principal

	// ActorDisplayName is how the audit entry renders Actor.
	ActorDisplayName *string
}

// prepareRedeploy clones a deployment and records the audit entry in the
// caller's transaction. Authorizing the caller is the caller's job.
func prepareRedeploy(ctx context.Context, tracer trace.Tracer, logger *slog.Logger, auditLogger *audit.Logger, dbtx pgx.Tx, req redeployRequest) (*types.Deployment, error) {
	if dbtx == nil {
		return nil, oops.E(oops.CodeInvalid, nil, "transaction is required").LogError(ctx, logger)
	}

	span := trace.SpanFromContext(ctx)
	tx := repo.New(dbtx)

	if _, err := mv.DescribeDeployment(ctx, logger, tx, mv.ProjectID(req.ProjectID), mv.DeploymentID(req.SourceDeploymentID)); err != nil {
		return nil, err
	}

	newID, err := cloneDeployment(
		ctx, tracer, logger, tx,
		ProjectID(req.ProjectID), DeploymentID(req.SourceDeploymentID),
		[]upsertOpenAPIv3{},
		[]upsertFunctions{},
		[]uuid.UUID{},
		[]uuid.UUID{},
	)
	if err != nil {
		if _, ok := errors.AsType[*oops.ShareableError](err); ok {
			return nil, err
		}
		return nil, oops.E(oops.CodeUnexpected, err, "error cloning deployment").LogError(ctx, logger)
	}

	ierr := inv.Check("cloned deployment state", "deployment id cannot be nil", newID != uuid.Nil)
	if ierr != nil {
		return nil, oops.E(oops.CodeInvariantViolation, ierr, "error cloning deployment").LogError(ctx, logger)
	}

	logger = logger.With(attr.SlogDeploymentID(newID.String()))
	span.SetAttributes(attr.DeploymentID(newID.String()))

	dep, err := mv.DescribeDeployment(ctx, logger, tx, mv.ProjectID(req.ProjectID), mv.DeploymentID(newID))
	if err != nil {
		return nil, err
	}

	if err := auditLogger.LogDeploymentRedeploy(ctx, dbtx, audit.LogDeploymentRedeployEvent{
		OrganizationID: req.OrganizationID,
		ProjectID:      req.ProjectID,

		Actor:            req.Actor,
		ActorDisplayName: req.ActorDisplayName,
		ActorSlug:        nil,

		DeploymentURN: urn.NewDeployment(newID),

		SourceDeploymentURN: urn.NewDeployment(req.SourceDeploymentID),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error adding deployment redeploy audit log").LogError(ctx, logger)
	}

	return dep, nil
}

// ProcessRedeploy reads a committed deployment and processes it if still created.
// It never clones; repeated dispatch uses the existing deployment workflow ID.
func (s *Service) ProcessRedeploy(ctx context.Context, deploymentID string) (*gen.RedeployResult, error) {
	return s.processRedeploy(ctx, deploymentID, false, nil)
}

// DispatchRedeploy starts processing without waiting for the workflow. Promotion
// must still match expectedActive; uuid.Nil means no active deployment existed.
func (s *Service) DispatchRedeploy(ctx context.Context, deploymentID string, expectedActive uuid.UUID) (*gen.RedeployResult, error) {
	return s.processRedeploy(ctx, deploymentID, true, &expectedActive)
}

func (s *Service) processRedeploy(ctx context.Context, deploymentID string, nonBlocking bool, expectedActive *uuid.UUID) (*gen.RedeployResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}

	id, err := uuid.Parse(deploymentID)
	if err != nil {
		return nil, oops.E(oops.CodeInvalid, err, "invalid deployment id").LogError(ctx, s.logger)
	}

	projectID := *authCtx.ProjectID
	logger := s.logger.With(
		attr.SlogProjectID(projectID.String()),
		attr.SlogOrganizationID(authCtx.ActiveOrganizationID),
		attr.SlogDeploymentID(id.String()),
	)

	dep, err := mv.DescribeDeployment(ctx, logger, s.repo, mv.ProjectID(projectID), mv.DeploymentID(id))
	if err != nil {
		return nil, err
	}

	if dep == nil {
		return nil, oops.C(oops.CodeNotFound)
	}

	if dep.Status == "created" {
		status, err := startDeploymentWithExpectedActive(ctx, s.temporalEnv, logger, projectID, id, dep, nonBlocking, expectedActive)
		if err != nil {
			return nil, err
		}
		if status == "" {
			return nil, oops.E(oops.CodeInvariantViolation, nil, "unable to resolve deployment status").LogError(ctx, logger)
		}

		dep.Status = status
	}

	projectSlug := ""
	if authCtx.ProjectSlug != nil {
		projectSlug = *authCtx.ProjectSlug
	}
	s.captureDeploymentProcessedEvent(ctx, logger, authCtx.OrganizationSlug, projectSlug, "redeploy", dep, nil)

	return &gen.RedeployResult{Deployment: dep}, nil
}

func (s *Service) Redeploy(ctx context.Context, payload *gen.RedeployPayload) (*gen.RedeployResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Project(authz.ProjectIDOf(*authCtx.ProjectID)).Write()); err != nil {
		return nil, err
	}
	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error accessing deployments").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error {
		return dbtx.Rollback(ctx)
	})

	dep, err := s.PrepareRedeploy(ctx, dbtx, payload)
	if err != nil {
		return nil, err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "error saving deployment").LogError(ctx, s.logger)
	}

	return s.ProcessRedeploy(ctx, dep.ID)
}

func (s *Service) startDeployment(ctx context.Context, logger *slog.Logger, projectID uuid.UUID, deploymentID uuid.UUID, dep *types.Deployment, nonBlocking bool) (string, error) {
	return startDeploymentWithExpectedActive(ctx, s.temporalEnv, logger, projectID, deploymentID, dep, nonBlocking, nil)
}

func startDeploymentWithExpectedActive(ctx context.Context, temporalEnv *temporal.Environment, logger *slog.Logger, projectID uuid.UUID, deploymentID uuid.UUID, dep *types.Deployment, nonBlocking bool, expectedActive *uuid.UUID) (string, error) {
	defer func() {
		logger.InfoContext(ctx, "starting project-scoped functions reaper")
		_, err := background.ExecuteProjectFunctionsReaperWorkflow(ctx, temporalEnv, projectID)
		if err != nil && !temporalSDK.IsWorkflowExecutionAlreadyStartedError(err) {
			logger.ErrorContext(
				ctx, "failed to start project-scoped functions reaper workflow",
				attr.SlogError(err),
			)
		}
	}()

	wr, err := background.ExecuteProcessDeploymentWorkflow(ctx, temporalEnv, background.ProcessDeploymentWorkflowParams{
		ProjectID:                  projectID,
		DeploymentID:               deploymentID,
		IdempotencyKey:             conv.PtrValOr(dep.IdempotencyKey, ""),
		ExpectedActiveDeploymentID: expectedActive,
	})
	if err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error starting deployment").LogError(ctx, logger)
	}

	if nonBlocking {
		return dep.Status, nil
	}

	var res background.ProcessDeploymentWorkflowResult
	if err := wr.Get(ctx, &res); err != nil {
		return "", oops.E(oops.CodeUnexpected, err, "error getting deployment status").LogError(ctx, logger)
	}

	logger.InfoContext(ctx, "processed deployment", attr.SlogDeploymentID(deploymentID.String()), attr.SlogDeploymentStatus(res.Status), attr.SlogProjectID(projectID.String()))

	return res.Status, nil
}

func (s *Service) captureDeploymentProcessedEvent(
	ctx context.Context,
	logger *slog.Logger,
	organizationSlug string,
	projectSlug string,
	deploymentType string,
	dep *types.Deployment,
	previousDeployment *types.Deployment,
) {
	prevDeploymentHasFunctions := previousDeployment != nil && len(previousDeployment.FunctionsAssets) > 0
	firstDeploymentWithFunctions := !prevDeploymentHasFunctions && len(dep.FunctionsAssets) > 0

	properties := map[string]any{
		"deployment_id":                   dep.ID,
		"project_id":                      dep.ProjectID,
		"organization_id":                 dep.OrganizationID,
		"organization_slug":               organizationSlug,
		"project_slug":                    projectSlug,
		"deployment_type":                 deploymentType,
		"status":                          dep.Status,
		"openapiv3_tool_count":            dep.Openapiv3ToolCount,
		"functions_tool_count":            dep.FunctionsToolCount,
		"functions_asset_count":           len(dep.FunctionsAssets),
		"openapiv3_asset_count":           len(dep.Openapiv3Assets),
		"first_deployment_with_functions": firstDeploymentWithFunctions,
		"logs_url":                        s.siteURL.JoinPath(organizationSlug, projectSlug, "deployments", dep.ID).String(),
	}

	if previousDeployment != nil {
		properties["previous_status"] = previousDeployment.Status
		properties["previous_openapiv3_tool_count"] = previousDeployment.Openapiv3ToolCount
		properties["previous_functions_tool_count"] = previousDeployment.FunctionsToolCount
		properties["previous_functions_asset_count"] = len(previousDeployment.FunctionsAssets)
		properties["previous_openapiv3_asset_count"] = len(previousDeployment.Openapiv3Assets)
	}

	if err := s.posthog.CaptureEvent(ctx, "deployment_processed", dep.ID, properties); err != nil {
		logger.ErrorContext(ctx, "error capturing deployment_processed event", attr.SlogError(err))
	}
}

// functionsDisabledError refuses a request that adds function sources on a
// deployment that runs with the disabled Functions provider.
func functionsDisabledError(ctx context.Context, logger *slog.Logger) error {
	return oops.E(oops.CodeNotImplemented, functions.ErrFunctionsDisabled, "%s", functions.ErrFunctionsDisabled.Error()).LogWarn(ctx, logger)
}
