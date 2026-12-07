package deployments

import (
	"context"
	"errors"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/openapi"
)

type IdempotencyKey *string
type DeploymentID uuid.UUID
type ProjectID uuid.UUID

type upsertOpenAPIv3 struct {
	assetID uuid.UUID
	name    string
	slug    string
}

type upsertFunctions struct {
	assetID   uuid.UUID
	name      string
	slug      string
	runtime   string
	memoryMiB *uint
	scale     *uint
}

type deploymentFields struct {
	projectID      uuid.UUID
	userID         string
	organizationID string
	githubRepo     string
	githubPr       string
	githubSha      string
	externalID     string
	externalURL    string
}

func createDeployment(
	ctx context.Context,
	tracer trace.Tracer,
	logger *slog.Logger,
	tx *repo.Queries,
	idempotencyKey IdempotencyKey,
	fields deploymentFields,
	openAPIv3ToUpsert []upsertOpenAPIv3,
	functionsToUpsert []upsertFunctions,
) (uuid.UUID, error) {
	ctx, span := tracer.Start(ctx, "createDeployment")
	defer span.End()
	defer span.SetStatus(codes.Ok, "deployment created")
	key := conv.PtrValOr(idempotencyKey, "")
	if key == "" {
		key = uuid.New().String()
	}

	if err := validateUpserts(openAPIv3ToUpsert, functionsToUpsert); err != nil {
		return uuid.Nil, oops.E(oops.CodeInvalid, err, "one or more deployment assets are invalid:\n%s", err.Error()).LogError(ctx, logger)
	}

	cmd, err := tx.CreateDeployment(ctx, repo.CreateDeploymentParams{
		ProjectID:      fields.projectID,
		UserID:         fields.userID,
		OrganizationID: fields.organizationID,
		IdempotencyKey: key,

		GithubRepo:  conv.ToPGTextEmpty(fields.githubRepo),
		GithubPr:    conv.ToPGTextEmpty(fields.githubPr),
		GithubSha:   conv.ToPGTextEmpty(fields.githubSha),
		ExternalID:  conv.ToPGTextEmpty(fields.externalID),
		ExternalUrl: conv.ToPGTextEmpty(fields.externalURL),
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error creating deployment").LogError(ctx, logger)
	}

	created := cmd.RowsAffected() > 0

	d, err := tx.GetDeploymentByIdempotencyKey(ctx, repo.GetDeploymentByIdempotencyKeyParams{
		IdempotencyKey: key,
		ProjectID:      fields.projectID,
	})
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error reading deployment").LogError(ctx, logger)
	}

	newID := d.Deployment.ID
	if !created {
		return newID, nil
	}

	logger = logger.With(attr.SlogDeploymentID(d.Deployment.ID.String()))
	span.SetAttributes(attr.DeploymentID(d.Deployment.ID.String()))

	aerr := amendDeployment(
		ctx,
		logger,
		tx,
		DeploymentID(newID),
		openAPIv3ToUpsert,
		functionsToUpsert,
	)
	if aerr != nil {
		return uuid.Nil, aerr
	}

	if err := checkOpenAPIv3DocumentLimit(ctx, logger, tx, fields.projectID, newID); err != nil {
		return uuid.Nil, err
	}

	_, err = tx.TransitionDeployment(ctx, repo.TransitionDeploymentParams{
		DeploymentID: newID,
		ProjectID:    fields.projectID,
		Status:       "created",
		Event:        "deployment:created",
		Message:      "Deployment created",
	})
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error logging deployment creation").LogError(ctx, logger)
	}

	return newID, nil
}

func cloneDeployment(
	ctx context.Context,
	tracer trace.Tracer,
	logger *slog.Logger,
	depRepo *repo.Queries,
	projectID ProjectID,
	srcDeploymentID DeploymentID,
	openAPIv3ToUpsert []upsertOpenAPIv3,
	functionsToUpsert []upsertFunctions,
	openAPIv3ToExclude []uuid.UUID,
	functionsToExclude []uuid.UUID,
) (uuid.UUID, error) {
	ctx, span := tracer.Start(ctx, "cloneDeployment")
	defer span.End()
	defer span.SetStatus(codes.Ok, "deployment cloned")

	if err := validateUpserts(openAPIv3ToUpsert, functionsToUpsert); err != nil {
		return uuid.Nil, oops.E(oops.CodeInvalid, err, "one or more deployment assets are invalid:\n%s", err.Error()).LogError(ctx, logger)
	}

	srcDepID := uuid.UUID(srcDeploymentID)
	projID := uuid.UUID(projectID)

	newID, err := depRepo.CloneDeployment(ctx, repo.CloneDeploymentParams{
		ID:        srcDepID,
		ProjectID: projID,
	})
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error cloning deployment").LogError(ctx, logger)
	}

	logger = logger.With(attr.SlogDeploymentID(newID.String()))
	span.SetAttributes(attr.DeploymentID(newID.String()))

	_, err = depRepo.CloneDeploymentOpenAPIv3Assets(ctx, repo.CloneDeploymentOpenAPIv3AssetsParams{
		OriginalDeploymentID: srcDepID,
		CloneDeploymentID:    newID,
		ExcludedIds:          openAPIv3ToExclude,
	})
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error cloning deployment openapi v3 assets").LogError(ctx, logger)
	}

	_, err = depRepo.CloneDeploymentFunctionsAssets(ctx, repo.CloneDeploymentFunctionsAssetsParams{
		OriginalDeploymentID: srcDepID,
		CloneDeploymentID:    newID,
		ExcludedIds:          functionsToExclude,
		DefaultScale:         constants.DefaultFunctionScale,
		DefaultMemoryMib:     constants.DefaultFunctionMemoryMiB,
	})
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error cloning deployment functions assets").LogError(ctx, logger)
	}

	err = amendDeployment(ctx, logger, depRepo, DeploymentID(newID), openAPIv3ToUpsert, functionsToUpsert)
	if err != nil {
		return uuid.Nil, err
	}

	if err := checkOpenAPIv3DocumentLimit(ctx, logger, depRepo, projID, newID); err != nil {
		return uuid.Nil, err
	}

	_, err = depRepo.TransitionDeployment(ctx, repo.TransitionDeploymentParams{
		DeploymentID: newID,
		ProjectID:    projID,
		Status:       "created",
		Event:        "deployment:created",
		Message:      "Deployment created",
	})
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeUnexpected, err, "error logging deployment creation").LogError(ctx, logger)
	}

	return newID, nil
}

func amendDeployment(
	ctx context.Context,
	logger *slog.Logger,
	depRepo *repo.Queries,
	deploymentID DeploymentID,
	openAPIv3ToUpsert []upsertOpenAPIv3,
	functionsToUpsert []upsertFunctions,
) error {
	id := uuid.UUID(deploymentID)

	for _, a := range openAPIv3ToUpsert {
		_, err := depRepo.UpsertDeploymentOpenAPIv3Asset(ctx, repo.UpsertDeploymentOpenAPIv3AssetParams{
			DeploymentID: id,
			AssetID:      a.assetID,
			Name:         a.name,
			Slug:         a.slug,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeUnexpected, err, "error adding deployment openapi v3 asset").LogError(ctx, logger)
		}
	}

	for _, a := range functionsToUpsert {
		var mem pgtype.Int4
		if a.memoryMiB != nil {
			v, _ := conv.ClampedUintToInt32(*a.memoryMiB)
			mem = pgtype.Int4{Int32: max(0, v), Valid: true}
		}

		var scale pgtype.Int4
		if a.scale != nil {
			v, _ := conv.ClampedUintToInt32(*a.scale)
			scale = pgtype.Int4{Int32: max(0, v), Valid: true}
		}

		_, err := depRepo.UpsertDeploymentFunctionsAsset(ctx, repo.UpsertDeploymentFunctionsAssetParams{
			DeploymentID: id,
			AssetID:      a.assetID,
			Name:         a.name,
			Slug:         a.slug,
			Runtime:      a.runtime,
			MemoryMib:    mem,
			Scale:        scale,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeUnexpected, err, "error adding deployment functions asset").LogError(ctx, logger)
		}
	}

	return nil
}

func checkOpenAPIv3DocumentLimit(
	ctx context.Context,
	logger *slog.Logger,
	depRepo *repo.Queries,
	projectID uuid.UUID,
	deploymentID uuid.UUID,
) error {
	docs, err := depRepo.ListProjectDeploymentOpenAPIv3(ctx, repo.ListProjectDeploymentOpenAPIv3Params{
		DeploymentID: deploymentID,
		ProjectID:    projectID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error counting deployment openapi v3 assets").LogError(ctx, logger)
	}
	if len(docs) > openapi.MaxDocumentsPerDeployment {
		return oops.E(
			oops.CodeInvalid,
			openapi.ErrDocumentLimitExceeded,
			"deployment exceeds the maximum of %d OpenAPI documents",
			openapi.MaxDocumentsPerDeployment,
		).LogWarn(ctx, logger)
	}
	return nil
}
