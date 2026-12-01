package deployments_test

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	agen "github.com/speakeasy-api/gram/server/gen/assets"
	gen "github.com/speakeasy-api/gram/server/gen/deployments"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestDeploymentsService_Evolve_InitialDeployment(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Upload OpenAPI asset
	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	// Test evolving when no previous deployments exist (should create initial deployment)
	result, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "initial-doc",
				Slug:    "initial-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve initial deployment")

	require.NotEqual(t, uuid.Nil.String(), result.Deployment.ID, "deployment ID is nil")
	require.Equal(t, "completed", result.Deployment.Status, "deployment status is not completed")
	require.Len(t, result.Deployment.Openapiv3Assets, 1, "expected 1 openapi asset")
	require.Equal(t, "initial-doc", result.Deployment.Openapiv3Assets[0].Name, "unexpected asset name")
	require.Equal(t, "initial-doc", string(result.Deployment.Openapiv3Assets[0].Slug), "unexpected asset slug")

	// Verify tools were generated
	repo := testrepo.New(ti.conn)
	tools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(result.Deployment.ID))
	require.NoError(t, err, "list deployment tools")
	require.Len(t, tools, 5, "expected 5 tools")
}

func TestDeploymentsService_Evolve_NonBlocking(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	result, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		NonBlocking:      new(true),
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "initial-doc",
				Slug:    "initial-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment in non-blocking mode")
	require.NotEqual(t, uuid.Nil.String(), result.Deployment.ID, "deployment ID is nil")
	// Non-blocking returns immediately but the workflow runs concurrently, so
	// the status may be "created", "pending", or "completed" depending on timing.
	require.Contains(t, []string{"created", "pending", "completed"}, result.Deployment.Status,
		"deployment status should be a valid early state")
	require.Len(t, result.Deployment.Openapiv3Assets, 1, "expected 1 openapi asset")
	require.Equal(t, "initial-doc", result.Deployment.Openapiv3Assets[0].Name, "unexpected asset name")

	// Poll until the non-blocking deployment completes
	var finalStatus string
	require.Eventually(t, func() bool {
		dep, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
			ID:               result.Deployment.ID,
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
		})
		if err != nil {
			return false
		}
		finalStatus = dep.Status
		return finalStatus == "completed" || finalStatus == "failed"
	}, 10*time.Second, 100*time.Millisecond, "non-blocking deployment should eventually complete")

	require.Equal(t, "completed", finalStatus, "non-blocking deployment should complete successfully")
}

func TestDeploymentsService_Evolve_UpsertOpenAPIv3(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Create initial deployment
	bs1 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares1, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs1.Len()),
	}, io.NopCloser(bs1))
	require.NoError(t, err, "upload first openapi v3 asset")

	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-initial-deployment-upsert-assets",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares1.Asset.ID,
				Name:    "initial-doc",
				Slug:    "initial-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create initial deployment")
	require.Equal(t, "completed", initial.Deployment.Status, "initial deployment status is not completed")

	// Upload second OpenAPI asset
	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second openapi v3 asset")

	// Evolve deployment to add second asset
	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares2.Asset.ID,
				Name:    "second-doc",
				Slug:    "second-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")

	require.NotEqual(t, initial.Deployment.ID, evolved.Deployment.ID, "evolved deployment should have different ID")
	require.Equal(t, "completed", evolved.Deployment.Status, "evolved deployment status is not completed")
	require.Len(t, evolved.Deployment.Openapiv3Assets, 2, "expected 2 openapi assets")

	// Verify both assets are present
	assetNames := lo.Map(evolved.Deployment.Openapiv3Assets, func(a *types.OpenAPIv3DeploymentAsset, _ int) string {
		return a.Name
	})
	require.ElementsMatch(t, assetNames, []string{"initial-doc", "second-doc"}, "unexpected asset names")
}

func TestDeploymentsService_Evolve_AuditLog(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs1 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares1, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs1.Len()),
	}, io.NopCloser(bs1))
	require.NoError(t, err, "upload first openapi v3 asset")

	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-audit-evolve-initial-deployment",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares1.Asset.ID,
				Name:    "initial-doc",
				Slug:    "initial-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create initial deployment")

	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsEvolve)
	require.NoError(t, err)

	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second openapi v3 asset")

	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares2.Asset.ID,
				Name:    "second-doc",
				Slug:    "second-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err)
	require.NotNil(t, evolved)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionDeploymentsEvolve)
	require.NoError(t, err)
	require.Equal(t, string(audit.ActionDeploymentsEvolve), record.Action)
	require.Equal(t, "deployment", record.SubjectType)
	require.Empty(t, record.SubjectDisplay)
	require.Empty(t, record.SubjectSlug)
	require.Nil(t, record.Metadata)
	require.NotNil(t, record.BeforeSnapshot)
	require.NotNil(t, record.AfterSnapshot)

	beforeSnapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	afterSnapshot, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, initial.Deployment.ID, beforeSnapshot["ID"])
	require.Len(t, beforeSnapshot["Openapiv3Assets"], 1)
	require.Equal(t, evolved.Deployment.ID, afterSnapshot["ID"])
	require.Len(t, afterSnapshot["Openapiv3Assets"], 2)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsEvolve)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
}

func TestDeploymentsService_Evolve_AuditLog_NotWrittenOnFailure(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsEvolve)
	require.NoError(t, err)

	result, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:            nil,
		SessionToken:           nil,
		ProjectSlugInput:       nil,
		DeploymentID:           nil,
		UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.Error(t, err)
	require.Nil(t, result)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsEvolve)
	require.NoError(t, err)
	require.Equal(t, beforeCount, afterCount)
}

func TestDeploymentsService_Evolve_UpsertBadAssets(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Create initial deployment
	bs1 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares1, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs1.Len()),
	}, io.NopCloser(bs1))
	require.NoError(t, err, "upload first openapi v3 asset")

	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-initial-deployment-upsert-bad-assets",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares1.Asset.ID,
				Name:    "initial-doc",
				Slug:    "initial-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create initial deployment")
	require.Equal(t, "completed", initial.Deployment.Status, "initial deployment status is not completed")

	expectedToolCount := initial.Deployment.Openapiv3ToolCount
	require.NotZero(t, expectedToolCount, "initial deployment has incorrect tool count")

	// Upload second OpenAPI asset
	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/invalid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second openapi v3 asset")

	// Evolve deployment to add second asset
	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares2.Asset.ID,
				Name:    "second-doc",
				Slug:    "second-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")

	require.NotEqual(t, initial.Deployment.ID, evolved.Deployment.ID, "evolved deployment should have different ID")
	require.Equal(t, "completed", evolved.Deployment.Status, "evolved deployment status should be completed even if it contains invalid assets")
	require.Equal(t, expectedToolCount, evolved.Deployment.Openapiv3ToolCount, "evolved deployment has incorrect openapi tool count")
	require.Len(t, evolved.Deployment.Openapiv3Assets, 2, "expected 2 openapi assets")

	// Verify both assets are present
	assetNames := lo.Map(evolved.Deployment.Openapiv3Assets, func(a *types.OpenAPIv3DeploymentAsset, _ int) string {
		return a.Name
	})
	require.ElementsMatch(t, assetNames, []string{"initial-doc", "second-doc"}, "unexpected asset names")
}

func TestDeploymentsService_Evolve_ExcludeOpenAPIv3(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Upload two OpenAPI assets
	bs1 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares1, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs1.Len()),
	}, io.NopCloser(bs1))
	require.NoError(t, err, "upload first openapi v3 asset")

	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second openapi v3 asset")

	// Create initial deployment with both assets
	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-initial-deployment-exclude-assets",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares1.Asset.ID,
				Name:    "doc-1",
				Slug:    "doc-1",
			},
			{
				AssetID: ares2.Asset.ID,
				Name:    "doc-2",
				Slug:    "doc-2",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create initial deployment")
	require.Len(t, initial.Deployment.Openapiv3Assets, 2, "expected 2 assets in initial deployment")

	// Evolve deployment to exclude first asset
	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:            nil,
		SessionToken:           nil,
		ProjectSlugInput:       nil,
		DeploymentID:           nil,
		UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{ares1.Asset.ID},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")

	require.NotEqual(t, initial.Deployment.ID, evolved.Deployment.ID, "evolved deployment should have different ID")
	require.Equal(t, "completed", evolved.Deployment.Status, "deployment status is not completed")
	require.Len(t, evolved.Deployment.Openapiv3Assets, 1, "expected 1 openapi asset after exclusion")
	require.Equal(t, "doc-2", evolved.Deployment.Openapiv3Assets[0].Name, "wrong asset remained")
}

func TestDeploymentsService_Evolve_ExcludeSingleOpenAPIv3SourceSharingAsset(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-initial-deployment-exclude-shared-openapi-source",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "doc-1",
				Slug:    "doc-1",
			},
			{
				AssetID: ares.Asset.ID,
				Name:    "doc-2",
				Slug:    "doc-2",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create initial deployment")
	require.Len(t, initial.Deployment.Openapiv3Assets, 2, "expected 2 sources in initial deployment")

	var excludeSourceID string
	for _, source := range initial.Deployment.Openapiv3Assets {
		require.Equal(t, ares.Asset.ID, source.AssetID, "expected sources to share the same underlying asset")
		if source.Name == "doc-1" {
			excludeSourceID = source.ID
		}
	}
	require.NotEmpty(t, excludeSourceID, "could not find source ID to exclude")

	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:            nil,
		SessionToken:           nil,
		ProjectSlugInput:       nil,
		DeploymentID:           nil,
		UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{excludeSourceID},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")

	require.NotEqual(t, initial.Deployment.ID, evolved.Deployment.ID, "evolved deployment should have different ID")
	require.Equal(t, "completed", evolved.Deployment.Status, "deployment status is not completed")
	require.Len(t, evolved.Deployment.Openapiv3Assets, 1, "expected only the selected source to be excluded")
	require.Equal(t, "doc-2", evolved.Deployment.Openapiv3Assets[0].Name, "wrong source remained")
	require.Equal(t, ares.Asset.ID, evolved.Deployment.Openapiv3Assets[0].AssetID, "remaining source should keep the shared asset")
}

func TestDeploymentsService_Evolve_ExcludeAllOpenAPIv3(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Upload two OpenAPI assets
	bs1 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares1, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs1.Len()),
	}, io.NopCloser(bs1))
	require.NoError(t, err, "upload first openapi v3 asset")

	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second openapi v3 asset")

	// Create initial deployment with both assets
	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-initial-deployment-all-excluded",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares1.Asset.ID,
				Name:    "doc-1",
				Slug:    "doc-1",
			},
			{
				AssetID: ares2.Asset.ID,
				Name:    "doc-2",
				Slug:    "doc-2",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create initial deployment")
	require.Len(t, initial.Deployment.Openapiv3Assets, 2, "expected 2 assets in initial deployment")

	// Verify initial deployment has tools
	repo := testrepo.New(ti.conn)
	initialTools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(initial.Deployment.ID))
	require.NoError(t, err, "list initial deployment tools")
	require.NotEmpty(t, initialTools, "expected tools in initial deployment")

	// Evolve deployment to exclude all assets
	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:            nil,
		SessionToken:           nil,
		ProjectSlugInput:       nil,
		DeploymentID:           nil,
		UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{ares1.Asset.ID, ares2.Asset.ID},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")

	require.NotEqual(t, initial.Deployment.ID, evolved.Deployment.ID, "evolved deployment should have different ID")
	require.Equal(t, "completed", evolved.Deployment.Status, "deployment status is not completed")
	require.Empty(t, evolved.Deployment.Openapiv3Assets, "expected 0 openapi assets after excluding all")

	// Verify no tools remain in the deployment
	evolvedTools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(evolved.Deployment.ID))
	require.NoError(t, err, "list evolved deployment tools")
	require.Empty(t, evolvedTools, "expected no tools after excluding all assets")
}

func TestDeploymentsService_Evolve_Validation(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	t.Run("no operations specified", func(t *testing.T) {
		t.Parallel()

		_, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
			ApikeyToken:            nil,
			SessionToken:           nil,
			ProjectSlugInput:       nil,
			DeploymentID:           nil,
			UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
			UpsertFunctions:        []*gen.AddFunctionsForm{},
			ExcludeOpenapiv3Assets: []string{},
			ExcludeFunctions:       []string{},
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "at least one asset to upsert or exclude is required")
	})

	t.Run("invalid asset ID to upsert", func(t *testing.T) {
		t.Parallel()

		_, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
			DeploymentID:     nil,
			UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
				{
					AssetID: "invalid-uuid",
					Name:    "test-doc",
					Slug:    "test-doc",
				},
			},
			UpsertFunctions:        []*gen.AddFunctionsForm{},
			ExcludeOpenapiv3Assets: []string{},
			ExcludeFunctions:       []string{},
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "error parsing openapiv3 asset id to upsert")
	})

	t.Run("invalid asset ID to exclude", func(t *testing.T) {
		t.Parallel()

		_, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
			ApikeyToken:            nil,
			SessionToken:           nil,
			ProjectSlugInput:       nil,
			DeploymentID:           nil,
			UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
			UpsertFunctions:        []*gen.AddFunctionsForm{},
			ExcludeOpenapiv3Assets: []string{"invalid-uuid"},
			ExcludeFunctions:       []string{},
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "error parsing openapiv3 asset id to exclude")
	})

}

func TestDeploymentsService_Evolve_ComplexScenario(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Upload assets for main project using different fixtures
	bs1 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares1, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs1.Len()),
	}, io.NopCloser(bs1))
	require.NoError(t, err, "upload first asset")

	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second asset")

	bs3 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/crm-valid.yaml"))
	ares3, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs3.Len()),
	}, io.NopCloser(bs3))
	require.NoError(t, err, "upload third asset")

	// Create initial deployment with the first and third assets
	initial, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares1.Asset.ID,
				Name:    "doc-1",
				Slug:    "doc-1",
			},
			{
				AssetID: ares3.Asset.ID,
				Name:    "doc-3",
				Slug:    "doc-3",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "create initial deployment")
	require.Len(t, initial.Deployment.Openapiv3Assets, 2, "expected 2 assets in initial")

	// Evolve in one call: add the second asset and exclude the third
	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares2.Asset.ID,
				Name:    "doc-2",
				Slug:    "doc-2",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{ares3.Asset.ID},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment with complex changes")

	require.NotEqual(t, initial.Deployment.ID, evolved.Deployment.ID, "evolved deployment should have different ID")
	require.Equal(t, "completed", evolved.Deployment.Status, "deployment status is not completed")
	require.Len(t, evolved.Deployment.Openapiv3Assets, 2, "expected 2 assets after evolution")

	// Verify asset names
	assetNames := lo.Map(evolved.Deployment.Openapiv3Assets, func(a *types.OpenAPIv3DeploymentAsset, _ int) string {
		return a.Name
	})
	require.ElementsMatch(t, assetNames, []string{"doc-1", "doc-2"}, "unexpected asset names")
}
