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
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// These tests pin how deployments read and clone OpenAPI documents and
// functions. They use only fields that exist both before and after legacy
// packages were removed, so the same file runs against either revision.

const (
	todoOpenAPIToolCount     = 5
	petstoreOpenAPIToolCount = 4
	todoFunctionsToolCount   = 4
)

// openAPIAssetShape is the part of a deployment OpenAPI asset that a clone must
// carry over. The row id is left out because every deployment gets new rows.
type openAPIAssetShape struct {
	AssetID string
	Name    string
	Slug    string
}

// functionsAssetShape is the part of a deployment functions asset that a clone
// must carry over.
type functionsAssetShape struct {
	AssetID   string
	Name      string
	Slug      string
	Runtime   string
	Scale     *int32
	MemoryMib *int32
}

func openAPIShapes(assets []*types.OpenAPIv3DeploymentAsset) []openAPIAssetShape {
	shapes := make([]openAPIAssetShape, 0, len(assets))
	for _, a := range assets {
		shapes = append(shapes, openAPIAssetShape{AssetID: a.AssetID, Name: a.Name, Slug: string(a.Slug)})
	}
	return shapes
}

func functionsShapes(assets []*types.DeploymentFunctions) []functionsAssetShape {
	shapes := make([]functionsAssetShape, 0, len(assets))
	for _, a := range assets {
		shapes = append(shapes, functionsAssetShape{
			AssetID:   a.AssetID,
			Name:      a.Name,
			Slug:      string(a.Slug),
			Runtime:   a.Runtime,
			Scale:     a.Scale,
			MemoryMib: a.MemoryMib,
		})
	}
	return shapes
}

// withoutInfra drops scale and memory, which evolve and redeploy fill with
// defaults when a source deployment left them unset (see
// TestDeploymentsService_Redeploy_DefaultsNullMemoryAndScale).
func withoutInfra(shapes []functionsAssetShape) []functionsAssetShape {
	out := make([]functionsAssetShape, 0, len(shapes))
	for _, s := range shapes {
		s.Scale = nil
		s.MemoryMib = nil
		out = append(out, s)
	}
	return out
}

func uploadOpenAPIFixture(t *testing.T, ctx context.Context, ti *testInstance, fixture string) string {
	t.Helper()

	bs := bytes.NewBuffer(testenv.ReadFixture(t, fixture))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset %s", fixture)

	return ares.Asset.ID
}

// createOpenAPIAndFunctionsDeployment creates a completed deployment with the
// todo OpenAPI document and the todo functions manifest.
func createOpenAPIAndFunctionsDeployment(t *testing.T, ctx context.Context, ti *testInstance, idempotencyKey string) (*types.Deployment, string, string) {
	t.Helper()

	openAPIAssetID := uploadOpenAPIFixture(t, ctx, ti, "fixtures/todo-valid.yaml")
	functionsAssetID := uploadFunctionsWithManifest(t, ctx, ti.assets, "fixtures/manifest-todo.json", "nodejs:24").Asset.ID

	created, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: idempotencyKey,
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{AssetID: openAPIAssetID, Name: "todo-doc", Slug: "todo-doc"},
		},
		Functions: []*gen.AddFunctionsForm{
			{AssetID: functionsAssetID, Name: "todo-functions", Slug: "todo-functions", Runtime: "nodejs:24"},
		},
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

	return created.Deployment, openAPIAssetID, functionsAssetID
}

func getDeployment(t *testing.T, ctx context.Context, ti *testInstance, id string) *types.Deployment {
	t.Helper()

	result, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
		ID:               id,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get deployment")

	return &types.Deployment{
		ID:                   result.ID,
		OrganizationID:       result.OrganizationID,
		ProjectID:            result.ProjectID,
		UserID:               result.UserID,
		CreatedAt:            result.CreatedAt,
		Status:               result.Status,
		IdempotencyKey:       result.IdempotencyKey,
		GithubRepo:           result.GithubRepo,
		GithubPr:             result.GithubPr,
		GithubSha:            result.GithubSha,
		ExternalID:           result.ExternalID,
		ExternalURL:          result.ExternalURL,
		ClonedFrom:           result.ClonedFrom,
		Openapiv3ToolCount:   result.Openapiv3ToolCount,
		Openapiv3Assets:      result.Openapiv3Assets,
		FunctionsToolCount:   result.FunctionsToolCount,
		ExternalMcpToolCount: result.ExternalMcpToolCount,
		FunctionsAssets:      result.FunctionsAssets,
		Packages:             result.Packages,
	}
}

// requireDeployedToolCounts checks the reported tool counts against the tool
// definitions the deployment generated.
func requireDeployedToolCounts(t *testing.T, ctx context.Context, ti *testInstance, dep *types.Deployment, wantOpenAPI, wantFunctions int64) {
	t.Helper()

	repo := testrepo.New(ti.conn)
	httpTools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.ID))
	require.NoError(t, err, "list deployment http tools")
	functionTools, err := repo.ListDeploymentFunctionsTools(ctx, uuid.MustParse(dep.ID))
	require.NoError(t, err, "list deployment function tools")

	require.Equal(t, wantOpenAPI, dep.Openapiv3ToolCount, "openapi tool count")
	require.Equal(t, wantFunctions, dep.FunctionsToolCount, "functions tool count")
	require.Len(t, httpTools, int(wantOpenAPI), "generated http tools")
	require.Len(t, functionTools, int(wantFunctions), "generated function tools")
	require.Empty(t, dep.Packages, "deployment has no packages")
}

func evolve(t *testing.T, ctx context.Context, ti *testInstance, upsertOpenAPI []*gen.AddOpenAPIv3DeploymentAssetForm, excludeOpenAPI []string) *types.Deployment {
	t.Helper()

	result, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:            nil,
		SessionToken:           nil,
		ProjectSlugInput:       nil,
		DeploymentID:           nil,
		NonBlocking:            nil,
		UpsertOpenapiv3Assets:  upsertOpenAPI,
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: excludeOpenAPI,
		ExcludeFunctions:       []string{},
	})
	require.NoError(t, err, "evolve deployment")
	require.Equal(t, "completed", result.Deployment.Status, "evolved deployment status is not completed")

	return result.Deployment
}

func TestDeploymentsService_GetDeployment_ReportsOpenAPIAndFunctionsAssets(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	created, openAPIAssetID, functionsAssetID := createOpenAPIAndFunctionsDeployment(t, ctx, ti, "equivalence-get")

	wantOpenAPI := []openAPIAssetShape{{AssetID: openAPIAssetID, Name: "todo-doc", Slug: "todo-doc"}}
	wantFunctions := []functionsAssetShape{{
		AssetID:   functionsAssetID,
		Name:      "todo-functions",
		Slug:      "todo-functions",
		Runtime:   "nodejs:24",
		Scale:     created.FunctionsAssets[0].Scale,
		MemoryMib: created.FunctionsAssets[0].MemoryMib,
	}}

	got := getDeployment(t, ctx, ti, created.ID)
	require.Equal(t, created.ID, got.ID)
	require.Equal(t, wantOpenAPI, openAPIShapes(got.Openapiv3Assets), "getDeployment openapi assets")
	require.Equal(t, wantFunctions, functionsShapes(got.FunctionsAssets), "getDeployment functions assets")
	requireDeployedToolCounts(t, ctx, ti, got, todoOpenAPIToolCount, todoFunctionsToolCount)

	latest, err := ti.service.GetLatestDeployment(ctx, &gen.GetLatestDeploymentPayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get latest deployment")
	require.Equal(t, created.ID, latest.Deployment.ID)
	require.Equal(t, wantOpenAPI, openAPIShapes(latest.Deployment.Openapiv3Assets), "getLatestDeployment openapi assets")
	require.Equal(t, wantFunctions, functionsShapes(latest.Deployment.FunctionsAssets), "getLatestDeployment functions assets")
	requireDeployedToolCounts(t, ctx, ti, latest.Deployment, todoOpenAPIToolCount, todoFunctionsToolCount)

	active, err := ti.service.GetActiveDeployment(ctx, &gen.GetActiveDeploymentPayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get active deployment")
	require.Equal(t, created.ID, active.Deployment.ID)
	require.Equal(t, wantOpenAPI, openAPIShapes(active.Deployment.Openapiv3Assets), "getActiveDeployment openapi assets")
	require.Equal(t, wantFunctions, functionsShapes(active.Deployment.FunctionsAssets), "getActiveDeployment functions assets")
	requireDeployedToolCounts(t, ctx, ti, active.Deployment, todoOpenAPIToolCount, todoFunctionsToolCount)
}

func TestDeploymentsService_Evolve_ClonesOpenAPIAndFunctionsUnchanged(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	initial, openAPIAssetID, _ := createOpenAPIAndFunctionsDeployment(t, ctx, ti, "equivalence-evolve")
	initialOpenAPI := openAPIShapes(initial.Openapiv3Assets)
	initialFunctions := functionsShapes(initial.FunctionsAssets)

	// An evolve that names nothing is rejected and leaves the latest deployment
	// as it was.
	_, err := ti.service.Evolve(ctx, &gen.EvolvePayload{
		ApikeyToken:            nil,
		SessionToken:           nil,
		ProjectSlugInput:       nil,
		DeploymentID:           nil,
		NonBlocking:            nil,
		UpsertOpenapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
		UpsertFunctions:        []*gen.AddFunctionsForm{},
		ExcludeOpenapiv3Assets: []string{},
		ExcludeFunctions:       []string{},
	})
	require.Error(t, err, "an empty evolve is rejected")
	latest, err := ti.service.GetLatestDeployment(ctx, &gen.GetLatestDeploymentPayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get latest deployment")
	require.Equal(t, initial.ID, latest.Deployment.ID, "a rejected evolve creates no deployment")

	// Upserting the same document again changes nothing: the clone carries the
	// same assets and the same tool counts.
	unchanged := evolve(t, ctx, ti, []*gen.AddOpenAPIv3DeploymentAssetForm{
		{AssetID: openAPIAssetID, Name: "todo-doc", Slug: "todo-doc"},
	}, []string{})
	require.NotEqual(t, initial.ID, unchanged.ID, "evolve creates a new deployment")
	require.Equal(t, initial.ID, *unchanged.ClonedFrom, "evolve clones the latest deployment")
	require.Equal(t, initialOpenAPI, openAPIShapes(unchanged.Openapiv3Assets), "no-change evolve keeps openapi assets")
	require.Equal(t, withoutInfra(initialFunctions), withoutInfra(functionsShapes(unchanged.FunctionsAssets)), "no-change evolve keeps functions assets")
	// From here on the clones carry concrete scale and memory, so later clones
	// must match exactly.
	clonedFunctions := functionsShapes(unchanged.FunctionsAssets)
	requireDeployedToolCounts(t, ctx, ti, getDeployment(t, ctx, ti, unchanged.ID), todoOpenAPIToolCount, todoFunctionsToolCount)

	// Adding a document keeps the existing document and functions unchanged.
	petstoreAssetID := uploadOpenAPIFixture(t, ctx, ti, "fixtures/petstore-valid.yaml")
	added := evolve(t, ctx, ti, []*gen.AddOpenAPIv3DeploymentAssetForm{
		{AssetID: petstoreAssetID, Name: "petstore-doc", Slug: "petstore-doc"},
	}, []string{})
	require.Equal(t, unchanged.ID, *added.ClonedFrom, "evolve clones the latest deployment")
	require.ElementsMatch(t,
		append(append([]openAPIAssetShape{}, initialOpenAPI...), openAPIAssetShape{AssetID: petstoreAssetID, Name: "petstore-doc", Slug: "petstore-doc"}),
		openAPIShapes(added.Openapiv3Assets),
		"evolve adds the new document next to the cloned one",
	)
	require.Equal(t, clonedFunctions, functionsShapes(added.FunctionsAssets), "adding a document keeps functions assets")
	requireDeployedToolCounts(t, ctx, ti, getDeployment(t, ctx, ti, added.ID), todoOpenAPIToolCount+petstoreOpenAPIToolCount, todoFunctionsToolCount)

	// Removing that document again returns to the initial assets and counts.
	removed := evolve(t, ctx, ti, []*gen.AddOpenAPIv3DeploymentAssetForm{}, []string{petstoreAssetID})
	require.Equal(t, added.ID, *removed.ClonedFrom, "evolve clones the latest deployment")
	require.Equal(t, initialOpenAPI, openAPIShapes(removed.Openapiv3Assets), "removing a document keeps the others")
	require.Equal(t, clonedFunctions, functionsShapes(removed.FunctionsAssets), "removing a document keeps functions assets")
	requireDeployedToolCounts(t, ctx, ti, getDeployment(t, ctx, ti, removed.ID), todoOpenAPIToolCount, todoFunctionsToolCount)
}

func TestDeploymentsService_Redeploy_ClonesOpenAPIAndFunctionsUnchanged(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	initial, _, _ := createOpenAPIAndFunctionsDeployment(t, ctx, ti, "equivalence-redeploy")

	redeployed, err := ti.service.Redeploy(ctx, &gen.RedeployPayload{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		DeploymentID:     initial.ID,
	})
	require.NoError(t, err, "redeploy deployment")
	require.Equal(t, "completed", redeployed.Deployment.Status, "redeployed deployment status is not completed")
	require.NotEqual(t, initial.ID, redeployed.Deployment.ID, "redeploy creates a new deployment")
	require.Equal(t, initial.ID, *redeployed.Deployment.ClonedFrom, "redeploy clones the source deployment")

	require.Equal(t, openAPIShapes(initial.Openapiv3Assets), openAPIShapes(redeployed.Deployment.Openapiv3Assets), "redeploy keeps openapi assets")
	require.Equal(t, withoutInfra(functionsShapes(initial.FunctionsAssets)), withoutInfra(functionsShapes(redeployed.Deployment.FunctionsAssets)), "redeploy keeps functions assets")
	requireDeployedToolCounts(t, ctx, ti, getDeployment(t, ctx, ti, redeployed.Deployment.ID), todoOpenAPIToolCount, todoFunctionsToolCount)
	requireDeployedToolCounts(t, ctx, ti, getDeployment(t, ctx, ti, initial.ID), todoOpenAPIToolCount, todoFunctionsToolCount)
}
