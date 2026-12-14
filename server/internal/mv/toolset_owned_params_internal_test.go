package mv

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	tsr "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

const storedSchemaWithCredentialFields = `{
	"type":"object",
	"required":["headerParameters","queryParameters"],
	"properties":{
		"headerParameters":{"type":"object","required":["X-API-KEY"],"properties":{
			"X-API-KEY":{"type":"string"},
			"X-Forwarded-For":{"type":"string"},
			"X-Trace":{"type":"string"}
		}},
		"queryParameters":{"type":"object","required":["api_key","page"],"properties":{
			"api_key":{"type":"string"},
			"page":{"type":"integer"}
		}}
	}
}`

// servedSchema holds the parts of a served HTTP tool input schema that the
// tests check.
type servedSchema struct {
	Required   []string `json:"required"`
	Properties struct {
		HeaderParameters servedGroup `json:"headerParameters"`
		QueryParameters  servedGroup `json:"queryParameters"`
	} `json:"properties"`
}

type servedGroup struct {
	Required   []string                   `json:"required"`
	Properties map[string]json.RawMessage `json:"properties"`
}

func apiKeySecurityEntry(deploymentID uuid.UUID, documentID uuid.NullUUID, key, placement, name string) tsr.HttpSecurity {
	return tsr.HttpSecurity{
		ID:                  uuid.New(),
		DeploymentID:        deploymentID,
		Openapiv3DocumentID: documentID,
		Key:                 key,
		Type:                pgtype.Text{String: "apiKey", Valid: true},
		Name:                pgtype.Text{String: name, Valid: true},
		InPlacement:         pgtype.Text{String: placement, Valid: true},
	}
}

func TestRemoveGatewayOwnedParametersFromServedSchema(t *testing.T) {
	t.Parallel()

	deploymentID := uuid.New()
	documentID := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	entries := map[SecurityDefinitionKey]tsr.HttpSecurity{
		{DeploymentID: deploymentID, OpenAPIv3DocumentID: documentID, Key: "headerKey"}: apiKeySecurityEntry(deploymentID, documentID, "headerKey", "header", "X-API-KEY"),
		{DeploymentID: deploymentID, OpenAPIv3DocumentID: documentID, Key: "queryKey"}:  apiKeySecurityEntry(deploymentID, documentID, "queryKey", "query", "api_key"),
	}
	tool := &types.HTTPToolDefinition{ToolUrn: "tools:http:test:op", Schema: storedSchemaWithCredentialFields}
	lookup := ToolEnvLookupParams{
		DeploymentID:        deploymentID,
		OpenAPIv3DocumentID: documentID,
		Security:            []byte(`[{"headerKey":[]},{"queryKey":[]}]`),
		ServerEnvVar:        "",
	}

	require.NoError(t, removeGatewayOwnedParameters(t.Context(), testenv.NewLogger(t), nil, []*types.HTTPToolDefinition{tool}, []ToolEnvLookupParams{lookup}, entries))

	var schema servedSchema
	require.NoError(t, json.Unmarshal([]byte(tool.Schema), &schema))
	headers := schema.Properties.HeaderParameters
	query := schema.Properties.QueryParameters
	require.Equal(t, []string{"X-Trace"}, slices.Sorted(maps.Keys(headers.Properties)))
	require.Empty(t, headers.Required)
	require.Equal(t, []string{"page"}, query.Required)
	require.Equal(t, []string{"page"}, slices.Sorted(maps.Keys(query.Properties)))
	require.Equal(t, []string{"queryParameters"}, schema.Required)
}

func TestRemoveGatewayOwnedParametersUsesOnlyTheToolsSchemes(t *testing.T) {
	t.Parallel()

	deploymentID := uuid.New()
	documentID := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	otherDocumentID := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	entries := map[SecurityDefinitionKey]tsr.HttpSecurity{
		// The same key in another OpenAPI document names a different carrier.
		{DeploymentID: deploymentID, OpenAPIv3DocumentID: otherDocumentID, Key: "headerKey"}: apiKeySecurityEntry(deploymentID, otherDocumentID, "headerKey", "header", "X-API-KEY"),
		// A scheme the tool does not require.
		{DeploymentID: deploymentID, OpenAPIv3DocumentID: documentID, Key: "queryKey"}: apiKeySecurityEntry(deploymentID, documentID, "queryKey", "query", "api_key"),
	}
	tool := &types.HTTPToolDefinition{ToolUrn: "tools:http:test:op", Schema: storedSchemaWithCredentialFields}
	lookup := ToolEnvLookupParams{
		DeploymentID:        deploymentID,
		OpenAPIv3DocumentID: documentID,
		Security:            []byte(`[{"headerKey":[]}]`),
		ServerEnvVar:        "",
	}

	require.NoError(t, removeGatewayOwnedParameters(t.Context(), testenv.NewLogger(t), nil, []*types.HTTPToolDefinition{tool}, []ToolEnvLookupParams{lookup}, entries))

	var schema servedSchema
	require.NoError(t, json.Unmarshal([]byte(tool.Schema), &schema))
	// Reserved headers are always removed; the carriers of other schemes stay.
	require.NotContains(t, schema.Properties.HeaderParameters.Properties, "X-Forwarded-For")
	require.Contains(t, schema.Properties.HeaderParameters.Properties, "X-API-KEY")
	require.Contains(t, schema.Properties.QueryParameters.Properties, "api_key")
}

func TestRemoveGatewayOwnedParametersKeepsUnreadableSchema(t *testing.T) {
	t.Parallel()

	tool := &types.HTTPToolDefinition{ToolUrn: "tools:http:test:op", Schema: `{not json`}
	lookup := ToolEnvLookupParams{DeploymentID: uuid.New(), OpenAPIv3DocumentID: uuid.NullUUID{}, Security: nil, ServerEnvVar: ""}

	require.NoError(t, removeGatewayOwnedParameters(t.Context(), testenv.NewLogger(t), nil, []*types.HTTPToolDefinition{tool}, []ToolEnvLookupParams{lookup}, nil))

	require.Equal(t, `{not json`, tool.Schema)
}

func TestRemoveGatewayOwnedParametersWithUnreadableSecurityKeepsReservedHeadersOut(t *testing.T) {
	t.Parallel()

	tool := &types.HTTPToolDefinition{ToolUrn: "tools:http:test:op", Schema: storedSchemaWithCredentialFields}
	lookup := ToolEnvLookupParams{
		DeploymentID:        uuid.New(),
		OpenAPIv3DocumentID: uuid.NullUUID{UUID: uuid.New(), Valid: true},
		Security:            []byte(`{"not":"a list"}`),
		ServerEnvVar:        "",
	}

	require.NoError(t, removeGatewayOwnedParameters(t.Context(), testenv.NewLogger(t), nil, []*types.HTTPToolDefinition{tool}, []ToolEnvLookupParams{lookup}, nil))

	var schema servedSchema
	require.NoError(t, json.Unmarshal([]byte(tool.Schema), &schema))
	require.NotContains(t, schema.Properties.HeaderParameters.Properties, "X-Forwarded-For")
	require.Contains(t, schema.Properties.HeaderParameters.Properties, "X-API-KEY")
}

func TestGatewayOwnedParametersForToolWithoutDocumentUseWholeDeployment(t *testing.T) {
	t.Parallel()

	deploymentID := uuid.New()
	documentID := uuid.NullUUID{UUID: uuid.New(), Valid: true}
	deploymentEntries := map[deploymentSecurityKey][]tsr.HttpSecurity{
		{DeploymentID: deploymentID, Key: "headerKey"}: {apiKeySecurityEntry(deploymentID, documentID, "headerKey", "header", "X-API-KEY")},
	}
	lookup := ToolEnvLookupParams{
		DeploymentID:        deploymentID,
		OpenAPIv3DocumentID: uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		Security:            []byte(`[{"headerKey":[]}]`),
		ServerEnvVar:        "",
	}

	owned, err := gatewayOwnedParametersForTool(lookup, nil, deploymentEntries)
	require.NoError(t, err)
	require.True(t, owned.Header("X-API-KEY"))

	other := lookup
	other.DeploymentID = uuid.New()
	owned, err = gatewayOwnedParametersForTool(other, nil, deploymentEntries)
	require.NoError(t, err)
	require.False(t, owned.Header("X-API-KEY"))
}
