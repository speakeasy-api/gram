package mcpservers_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	deploymentsrepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	templatesrepo "github.com/speakeasy-api/gram/server/internal/templates/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// seedFailedSummaryDeployment creates a deployment that failed, so it never
// becomes the project's latest completed deployment.
func seedFailedSummaryDeployment(t *testing.T, ctx context.Context, ti *testInstance, organizationID string, projectID uuid.UUID) uuid.UUID {
	t.Helper()
	queries := deploymentsrepo.New(ti.conn)
	key := "summary-failed-" + uuid.NewString()
	_, err := queries.CreateDeployment(ctx, deploymentsrepo.CreateDeploymentParams{
		IdempotencyKey: key, UserID: "summary-user", OrganizationID: organizationID, ProjectID: projectID,
	})
	require.NoError(t, err)
	deployment, err := queries.GetDeploymentByIdempotencyKey(ctx, deploymentsrepo.GetDeploymentByIdempotencyKeyParams{IdempotencyKey: key, ProjectID: projectID})
	require.NoError(t, err)
	for _, status := range []string{"created", "pending", "failed"} {
		_, err = queries.TransitionDeployment(ctx, deploymentsrepo.TransitionDeploymentParams{
			DeploymentID: deployment.Deployment.ID, Status: status, ProjectID: projectID, Event: "test", Message: "summary test",
		})
		require.NoError(t, err)
	}
	return deployment.Deployment.ID
}

func softDeleteSummaryFunctionTool(t *testing.T, ctx context.Context, ti *testInstance, projectID, deploymentID uuid.UUID, toolURN urn.Tool) {
	t.Helper()
	require.NoError(t, testrepo.New(ti.conn).SoftDeleteFunctionToolDefinitionFixture(ctx, testrepo.SoftDeleteFunctionToolDefinitionFixtureParams{
		ProjectID: projectID, DeploymentID: deploymentID, ToolUrn: toolURN,
	}))
}

// annotationHints are the four MCP behavior hints a tool definition carries.
type annotationHints struct {
	readOnly, destructive, idempotent, openWorld pgtype.Bool
}

// setSummaryToolHints sets the hints on an HTTP tool definition, or on a
// function tool definition when table is "function_tool_definitions".
func setSummaryToolHints(t *testing.T, ctx context.Context, ti *testInstance, table string, deploymentID uuid.UUID, toolURN urn.Tool, hints annotationHints) {
	t.Helper()
	fixtures := testrepo.New(ti.conn)
	if table == "function_tool_definitions" {
		require.NoError(t, fixtures.SetFunctionToolDefinitionHintsFixture(ctx, testrepo.SetFunctionToolDefinitionHintsFixtureParams{
			ReadOnlyHint: hints.readOnly, DestructiveHint: hints.destructive, IdempotentHint: hints.idempotent, OpenWorldHint: hints.openWorld,
			DeploymentID: deploymentID, ToolUrn: toolURN,
		}))
		return
	}
	require.Equal(t, "http_tool_definitions", table)
	require.NoError(t, fixtures.SetHTTPToolDefinitionHintsFixture(ctx, testrepo.SetHTTPToolDefinitionHintsFixtureParams{
		ReadOnlyHint: hints.readOnly, DestructiveHint: hints.destructive, IdempotentHint: hints.idempotent, OpenWorldHint: hints.openWorld,
		DeploymentID: deploymentID, ToolUrn: toolURN,
	}))
}

func hint(value bool) pgtype.Bool { return pgtype.Bool{Bool: value, Valid: true} }

// ListToolsetSummariesByIDs counts, for several toolsets across two projects at
// once, only the tools each project's latest completed deployment serves: HTTP
// and function definitions that are not deleted, plus prompt templates. Older
// deployments and a newer failed deployment do not count.
func TestListToolsetSummariesByIDs_CountsEachToolsetAgainstItsProjectsLatestCompletedDeployment(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)
	otherProjectID := seedSummaryProject(t, ctx, ti, orgID)

	listPets := urn.NewTool(urn.ToolKindHTTP, "petstore", "list_pets")
	getPet := urn.NewTool(urn.ToolKindHTTP, "petstore", "get_pet")
	deletedPet := urn.NewTool(urn.ToolKindHTTP, "petstore", "delete_pet")
	stalePet := urn.NewTool(urn.ToolKindHTTP, "petstore", "stale_pet")
	failedPet := urn.NewTool(urn.ToolKindHTTP, "petstore", "failed_pet")
	forecast := urn.NewTool(urn.ToolKindFunction, "weather", "forecast")
	deletedForecast := urn.NewTool(urn.ToolKindFunction, "weather", "retired_forecast")
	failedForecast := urn.NewTool(urn.ToolKindFunction, "weather", "failed_forecast")
	prompt := urn.NewTool(urn.ToolKindPrompt, "prompts", "greet")
	otherTool := urn.NewTool(urn.ToolKindHTTP, "billing", "list_invoices")
	otherFunction := urn.NewTool(urn.ToolKindFunction, "billing", "refund")

	older := seedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, older, stalePet, "stale_pet")
	seedSummaryHTTPTool(t, ctx, ti, projectID, older, listPets, "list_pets")

	latest := seedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, listPets, "list_pets")
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, getPet, "get_pet")
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, deletedPet, "delete_pet")
	seedSummaryFunctionTool(t, ctx, ti, orgID, projectID, latest, forecast, "forecast")
	seedSummaryFunctionTool(t, ctx, ti, orgID, projectID, latest, deletedForecast, "retired_forecast")
	require.NoError(t, testrepo.New(ti.conn).SoftDeleteHTTPToolDefinitionFixture(ctx, testrepo.SoftDeleteHTTPToolDefinitionFixtureParams{
		ProjectID: projectID, DeploymentID: latest, ToolUrn: deletedPet,
	}))
	softDeleteSummaryFunctionTool(t, ctx, ti, projectID, latest, deletedForecast)

	failed := seedFailedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, failed, failedPet, "failed_pet")
	seedSummaryFunctionTool(t, ctx, ti, orgID, projectID, failed, failedForecast, "failed_forecast")

	_, err := templatesrepo.New(ti.conn).CreateTemplate(ctx, templatesrepo.CreateTemplateParams{
		ProjectID: projectID, ToolUrn: prompt, Name: "greet", Prompt: "Hello", Arguments: []byte("{}"), ToolsHint: []string{}, ToolUrnsHint: []string{},
	})
	require.NoError(t, err)

	otherLatest := seedSummaryDeployment(t, ctx, ti, orgID, otherProjectID)
	seedSummaryHTTPTool(t, ctx, ti, otherProjectID, otherLatest, otherTool, "list_invoices")
	seedSummaryFunctionTool(t, ctx, ti, orgID, otherProjectID, otherLatest, otherFunction, "refund")

	everything := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{
		listPets, getPet, deletedPet, stalePet, failedPet, forecast, deletedForecast, failedForecast, prompt,
	})
	httpOnly := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{listPets, stalePet})
	functionOnly := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{forecast, failedForecast})
	// Only the latest version counts.
	versioned := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{listPets, getPet, forecast}, []urn.Tool{getPet})
	other := seedSummaryToolset(t, ctx, ti, orgID, otherProjectID, []urn.Tool{otherTool, otherFunction, listPets})

	rows, err := mcpserversrepo.New(ti.conn).ListToolsetSummariesByIDs(ctx, mcpserversrepo.ListToolsetSummariesByIDsParams{
		ToolsetIds:     []uuid.UUID{everything.ID, httpOnly.ID, functionOnly.ID, versioned.ID, other.ID},
		OrganizationID: orgID,
		ProjectIds:     []uuid.UUID{projectID, otherProjectID},
	})
	require.NoError(t, err)
	counts := make(map[uuid.UUID]int64, len(rows))
	for _, row := range rows {
		counts[row.ID] = row.ToolCount
	}
	require.Equal(t, map[uuid.UUID]int64{
		// list_pets, get_pet, forecast, greet.
		everything.ID:   4,
		httpOnly.ID:     1,
		functionOnly.ID: 1,
		versioned.ID:    1,
		// list_invoices and refund; list_pets is another project's tool.
		other.ID: 2,
	}, counts)
}

// ListEffectiveMCPServerToolAnnotations reads the hints each HTTP and function
// tool of the latest completed deployment carries. Tools of an older or a newer
// failed deployment, and deleted definitions, contribute nothing.
func TestListEffectiveMCPServerToolAnnotations_ReadsHintsFromTheLatestCompletedDeployment(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	orgID, projectID := summaryAuth(t, ctx)

	listPets := urn.NewTool(urn.ToolKindHTTP, "petstore", "list_pets")
	deletePet := urn.NewTool(urn.ToolKindHTTP, "petstore", "delete_pet")
	removedPet := urn.NewTool(urn.ToolKindHTTP, "petstore", "removed_pet")
	stalePet := urn.NewTool(urn.ToolKindHTTP, "petstore", "stale_pet")
	failedPet := urn.NewTool(urn.ToolKindHTTP, "petstore", "failed_pet")
	forecast := urn.NewTool(urn.ToolKindFunction, "weather", "forecast")
	retiredForecast := urn.NewTool(urn.ToolKindFunction, "weather", "retired_forecast")
	failedForecast := urn.NewTool(urn.ToolKindFunction, "weather", "failed_forecast")

	older := seedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, older, stalePet, "stale_pet")
	setSummaryToolHints(t, ctx, ti, "http_tool_definitions", older, stalePet, annotationHints{readOnly: hint(true)})
	// list_pets also exists on the older deployment with other hints; the
	// latest deployment's hints win.
	seedSummaryHTTPTool(t, ctx, ti, projectID, older, listPets, "list_pets")
	setSummaryToolHints(t, ctx, ti, "http_tool_definitions", older, listPets, annotationHints{destructive: hint(true)})

	latest := seedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, listPets, "list_pets")
	setSummaryToolHints(t, ctx, ti, "http_tool_definitions", latest, listPets, annotationHints{
		readOnly: hint(true), destructive: hint(false), idempotent: hint(true), openWorld: hint(false),
	})
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, deletePet, "delete_pet")
	setSummaryToolHints(t, ctx, ti, "http_tool_definitions", latest, deletePet, annotationHints{
		readOnly: hint(false), destructive: hint(true),
	})
	seedSummaryHTTPTool(t, ctx, ti, projectID, latest, removedPet, "removed_pet")
	require.NoError(t, testrepo.New(ti.conn).SoftDeleteHTTPToolDefinitionFixture(ctx, testrepo.SoftDeleteHTTPToolDefinitionFixtureParams{
		ProjectID: projectID, DeploymentID: latest, ToolUrn: removedPet,
	}))
	seedSummaryFunctionTool(t, ctx, ti, orgID, projectID, latest, forecast, "forecast")
	setSummaryToolHints(t, ctx, ti, "function_tool_definitions", latest, forecast, annotationHints{
		readOnly: hint(true), openWorld: hint(true),
	})
	seedSummaryFunctionTool(t, ctx, ti, orgID, projectID, latest, retiredForecast, "retired_forecast")
	softDeleteSummaryFunctionTool(t, ctx, ti, projectID, latest, retiredForecast)

	failed := seedFailedSummaryDeployment(t, ctx, ti, orgID, projectID)
	seedSummaryHTTPTool(t, ctx, ti, projectID, failed, failedPet, "failed_pet")
	seedSummaryFunctionTool(t, ctx, ti, orgID, projectID, failed, failedForecast, "failed_forecast")

	toolset := seedSummaryToolset(t, ctx, ti, orgID, projectID, []urn.Tool{
		listPets, deletePet, removedPet, stalePet, failedPet, forecast, retiredForecast, failedForecast,
	})
	server := seedSummaryServer(t, ctx, ti, projectID, toolset.ID)

	rows, err := mcpserversrepo.New(ti.conn).ListEffectiveMCPServerToolAnnotations(ctx, mcpserversrepo.ListEffectiveMCPServerToolAnnotationsParams{
		McpServerID: server.ID,
		ProjectID:   projectID,
	})
	require.NoError(t, err)
	require.Equal(t, []mcpserversrepo.ListEffectiveMCPServerToolAnnotationsRow{
		{ToolName: "delete_pet", ReadOnlyHint: hint(false), DestructiveHint: hint(true)},
		{ToolName: "forecast", ReadOnlyHint: hint(true), OpenWorldHint: hint(true)},
		{ToolName: "list_pets", ReadOnlyHint: hint(true), DestructiveHint: hint(false), IdempotentHint: hint(true), OpenWorldHint: hint(false)},
	}, rows)

	dispositions, err := ti.dispositions.Dispositions(ctx, server.ID.String(), projectID.String())
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"delete_pet": "destructive",
		"forecast":   "read_only",
		"list_pets":  "read_only",
	}, dispositions)
}
