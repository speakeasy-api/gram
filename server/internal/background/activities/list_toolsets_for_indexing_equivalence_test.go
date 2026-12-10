package activities_test

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/require"

	assetsrepo "github.com/speakeasy-api/gram/server/internal/assets/repo"
	"github.com/speakeasy-api/gram/server/internal/background/activities"
	"github.com/speakeasy-api/gram/server/internal/conv"
	deploymentsrepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	ragrepo "github.com/speakeasy-api/gram/server/internal/rag/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// TestListToolsetsForIndexingResolvesToolsInLatestCompletedDeployment checks
// which toolsets need embeddings when a project has only its own tools: a
// toolset is picked when one of its tools resolves in the latest completed
// deployment, whether that tool is an HTTP tool or a function tool. Tools that
// exist only in an older deployment, only in a newer failed deployment, or only
// as a deleted definition do not count, and an already indexed toolset is
// skipped.
func TestListToolsetsForIndexingResolvesToolsInLatestCompletedDeployment(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	db, err := infra.CloneTestDatabase(t, "list_toolsets_for_indexing_equivalence")
	require.NoError(t, err)

	organizationID := "org-" + uuid.NewString()[:8]
	_, err = orgrepo.New(db).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:          organizationID,
		Name:        "Test Org",
		Slug:        organizationID,
		WorkosID:    pgtype.Text{},
		Whitelisted: pgtype.Bool{},
	})
	require.NoError(t, err)

	project, err := projectsrepo.New(db).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Test Project",
		Slug:           "project-" + uuid.NewString()[:8],
		OrganizationID: organizationID,
	})
	require.NoError(t, err)

	oldOnlyURN := urn.NewTool(urn.ToolKindHTTP, "test-api", "old-only")
	httpURN := urn.NewTool(urn.ToolKindHTTP, "test-api", "http-tool")
	deletedURN := urn.NewTool(urn.ToolKindHTTP, "test-api", "deleted-tool")
	failedOnlyURN := urn.NewTool(urn.ToolKindHTTP, "test-api", "failed-only")
	functionURN := urn.NewTool(urn.ToolKindFunction, "test-fn", "function-tool")

	oldDeploymentID := createCompletedDeployment(t, db, organizationID, project.ID)
	createHTTPToolDefinition(t, db, project.ID, oldDeploymentID, oldOnlyURN)
	createHTTPToolDefinition(t, db, project.ID, oldDeploymentID, httpURN)

	latestDeploymentID := createCompletedDeployment(t, db, organizationID, project.ID)
	createHTTPToolDefinition(t, db, project.ID, latestDeploymentID, httpURN)
	createHTTPToolDefinition(t, db, project.ID, latestDeploymentID, deletedURN)
	require.NoError(t, testrepo.New(db).SoftDeleteHTTPToolDefinitionFixture(ctx, testrepo.SoftDeleteHTTPToolDefinitionFixtureParams{
		ProjectID:    project.ID,
		DeploymentID: latestDeploymentID,
		ToolUrn:      deletedURN,
	}))
	equivCreateFunctionTool(t, db, organizationID, project.ID, latestDeploymentID, functionURN)

	failedDeploymentID := equivCreateDeploymentWithStatuses(t, db, organizationID, project.ID, []string{"created", "pending", "failed"})
	createHTTPToolDefinition(t, db, project.ID, failedDeploymentID, failedOnlyURN)
	createHTTPToolDefinition(t, db, project.ID, failedDeploymentID, httpURN)

	httpToolset := createMCPToolset(t, db, organizationID, project.ID, "http-only", []urn.Tool{httpURN})
	functionToolset := createMCPToolset(t, db, organizationID, project.ID, "function-only", []urn.Tool{functionURN})
	mixedToolset := createMCPToolset(t, db, organizationID, project.ID, "mixed", []urn.Tool{httpURN, functionURN, oldOnlyURN})
	createMCPToolset(t, db, organizationID, project.ID, "old-only", []urn.Tool{oldOnlyURN})
	createMCPToolset(t, db, organizationID, project.ID, "failed-only", []urn.Tool{failedOnlyURN})
	createMCPToolset(t, db, organizationID, project.ID, "deleted-only", []urn.Tool{deletedURN})
	indexedToolset := createMCPToolset(t, db, organizationID, project.ID, "indexed", []urn.Tool{httpURN, functionURN})

	_, err = ragrepo.New(db).InsertToolsetEmbedding(ctx, ragrepo.InsertToolsetEmbeddingParams{
		ProjectID:      project.ID,
		ToolsetID:      indexedToolset.ID,
		ToolsetVersion: 1,
		EntryKey:       "tools:" + httpURN.String(),
		EmbeddingModel: "test-model",
		Embedding1536:  pgvector.NewVector(make([]float32, 1536)),
		Payload:        []byte(fmt.Sprintf(`{"_gramIndexDeploymentId":%q}`, latestDeploymentID)),
		Tags:           []string{},
	})
	require.NoError(t, err)

	activity := activities.NewListToolsetsForIndexing(db)
	projectIDs, err := activity.ListProjects(ctx, activities.ListProjectsForToolsetIndexingInput{RotationSeed: 1, ProjectLimit: 100})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{project.ID}, projectIDs)

	targets, err := activity.Do(ctx, activities.ListToolsetsForIndexingInput{RotationSeed: 1, ScanLimit: 100, ProjectIDs: projectIDs})
	require.NoError(t, err)
	require.ElementsMatch(t, []activities.ToolsetIndexTarget{{
		ProjectID:      project.ID,
		ToolsetID:      httpToolset.ID,
		ToolsetSlug:    "http-only",
		ToolsetVersion: 1,
		DeploymentID:   latestDeploymentID,
	}, {
		ProjectID:      project.ID,
		ToolsetID:      functionToolset.ID,
		ToolsetSlug:    "function-only",
		ToolsetVersion: 1,
		DeploymentID:   latestDeploymentID,
	}, {
		ProjectID:      project.ID,
		ToolsetID:      mixedToolset.ID,
		ToolsetSlug:    "mixed",
		ToolsetVersion: 1,
		DeploymentID:   latestDeploymentID,
	}}, targets)

	// An index built for an older deployment does not count once a newer
	// deployment completes.
	_, err = ragrepo.New(db).InsertToolsetEmbedding(ctx, ragrepo.InsertToolsetEmbeddingParams{
		ProjectID:      project.ID,
		ToolsetID:      functionToolset.ID,
		ToolsetVersion: 1,
		EntryKey:       "tools:" + functionURN.String(),
		EmbeddingModel: "test-model",
		Embedding1536:  pgvector.NewVector(make([]float32, 1536)),
		Payload:        []byte(fmt.Sprintf(`{"_gramIndexDeploymentId":%q}`, oldDeploymentID)),
		Tags:           []string{},
	})
	require.NoError(t, err)

	targets, err = activity.Do(ctx, activities.ListToolsetsForIndexingInput{RotationSeed: 2, ScanLimit: 100, ProjectIDs: projectIDs})
	require.NoError(t, err)
	targetSlugs := make([]string, 0, len(targets))
	for _, target := range targets {
		targetSlugs = append(targetSlugs, string(target.ToolsetSlug))
	}
	require.ElementsMatch(t, []string{"http-only", "function-only", "mixed"}, targetSlugs)
}

func equivCreateDeploymentWithStatuses(
	t *testing.T,
	db *pgxpool.Pool,
	organizationID string,
	projectID uuid.UUID,
	statuses []string,
) uuid.UUID {
	t.Helper()

	queries := deploymentsrepo.New(db)
	idempotencyKey := "test-" + uuid.NewString()
	_, err := queries.CreateDeployment(t.Context(), deploymentsrepo.CreateDeploymentParams{
		IdempotencyKey: idempotencyKey,
		UserID:         "test-user",
		OrganizationID: organizationID,
		ProjectID:      projectID,
		GithubRepo:     pgtype.Text{},
		GithubPr:       pgtype.Text{},
		GithubSha:      pgtype.Text{},
		ExternalID:     pgtype.Text{},
		ExternalUrl:    pgtype.Text{},
	})
	require.NoError(t, err)

	deployment, err := queries.GetDeploymentByIdempotencyKey(t.Context(), deploymentsrepo.GetDeploymentByIdempotencyKeyParams{
		IdempotencyKey: idempotencyKey,
		ProjectID:      projectID,
	})
	require.NoError(t, err)

	for _, status := range statuses {
		_, err = queries.TransitionDeployment(t.Context(), deploymentsrepo.TransitionDeploymentParams{
			DeploymentID: deployment.Deployment.ID,
			Status:       status,
			ProjectID:    projectID,
			Event:        "test",
			Message:      "test deployment status",
		})
		require.NoError(t, err)
	}

	return deployment.Deployment.ID
}

// equivCreateFunctionTool records a function tool in a deployment, with the
// function asset and deployment function rows it references.
func equivCreateFunctionTool(
	t *testing.T,
	db *pgxpool.Pool,
	organizationID string,
	projectID uuid.UUID,
	deploymentID uuid.UUID,
	toolURN urn.Tool,
) {
	t.Helper()

	ctx := t.Context()
	asset, err := assetsrepo.New(db).CreateAsset(ctx, assetsrepo.CreateAssetParams{
		Name:           "functions.zip",
		Url:            "file:///functions.zip",
		ProjectID:      projectID,
		OrganizationID: organizationID,
		Sha256:         conv.ToPGText(uuid.NewString()),
		Kind:           "functions",
		ContentType:    "application/zip",
		ContentLength:  1,
	})
	require.NoError(t, err)

	function, err := deploymentsrepo.New(db).UpsertDeploymentFunctionsAsset(ctx, deploymentsrepo.UpsertDeploymentFunctionsAssetParams{
		DeploymentID: deploymentID,
		AssetID:      asset.ID,
		Name:         "test-fn",
		Slug:         "test-fn",
		Runtime:      "nodejs:22",
		MemoryMib:    pgtype.Int4{},
		Scale:        pgtype.Int4{},
	})
	require.NoError(t, err)

	_, err = deploymentsrepo.New(db).CreateFunctionsTool(ctx, deploymentsrepo.CreateFunctionsToolParams{
		DeploymentID:    deploymentID,
		FunctionID:      function.ID,
		ToolUrn:         toolURN,
		ProjectID:       projectID,
		Runtime:         "nodejs:22",
		Name:            "function_tool",
		Description:     "A function tool",
		InputSchema:     []byte("{}"),
		Variables:       []byte("{}"),
		AuthInput:       nil,
		Tags:            []string{},
		Meta:            nil,
		ReadOnlyHint:    pgtype.Bool{},
		DestructiveHint: pgtype.Bool{},
		IdempotentHint:  pgtype.Bool{},
		OpenWorldHint:   pgtype.Bool{},
	})
	require.NoError(t, err)
}
