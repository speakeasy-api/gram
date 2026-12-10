package platformmcp

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/conv"
	deploymentsrepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// exposureDeployment adds a deployment with HTTP and function tools to the
// fixture's project. A completed deployment becomes the project's latest; a
// failed one never resolves.
type exposureDeployment struct {
	id        uuid.UUID
	functions []string
	http      []string
}

func seedExposureDeployment(t *testing.T, ctx context.Context, fixture toolExposureFixture, status string, functionURNs, httpURNs []string) exposureDeployment {
	t.Helper()
	deploymentID := uuid.New()
	fixtures := testrepo.New(fixture.conn)
	require.NoError(t, fixtures.InsertDeploymentWithStatusFixture(ctx, testrepo.InsertDeploymentWithStatusFixtureParams{
		Status: status, ID: deploymentID, UserID: fixture.principal.UserID, ProjectID: fixture.project.ID,
		OrganizationID: fixture.principal.OrganizationID, IdempotencyKey: uuid.NewString(),
	}))

	if len(functionURNs) > 0 {
		assetID, functionID := uuid.New(), uuid.New()
		require.NoError(t, fixtures.InsertDeploymentAssetFixture(ctx, testrepo.InsertDeploymentAssetFixtureParams{
			ID: assetID, ProjectID: uuid.NullUUID{UUID: fixture.project.ID, Valid: true}, OrganizationID: conv.ToPGText(fixture.principal.OrganizationID),
			Name: "weather.zip", Url: "memory://weather.zip", Kind: "functions", ContentType: "application/zip", Sha256: conv.ToPGText(uuid.NewString()),
		}))
		require.NoError(t, fixtures.InsertDeploymentFunctionFixture(ctx, testrepo.InsertDeploymentFunctionFixtureParams{
			ID: functionID, DeploymentID: deploymentID, AssetID: assetID, Name: "Weather", Slug: "weather", Runtime: "nodejs:22",
		}))
		for _, value := range functionURNs {
			parsed, parseErr := urn.ParseTool(value)
			require.NoError(t, parseErr)
			require.NoError(t, fixtures.InsertFunctionToolDefinitionFixture(ctx, testrepo.InsertFunctionToolDefinitionFixtureParams{
				ToolUrn: parsed, ProjectID: fixture.project.ID, DeploymentID: deploymentID, FunctionID: functionID,
				Runtime: "nodejs:22", Name: parsed.Name, Description: "A generated function tool.",
			}))
		}
	}
	for _, value := range httpURNs {
		parsed, parseErr := urn.ParseTool(value)
		require.NoError(t, parseErr)
		_, err := deploymentsrepo.New(fixture.conn).CreateOpenAPIv3ToolDefinition(ctx, deploymentsrepo.CreateOpenAPIv3ToolDefinitionParams{
			ProjectID: fixture.project.ID, DeploymentID: deploymentID, ToolUrn: parsed, Name: parsed.Name,
			Summary: parsed.Name, Description: parsed.Name, Tags: []string{}, Security: []byte("[]"),
			HttpMethod: "GET", Path: "/" + parsed.Name, SchemaVersion: "3.0.0", Schema: []byte("{}"),
			HeaderSettings: []byte("{}"), QuerySettings: []byte("{}"), PathSettings: []byte("{}"),
			ServerEnvVar: "EXPOSURE_SERVER_URL",
		})
		require.NoError(t, err)
	}
	return exposureDeployment{id: deploymentID, functions: functionURNs, http: httpURNs}
}

func listedProjectToolURNs(t *testing.T, ctx context.Context, fixture toolExposureFixture) (string, map[string]string) {
	t.Helper()
	page, err := fixture.service.ListProjectTools(ctx, fixture.principal, fixture.project, ListProjectToolsInput{
		ProjectID: fixture.project.ID.String(), Limit: 100,
	})
	require.NoError(t, err)
	require.Empty(t, page.NextCursor)
	kinds := make(map[string]string, len(page.Tools))
	for _, tool := range page.Tools {
		kinds[tool.URN] = tool.SourceKind
	}
	return page.DeploymentID, kinds
}

// The catalogue and the URN check both read only the project's latest
// completed deployment, across HTTP and function tools, and agree on it: every
// listed tool is accepted, and tools from an older deployment, a newer failed
// deployment, or a deleted definition are refused by name.
func TestProjectToolsListAndURNCheckAgreeOnTheLatestCompletedDeployment(t *testing.T) {
	t.Parallel()
	ctx, fixture := seedToolExposureFixture(t, t.Context(), "platform_mcp_tools_equivalence")

	// The fixture's own deployment becomes the older one.
	latest := seedExposureDeployment(t, ctx, fixture, "completed",
		[]string{"tools:function:weather:forecast", "tools:function:weather:retired_forecast"},
		[]string{"tools:http:petstore:list_pets", "tools:http:petstore:get_pet", "tools:http:petstore:delete_pet"},
	)
	failed := seedExposureDeployment(t, ctx, fixture, "failed",
		[]string{"tools:function:weather:failed_forecast"},
		[]string{"tools:http:petstore:failed_pet"},
	)

	deletedHTTP, err := urn.ParseTool("tools:http:petstore:delete_pet")
	require.NoError(t, err)
	require.NoError(t, testrepo.New(fixture.conn).SoftDeleteHTTPToolDefinitionFixture(ctx, testrepo.SoftDeleteHTTPToolDefinitionFixtureParams{
		ProjectID: fixture.project.ID, DeploymentID: latest.id, ToolUrn: deletedHTTP,
	}))
	retiredForecast, err := urn.ParseTool("tools:function:weather:retired_forecast")
	require.NoError(t, err)
	require.NoError(t, testrepo.New(fixture.conn).SoftDeleteFunctionToolDefinitionFixture(ctx, testrepo.SoftDeleteFunctionToolDefinitionFixtureParams{
		ProjectID: fixture.project.ID, DeploymentID: latest.id, ToolUrn: retiredForecast,
	}))

	deploymentID, listed := listedProjectToolURNs(t, ctx, fixture)
	require.Equal(t, latest.id.String(), deploymentID)
	require.Equal(t, map[string]string{
		"tools:function:weather:forecast": "function",
		"tools:http:petstore:get_pet":     "openapi",
		"tools:http:petstore:list_pets":   "openapi",
	}, listed)

	refused := []string{
		fixture.tools[0], // older completed deployment
		failed.functions[0],
		failed.http[0],
		"tools:http:petstore:delete_pet",
		"tools:function:weather:retired_forecast",
		"tools:http:nowhere:never_deployed",
	}
	accepted := make([]string, 0, len(listed))
	for value := range listed {
		accepted = append(accepted, value)
	}

	rows, err := platformrepo.New(fixture.conn).ListPlatformMCPProjectToolURNs(ctx, platformrepo.ListPlatformMCPProjectToolURNsParams{
		ProjectID: fixture.project.ID, OrganizationID: fixture.principal.OrganizationID,
		ToolUrns: append(append([]string{}, accepted...), refused...),
	})
	require.NoError(t, err)
	require.ElementsMatch(t, accepted, rows, "the URN check confirms exactly what the catalogue lists")

	current, err := fixture.service.Exposure(ctx, fixture.principal, fixture.project.ID, fixture.toolsetID)
	require.NoError(t, err)
	_, err = fixture.add(t, ctx, current.ExposureVersion, refused...)
	var refusal *MCPToolExposureError
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, "invalid_request", refusal.Code)
	require.ElementsMatch(t, refused, refusal.UnknownTools)

	added, err := fixture.add(t, ctx, current.ExposureVersion, accepted...)
	require.NoError(t, err)
	require.ElementsMatch(t, accepted, added.Applied, "every listed tool is accepted")
}
