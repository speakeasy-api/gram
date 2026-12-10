package activities

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"runtime"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sourcegraph/conc/pool"
	"go.temporal.io/sdk/temporal"

	assetsrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deployments/events"
	"github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/functions"
	funcrepo "github.com/speakeasy-api/gram/server/internal/functions/repo"
	"github.com/speakeasy-api/gram/server/internal/functions/runnerkeys"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

type DeployFunctionRunnersRequest struct {
	ProjectID    uuid.UUID
	DeploymentID uuid.UUID
}

type DeployFunctionRunners struct {
	logger         *slog.Logger
	db             *pgxpool.Pool
	deployer       functions.Deployer
	defaultVersion functions.RunnerVersion
	keys           *runnerkeys.Keys
}

func NewDeployFunctionRunners(
	logger *slog.Logger,
	db *pgxpool.Pool,
	deployer functions.Deployer,
	defaultVersion functions.RunnerVersion,
	keys *runnerkeys.Keys,
) *DeployFunctionRunners {
	return &DeployFunctionRunners{
		logger:         logger.With(attr.SlogComponent("deploy_function_runner")),
		db:             db,
		deployer:       deployer,
		defaultVersion: defaultVersion,
		keys:           keys,
	}
}

func (d *DeployFunctionRunners) Do(ctx context.Context, args DeployFunctionRunnersRequest) error {
	err := d.do(ctx, args)
	if err != nil {
		var serr *oops.ShareableError
		if errors.As(err, &serr) && serr.IsTemporary(ctx) {
			// Temporary errors (e.g. Fly machine startup timeout) are retryable via the Temporal retry policy.
			return err
		}
		return temporal.NewNonRetryableApplicationError("failed to deploy function runners", "deployment_error", err)
	}
	return nil
}

func (d *DeployFunctionRunners) do(ctx context.Context, args DeployFunctionRunnersRequest) error {
	logger := d.logger

	dbtx, err := d.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error starting transaction").LogError(ctx, d.logger)
	}
	defer o11y.NoLogDefer(func() error {
		return dbtx.Rollback(ctx)
	})

	arepo := assetsrepo.New(dbtx)
	drepo := repo.New(dbtx)

	depfuncs, err := drepo.GetDeploymentFunctions(ctx, repo.GetDeploymentFunctionsParams{
		ProjectID:    args.ProjectID,
		DeploymentID: args.DeploymentID,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error fetching deployment functions").LogError(ctx, d.logger)
	}

	ids := make([]uuid.UUID, 0, len(depfuncs))
	assetids := make([]uuid.UUID, 0, len(depfuncs))
	for _, df := range depfuncs {
		ids = append(ids, df.ID)
		assetids = append(assetids, df.AssetID)
	}

	credrows, err := drepo.GetFunctionCredentialsBatch(ctx, repo.GetFunctionCredentialsBatchParams{
		ProjectID:    args.ProjectID,
		DeploymentID: args.DeploymentID,
		FunctionIds:  ids,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error fetching function credentials").LogError(ctx, d.logger)
	}

	creds := make(map[uuid.UUID]repo.GetFunctionCredentialsBatchRow, len(credrows))
	for _, row := range credrows {
		creds[row.FunctionID] = row
	}

	urlrows, err := arepo.GetAssetsByID(ctx, assetsrepo.GetAssetsByIDParams{
		ProjectID: args.ProjectID,
		Ids:       assetids,
	})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "error reading function asset URLs").LogError(ctx, d.logger)
	}

	assetURLs := make(map[uuid.UUID]assetsrepo.GetAssetsByIDRow, len(urlrows))
	for _, row := range urlrows {
		assetURLs[row.ID] = row
	}

	tasks := make([]deployFunctionRunnerTask, 0, len(depfuncs))
	stop := false
	// keyErr is the first preflight error that a retry may clear, such as an
	// organization key that KMS could not reach, or that the customer has to
	// fix. It is returned as is, so Do retries the deployment or reports why
	// the key cannot be used, instead of the generic preflight failure.
	var keyErr error
	for _, fnc := range depfuncs {
		task, err := d.preflightFunction(ctx, logger, args, fnc, creds, assetURLs)
		if err != nil {
			stop = true
			var serr *oops.ShareableError
			if keyErr == nil && errors.As(err, &serr) && (serr.IsTemporary(ctx) || serr.Code == oops.CodeFailedPrecondition) {
				keyErr = err
			}
			continue
		}
		tasks = append(tasks, task)
	}
	if keyErr != nil {
		return keyErr
	}
	if stop {
		return oops.E(oops.CodeInvalid, nil, "one or more functions failed preflight checks").LogError(ctx, d.logger)
	}

	workers := pool.New().WithErrors().WithMaxGoroutines(runtime.GOMAXPROCS(0))
	for _, task := range tasks {
		workers.Go(func() error {
			version := d.resolveRunnerVersion(ctx, logger, task.projectID, task.deploymentID, task.functionID)
			_, err := d.deployer.Deploy(ctx, functions.RunnerDeployRequest{
				Version:      version,
				ProjectID:    task.projectID,
				DeploymentID: task.deploymentID,
				FunctionID:   task.functionID,
				AccessID:     task.accessID,
				Runtime:      task.runtime,
				MemoryMiB:    task.memoryMiB,
				Scale:        task.scale,
				Assets: []functions.RunnerAsset{{
					AssetID:       task.assetID,
					AssetURL:      task.assetURL,
					GuestPath:     "/data/code.zip",
					Mode:          0444,
					SHA256Sum:     task.assetSHA256,
					ContentLength: task.assetSize,
					ContentType:   task.assetContentType,
				}},
				BearerSecret: task.bearerSecret,
			})
			var serr *oops.ShareableError
			switch {
			case errors.Is(err, functions.ErrFunctionsDisabled):
				return fmt.Errorf("deploy function runner: %w", err)
			case errors.As(err, &serr):
				return serr
			case err != nil:
				return oops.E(oops.CodeUnexpected, err, "error deploying function runner").LogError(ctx, d.logger)
			}
			return nil
		})
	}
	if err := workers.Wait(); err != nil {
		if errors.Is(err, functions.ErrFunctionsDisabled) {
			return d.refuseDisabled(ctx, args, err)
		}
		return err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "error committing transaction").LogError(ctx, d.logger)
	}

	return nil
}

type deployFunctionRunnerTask struct {
	projectID        uuid.UUID
	deploymentID     uuid.UUID
	functionID       uuid.UUID
	accessID         uuid.UUID
	runtime          functions.Runtime
	memoryMiB        int
	scale            int
	bearerSecret     string
	assetID          uuid.UUID
	assetURL         *url.URL
	assetSHA256      string
	assetSize        int64
	assetContentType string
}

func (d *DeployFunctionRunners) preflightFunction(
	ctx context.Context,
	logger *slog.Logger,
	args DeployFunctionRunnersRequest,
	fnc repo.DeploymentsFunction,
	credentials map[uuid.UUID]repo.GetFunctionCredentialsBatchRow,
	fncAssets map[uuid.UUID]assetsrepo.GetAssetsByIDRow,
) (deployFunctionRunnerTask, error) {
	var empty deployFunctionRunnerTask

	if !functions.IsSupportedRuntime(fnc.Runtime) {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function has unsupported runtime %q", fnc.Runtime).LogError(ctx, logger)
	}

	fa, ok := fncAssets[fnc.AssetID]
	if !ok {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function is missing asset URL").LogError(ctx, logger)
	}
	if fa.Url == "" {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function has empty asset URL").LogError(ctx, logger)
	}
	if fa.Sha256.String == "" {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function has empty asset integrity hash").LogError(ctx, logger)
	}

	// Operator-set infrastructure overrides win over the customer-supplied
	// (gram.config.ts-driven) values when present.
	mem := int(fnc.MemoryMib.Int32)
	if fnc.MemoryMibOverride.Valid {
		mem = int(fnc.MemoryMibOverride.Int32)
	}
	if mem < 0 || mem > constants.MaxFunctionMemoryMiB {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function has invalid memory configuration").LogError(ctx, logger)
	}

	scale := int(fnc.Scale.Int32)
	if fnc.ScaleOverride.Valid {
		scale = int(fnc.ScaleOverride.Int32)
	}
	if scale < 0 || scale > constants.MaxFunctionScale {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function has invalid scale configuration").LogError(ctx, logger)
	}

	assetURL, err := url.Parse(fa.Url)
	if err != nil {
		return empty, oops.E(oops.CodeInvariantViolation, err, "function has malformed asset URL").LogError(ctx, logger)
	}

	c, ok := credentials[fnc.ID]
	if !ok {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function is missing credentials").LogError(ctx, logger)
	}

	if c.BearerFormat.String == "" {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "malformed credentials generated for function").LogError(ctx, logger)
	}

	sec, err := d.keys.Open(ctx, runnerkeys.Stored{
		OrganizationID: c.OrganizationID,
		Platform:       c.EncryptionKey,
		Org:            c.EncryptionKeyOrgEncrypted,
	})
	if err != nil {
		return empty, runnerkeys.Error(ctx, logger, err, "failed to unseal function credentials")
	}

	if len(sec) == 0 {
		return empty, oops.E(oops.CodeInvariantViolation, nil, "function has empty credentials").LogError(ctx, logger)
	}

	return deployFunctionRunnerTask{
		projectID:        args.ProjectID,
		deploymentID:     args.DeploymentID,
		functionID:       fnc.ID,
		accessID:         c.ID,
		runtime:          functions.Runtime(fnc.Runtime),
		memoryMiB:        mem,
		scale:            scale,
		bearerSecret:     base64.StdEncoding.EncodeToString(sec),
		assetID:          fnc.AssetID,
		assetURL:         assetURL,
		assetSHA256:      fa.Sha256.String,
		assetSize:        fa.ContentLength,
		assetContentType: fa.ContentType,
	}, nil
}

func (d *DeployFunctionRunners) resolveRunnerVersion(
	ctx context.Context,
	logger *slog.Logger,
	projectID uuid.UUID,
	deploymentID uuid.UUID,
	functionID uuid.UUID,
) functions.RunnerVersion {
	pr := funcrepo.New(d.db)
	pinned, err := pr.GetFunctionsRunnerVersion(ctx, funcrepo.GetFunctionsRunnerVersionParams{
		ProjectID:    projectID,
		FunctionID:   functionID,
		DeploymentID: deploymentID,
	})
	if err != nil {
		logger.ErrorContext(ctx, "falling back to default runner version: failed to get functions runner version for project", attr.SlogError(err))
		return d.defaultVersion
	}

	return conv.Default(functions.RunnerVersion(pinned), d.defaultVersion)
}

// refuseDisabled fails a deployment that carries functions on a deployment
// that runs with the disabled Functions provider. It records the reason as a
// deployment log so the failed deployment explains itself, and returns a code
// that is not temporary so Temporal does not retry the activity.
func (d *DeployFunctionRunners) refuseDisabled(ctx context.Context, args DeployFunctionRunnersRequest, cause error) error {
	eventsHandler := events.NewLogHandler()
	logger := slog.New(eventsHandler).With(
		attr.SlogProjectID(args.ProjectID.String()),
		attr.SlogDeploymentID(args.DeploymentID.String()),
	)
	logger.ErrorContext(ctx, functions.ErrFunctionsDisabled.Error())
	if _, err := eventsHandler.Flush(ctx, d.db); err != nil {
		d.logger.ErrorContext(ctx, "flush functions disabled deployment event",
			attr.SlogProjectID(args.ProjectID.String()),
			attr.SlogDeploymentID(args.DeploymentID.String()),
			attr.SlogError(err),
		)
	}

	return oops.E(oops.CodeNotImplemented, cause, "%s", functions.ErrFunctionsDisabled.Error()).LogWarn(ctx, d.logger,
		attr.SlogProjectID(args.ProjectID.String()),
		attr.SlogDeploymentID(args.DeploymentID.String()),
	)
}
