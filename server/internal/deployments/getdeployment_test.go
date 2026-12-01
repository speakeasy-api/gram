package deployments_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agen "github.com/speakeasy-api/gram/server/gen/assets"
	gen "github.com/speakeasy-api/gram/server/gen/deployments"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestDeploymentsService_GetDeployment_Success(t *testing.T) {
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

	// Create deployment
	created, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-get-deployment",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "test-doc",
				Slug:    "test-doc",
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
	require.NoError(t, err, "create deployment")

	// Test GetDeployment
	result, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               created.Deployment.ID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get deployment")

	// Verify response
	require.Equal(t, created.Deployment.ID, result.ID, "deployment ID mismatch")
	require.Equal(t, created.Deployment.Status, result.Status, "deployment status mismatch")
	require.Equal(t, created.Deployment.CreatedAt, result.CreatedAt, "deployment created at mismatch")
	require.Equal(t, created.Deployment.OrganizationID, result.OrganizationID, "deployment organization ID mismatch")
	require.Equal(t, created.Deployment.ProjectID, result.ProjectID, "deployment project ID mismatch")
	require.Equal(t, created.Deployment.UserID, result.UserID, "deployment user ID mismatch")
	require.Equal(t, created.Deployment.IdempotencyKey, result.IdempotencyKey, "deployment idempotency key mismatch")
	require.Equal(t, created.Deployment.ExternalID, result.ExternalID, "deployment external ID mismatch")
	require.Equal(t, created.Deployment.ExternalURL, result.ExternalURL, "deployment external URL mismatch")
	require.Equal(t, created.Deployment.GithubRepo, result.GithubRepo, "deployment github repo mismatch")
	require.Equal(t, created.Deployment.GithubPr, result.GithubPr, "deployment github PR mismatch")
	require.Equal(t, created.Deployment.GithubSha, result.GithubSha, "deployment github SHA mismatch")
	require.Len(t, result.Openapiv3Assets, 1, "expected 1 openapi asset")
	require.Equal(t, "test-doc", result.Openapiv3Assets[0].Name, "unexpected asset name")
	require.Empty(t, result.Packages, "expected 0 packages")
}

// createTodoDeployment creates a completed deployment from the todo fixture in
// the project of ctx.
func createTodoDeployment(t *testing.T, ctx context.Context, ti *testInstance, idempotencyKey string) *gen.CreateDeploymentResult {
	t.Helper()

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	created, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: idempotencyKey,
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "test-doc",
				Slug:    "test-doc",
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
	require.NoError(t, err, "create deployment")
	require.Equal(t, "completed", created.Deployment.Status, "deployment status is not completed")

	return created
}

func TestDeploymentsService_GetDeployment_IgnoresLegacyPackageInstall(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	publisherCtx := authztest.InitAuthContext(t, t.Context(), ti.conn, ti.sessionManager)
	publisher := createTodoDeployment(t, publisherCtx, ti, "legacy-package-publisher")
	consumer := createTodoDeployment(t, ctx, ti, "legacy-package-consumer")

	testenv.InstallLegacyPackage(t, ctx, ti.conn, testenv.LegacyPackage{
		Name:                  "legacy-package",
		OrganizationID:        publisher.Deployment.OrganizationID,
		PublisherProjectID:    uuid.MustParse(publisher.Deployment.ProjectID),
		PublisherDeploymentID: uuid.MustParse(publisher.Deployment.ID),
		ConsumerDeploymentID:  uuid.MustParse(consumer.Deployment.ID),
		Deleted:               false,
	})

	result, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               consumer.Deployment.ID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get deployment with a legacy package install")
	require.NotNil(t, result.Packages, "packages stays in the response for older clients")
	require.Empty(t, result.Packages, "legacy package installs are not reported")
	require.Len(t, result.Openapiv3Assets, 1, "expected 1 openapi asset")

	redeployed, err := ti.service.Redeploy(ctx, &gen.RedeployPayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     consumer.Deployment.ID,
	})
	require.NoError(t, err, "redeploy deployment with a legacy package install")
	require.Equal(t, "completed", redeployed.Deployment.Status, "redeployed deployment status is not completed")
	require.Empty(t, redeployed.Deployment.Packages, "legacy package installs are not reported")
}

func TestDeploymentsService_GetDeployment_InvalidID(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Test with invalid UUID
	_, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               "invalid-uuid",
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "error parsing deployment id")
}

func TestDeploymentsService_GetDeployment_NotFound(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Test with non-existent deployment ID
	nonExistentID := uuid.New().String()
	_, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               nonExistentID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
}

func TestDeploymentsService_GetDeployment_Unauthorized(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	_, ti := newTestDeploymentService(t, assetStorage)

	// Test with context that has no auth context
	ctx := t.Context()
	deploymentID := uuid.New().String()

	_, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               deploymentID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unauthorized")
}

func TestDeploymentsService_GetDeployment_WithExternalFields(t *testing.T) {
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

	// Create deployment with external fields
	externalID := "ext-123"
	externalURL := "https://example.com/deployment"
	githubRepo := "owner/repo"
	githubPr := "42"
	githubSha := "abc123"

	created, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-get-deployment-external",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "test-doc",
				Slug:    "test-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       &githubRepo,
		GithubPr:         &githubPr,
		GithubSha:        &githubSha,
		ExternalID:       &externalID,
		ExternalURL:      &externalURL,
	})
	require.NoError(t, err, "create deployment")

	// Test GetDeployment
	result, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               created.Deployment.ID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get deployment")

	// Verify external fields
	require.Equal(t, &externalID, result.ExternalID, "external ID mismatch")
	require.Equal(t, &externalURL, result.ExternalURL, "external URL mismatch")
	require.Equal(t, &githubRepo, result.GithubRepo, "github repo mismatch")
	require.Equal(t, &githubPr, result.GithubPr, "github PR mismatch")
	require.Equal(t, &githubSha, result.GithubSha, "github SHA mismatch")
}

func TestDeploymentsService_GetDeployment_WithClonedFrom(t *testing.T) {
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

	// Create initial deployment
	initial, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-initial-deployment",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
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

	// Upload second asset
	bs2 := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares2, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs2.Len()),
	}, io.NopCloser(bs2))
	require.NoError(t, err, "upload second openapi v3 asset")

	// Use Evolve to create a cloned deployment
	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares2.Asset.ID,
				Name:    "evolved-doc",
				Slug:    "evolved-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")

	// Test GetDeployment on the cloned deployment
	result, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               evolved.Deployment.ID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get cloned deployment")

	// Verify the cloned_from field is set to the initial deployment ID
	require.NotNil(t, result.ClonedFrom, "cloned_from should not be nil")
	require.Equal(t, initial.Deployment.ID, *result.ClonedFrom, "cloned_from should match initial deployment ID")

	// Verify the initial deployment has no cloned_from field
	initialResult, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               initial.Deployment.ID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get initial deployment")
	require.Nil(t, initialResult.ClonedFrom, "initial deployment should not have cloned_from set")
}
