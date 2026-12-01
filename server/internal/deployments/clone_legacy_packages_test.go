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

// seedLegacyPackageInstall creates a deployment in the project of ctx and
// installs a legacy package, published from another project, on it. It returns
// the consumer deployment, which is the latest deployment of its project.
func seedLegacyPackageInstall(t *testing.T, ctx context.Context, ti *testInstance) *gen.CreateDeploymentResult {
	t.Helper()

	publisherCtx := authztest.InitAuthContext(t, t.Context(), ti.conn, ti.sessionManager)
	publisher := createTodoDeployment(t, publisherCtx, ti, "legacy-clone-publisher")
	consumer := createTodoDeployment(t, ctx, ti, "legacy-clone-consumer")

	consumerID := uuid.MustParse(consumer.Deployment.ID)
	testenv.InstallLegacyPackage(t, ctx, ti.conn, testenv.LegacyPackage{
		Name:                  "legacy-clone-package",
		OrganizationID:        publisher.Deployment.OrganizationID,
		PublisherProjectID:    uuid.MustParse(publisher.Deployment.ProjectID),
		PublisherDeploymentID: uuid.MustParse(publisher.Deployment.ID),
		ConsumerDeploymentID:  consumerID,
		Deleted:               false,
	})
	require.Equal(t, int64(1), testenv.CountLegacyPackageInstalls(t, ctx, ti.conn, consumerID), "seeded deployment has the package install")

	return consumer
}

func TestDeploymentsService_Redeploy_DropsLegacyPackageInstalls(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	consumer := seedLegacyPackageInstall(t, ctx, ti)

	redeployed, err := ti.service.Redeploy(ctx, &gen.RedeployPayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     consumer.Deployment.ID,
	})
	require.NoError(t, err, "redeploy deployment with a legacy package install")
	require.Equal(t, consumer.Deployment.ID, *redeployed.Deployment.ClonedFrom, "redeploy clones the seeded deployment")
	require.Len(t, redeployed.Deployment.Openapiv3Assets, 1, "redeploy keeps the openapi asset")

	require.Equal(t, int64(0), testenv.CountLegacyPackageInstalls(t, ctx, ti.conn, uuid.MustParse(redeployed.Deployment.ID)), "redeploy does not copy package installs")
	require.Equal(t, int64(1), testenv.CountLegacyPackageInstalls(t, ctx, ti.conn, uuid.MustParse(consumer.Deployment.ID)), "source deployment is left as it was")
}

func TestDeploymentsService_Evolve_DropsLegacyPackageInstalls(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	consumer := seedLegacyPackageInstall(t, ctx, ti)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	evolved, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     nil,
		NonBlocking:      nil,
		UpsertOpenapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "petstore-doc",
				Slug:    "petstore-doc",
			},
		},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment with a legacy package install")
	require.Equal(t, consumer.Deployment.ID, *evolved.Deployment.ClonedFrom, "evolve clones the seeded deployment")
	require.Len(t, evolved.Deployment.Openapiv3Assets, 2, "evolve keeps the old asset and adds the new one")

	require.Equal(t, int64(0), testenv.CountLegacyPackageInstalls(t, ctx, ti.conn, uuid.MustParse(evolved.Deployment.ID)), "evolve does not copy package installs")
	require.Equal(t, int64(1), testenv.CountLegacyPackageInstalls(t, ctx, ti.conn, uuid.MustParse(consumer.Deployment.ID)), "source deployment is left as it was")
}
