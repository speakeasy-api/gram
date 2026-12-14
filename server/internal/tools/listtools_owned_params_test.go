package tools_test

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agen "github.com/speakeasy-api/gram/server/gen/assets"
	dgen "github.com/speakeasy-api/gram/server/gen/deployments"
	gen "github.com/speakeasy-api/gram/server/gen/tools"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

const apiKeyCarrierSpec = `openapi: 3.0.3
info:
  title: Carrier
  version: 1.0.0
servers:
  - url: https://api.example.com
components:
  securitySchemes:
    headerKey:
      type: apiKey
      in: header
      name: X-API-KEY
security:
  - headerKey: []
paths:
  /items:
    get:
      operationId: listItems
      parameters:
        - name: X-Trace
          in: header
          schema:
            type: string
      responses:
        "200":
          description: ok
`

// storedSchemaWithCarrierFields is an input schema that lists the API key
// carrier and a reserved header next to a regular header parameter.
const storedSchemaWithCarrierFields = `{"type":"object","required":["headerParameters"],"properties":{"headerParameters":{"type":"object","required":["X-API-KEY"],"properties":{"X-API-KEY":{"type":"string"},"Connection":{"type":"string"},"X-Trace":{"type":"string"}}}}}`

func TestListToolsLeavesGatewayOwnedParametersOutOfStoredSchema(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsService(t, assetstest.NewTestBlobStore(t))

	bs := bytes.NewBufferString(apiKeyCarrierSpec)
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err)

	deployment, err := ti.deployments.CreateDeployment(ctx, &dgen.CreateDeploymentPayload{
		IdempotencyKey: "test-list-tools-owned-params",
		Openapiv3Assets: []*dgen.AddOpenAPIv3DeploymentAssetForm{
			{AssetID: ares.Asset.ID, Name: "carrier", Slug: "carrier"},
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
	require.NoError(t, err)

	// Store the schema as tools extracted with carrier fields hold it.
	updated, err := testrepo.New(ti.conn).SetHTTPToolDefinitionSchemaFixture(ctx, testrepo.SetHTTPToolDefinitionSchemaFixtureParams{
		Schema:       []byte(storedSchemaWithCarrierFields),
		DeploymentID: uuid.MustParse(deployment.Deployment.ID),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), updated)

	result, err := ti.service.ListTools(ctx, &gen.ListToolsPayload{
		Cursor:           nil,
		DeploymentID:     &deployment.Deployment.ID,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		Limit:            nil,
	})
	require.NoError(t, err)

	var found bool
	for _, tool := range result.Tools {
		if tool.HTTPToolDefinition == nil {
			continue
		}
		found = true
		var schema struct {
			Required   []string `json:"required"`
			Properties struct {
				HeaderParameters struct {
					Required   []string                   `json:"required"`
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"headerParameters"`
			} `json:"properties"`
		}
		require.NoError(t, json.Unmarshal([]byte(tool.HTTPToolDefinition.Schema), &schema))
		headers := schema.Properties.HeaderParameters
		require.Contains(t, headers.Properties, "X-Trace")
		require.NotContains(t, headers.Properties, "X-API-KEY")
		require.NotContains(t, headers.Properties, "Connection")
		require.Empty(t, headers.Required)
		require.Empty(t, schema.Required)
	}
	require.True(t, found, "the deployment must list an http tool")
}
