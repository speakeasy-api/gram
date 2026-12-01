package tools_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agen "github.com/speakeasy-api/gram/server/gen/assets"
	dgen "github.com/speakeasy-api/gram/server/gen/deployments"
	gen "github.com/speakeasy-api/gram/server/gen/tools"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsrepo "github.com/speakeasy-api/gram/server/internal/tools/repo"
)

// deployPetstore creates a completed petstore deployment in the project of ctx.
func deployPetstore(t *testing.T, ctx context.Context, ti *testInstance) *dgen.CreateDeploymentResult {
	t.Helper()

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	deployment, err := ti.deployments.CreateDeployment(ctx, &dgen.CreateDeploymentPayload{
		IdempotencyKey: "legacy-packages-" + uuid.NewString(),
		Openapiv3Assets: []*dgen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "petstore-doc",
				Slug:    "petstore-doc",
			},
		},
		Functions:        []*dgen.AddFunctionsForm{},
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
	require.Equal(t, "completed", deployment.Deployment.Status, "deployment status is not completed")

	return deployment
}

// listHTTPToolURNs lists the project's HTTP tools through the tools service.
func listHTTPToolURNs(t *testing.T, ctx context.Context, ti *testInstance) []string {
	t.Helper()

	result, err := ti.service.ListTools(ctx, &gen.ListToolsPayload{
		Cursor:           nil,
		DeploymentID:     nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Limit:            new(int32(1000)),
		UrnPrefix:        nil,
	})
	require.NoError(t, err, "list tools")

	urns := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		if tool.HTTPToolDefinition == nil {
			continue
		}
		urns = append(urns, tool.HTTPToolDefinition.ToolUrn)
	}

	return urns
}

// deployedHTTPToolURNs reads the HTTP tools a deployment generated.
func deployedHTTPToolURNs(t *testing.T, ctx context.Context, ti *testInstance, deploymentID uuid.UUID) []string {
	t.Helper()

	rows, err := testrepo.New(ti.conn).ListDeploymentHTTPTools(ctx, deploymentID)
	require.NoError(t, err)
	require.NotEmpty(t, rows, "deployment generated no HTTP tools")

	urns := make([]string, 0, len(rows))
	for _, row := range rows {
		urns = append(urns, row.ToolUrn.String())
	}

	return urns
}

func TestToolsService_ListTools_IgnoresLegacyPackageInstall(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestToolsService(t, assetStorage)

	deployment := deployPetstore(t, ctx, ti)
	deploymentID := uuid.MustParse(deployment.Deployment.ID)
	projectID := uuid.MustParse(deployment.Deployment.ProjectID)
	packageTool := testenv.InstallLegacyPackageTool(t, ctx, ti.conn, deployment.Deployment.OrganizationID, deploymentID)
	own := deployedHTTPToolURNs(t, ctx, ti, deploymentID)

	listed := listHTTPToolURNs(t, ctx, ti)
	require.ElementsMatch(t, own, listed, "tools.listTools lists only the project's own tools")
	require.NotContains(t, listed, packageTool.String())

	entries, err := toolsrepo.New(ti.conn).FindHttpToolEntriesForProjects(ctx, []uuid.UUID{projectID})
	require.NoError(t, err)
	entryURNs := make([]string, 0, len(entries))
	for _, entry := range entries {
		require.Equal(t, projectID, entry.ProjectID)
		entryURNs = append(entryURNs, entry.ToolUrn.String())
	}
	require.ElementsMatch(t, own, entryURNs, "FindHttpToolEntriesForProjects resolves only the project's own tools")
}

// A project that published packages used to list each of its own tools once
// per packages row, because the listing joined packages on project id.
func TestToolsService_ListTools_ListsOwnToolsOnceWhenProjectPublishedPackages(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestToolsService(t, assetStorage)

	deployment := deployPetstore(t, ctx, ti)
	deploymentID := uuid.MustParse(deployment.Deployment.ID)
	projectID := uuid.MustParse(deployment.Deployment.ProjectID)
	organizationID := deployment.Deployment.OrganizationID

	fixtures := testrepo.New(ti.conn)
	consumerProjectID, err := fixtures.CreateProjectFixture(ctx, testrepo.CreateProjectFixtureParams{
		ID:             uuid.New(),
		Name:           "Legacy package consumer",
		Slug:           "legacy-consumer-" + uuid.NewString()[:8],
		OrganizationID: organizationID,
	})
	require.NoError(t, err)
	consumerDeploymentID := uuid.New()
	require.NoError(t, fixtures.InsertCompletedDeploymentFixture(ctx, testrepo.InsertCompletedDeploymentFixtureParams{
		ID:             consumerDeploymentID,
		UserID:         "legacy-consumer",
		ProjectID:      consumerProjectID,
		OrganizationID: organizationID,
		IdempotencyKey: uuid.NewString(),
	}))
	// A project holds at most one active package, but soft-deleted rows stay.
	for _, deleted := range []bool{true, false} {
		testenv.InstallLegacyPackage(t, ctx, ti.conn, testenv.LegacyPackage{
			Name:                  "legacy-own-" + uuid.NewString()[:8],
			OrganizationID:        organizationID,
			PublisherProjectID:    projectID,
			PublisherDeploymentID: deploymentID,
			ConsumerDeploymentID:  consumerDeploymentID,
			Deleted:               deleted,
		})
	}

	own := deployedHTTPToolURNs(t, ctx, ti, deploymentID)
	listed := listHTTPToolURNs(t, ctx, ti)
	require.Len(t, listed, len(own), "each own tool is listed once")
	require.ElementsMatch(t, own, listed)
}
