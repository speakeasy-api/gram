package deployments_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	agen "github.com/speakeasy-api/gram/server/gen/assets"
	gen "github.com/speakeasy-api/gram/server/gen/deployments"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func deploymentLogMessages(t *testing.T, ctx context.Context, ti *testInstance, deploymentID string) []string {
	t.Helper()

	logs, err := ti.service.GetDeploymentLogs(ctx, &gen.GetDeploymentLogsPayload{
		DeploymentID:     deploymentID,
		Cursor:           nil,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err, "get deployment logs")

	messages := make([]string, 0, len(logs.Events))
	for _, event := range logs.Events {
		messages = append(messages, event.Message)
	}

	return messages
}

func TestCreateDeployment_WithFunctions_RejectsInvalidVariableNames(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	manifest := []byte(`{
  "version": "0.0.0",
  "tools": [
    {
      "name": "lookup",
      "description": "Look something up",
      "inputSchema": {"type": "object", "properties": {}},
      "variables": {
        "API_KEY": {"description": "A valid variable"},
        "BAD NAME$(id)": {"description": "A variable outside the grammar"}
      }
    }
  ]
}`)

	dep := createFunctionsDeploymentForManifest(t, ctx, ti, manifest, "test-functions-invalid-variable-names")
	require.Equal(t, "failed", dep.Deployment.Status, "a manifest with an invalid variable name fails the deployment")

	functionTools, err := testrepo.New(ti.conn).ListDeploymentFunctionsTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err, "list deployment function tools")
	require.Empty(t, functionTools, "a failed manifest creates no tools")

	var found bool
	for _, msg := range deploymentLogMessages(t, ctx, ti, dep.Deployment.ID) {
		if strings.Contains(msg, "declares invalid variable names") {
			found = true
			require.Contains(t, msg, `tool 0 ("lookup"): variable name "BAD NAME$(id)"`)
			require.NotContains(t, msg, `"API_KEY"`)
		}
	}
	require.True(t, found, "deployment logs name the invalid variable")
}

func TestCreateDeployment_WithFunctions_RejectsInvalidAuthInputVariableName(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	manifest := []byte(`{
  "version": "0.0.0",
  "tools": [
    {
      "name": "lookup",
      "description": "Look something up",
      "inputSchema": {"type": "object", "properties": {}},
      "authInput": {"type": "oauth2", "variable": "TOKEN\"; echo"}
    }
  ]
}`)

	dep := createFunctionsDeploymentForManifest(t, ctx, ti, manifest, "test-functions-invalid-auth-input-variable")
	require.Equal(t, "failed", dep.Deployment.Status, "an auth input with an invalid variable name fails the deployment")

	var found bool
	for _, msg := range deploymentLogMessages(t, ctx, ti, dep.Deployment.ID) {
		if strings.Contains(msg, `tool 0 ("lookup") auth input: variable name "TOKEN\"; echo"`) {
			found = true
		}
	}
	require.True(t, found, "deployment logs name the invalid auth input variable")
}

func TestCreateDeployment_OpenAPI_SkipsSecuritySchemesWithInvalidKeys(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	doc := []byte(`openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
servers:
  - url: https://api.example.com
components:
  securitySchemes:
    apiKey:
      type: apiKey
      in: header
      name: X-API-KEY
    'bad key$(id)':
      type: http
      scheme: bearer
security:
  - apiKey: []
paths:
  /items:
    get:
      operationId: listItems
      responses:
        '200':
          description: OK
  /secured:
    get:
      operationId: getSecured
      security:
        - 'bad key$(id)': []
      responses:
        '200':
          description: OK
`)
	bs := bytes.NewBuffer(doc)
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-openapi-invalid-security-scheme-key",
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
	require.Equal(t, "completed", dep.Deployment.Status, "an invalid security scheme key does not fail the deployment")

	httpTools, err := testrepo.New(ti.conn).ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err, "list deployment http tools")
	require.Len(t, httpTools, 1, "operations that do not need the skipped scheme still deploy")
	require.Equal(t, "listItems", httpTools[0].Openapiv3Operation.String)

	var foundScheme, foundOperation bool
	for _, msg := range deploymentLogMessages(t, ctx, ti, dep.Deployment.ID) {
		if strings.Contains(msg, `"bad key$(id)"`) && strings.Contains(msg, "skipping security scheme") {
			foundScheme = true
		}
		if strings.Contains(msg, "getSecured") && strings.Contains(msg, "skipped security scheme") {
			foundOperation = true
		}
	}
	require.True(t, foundScheme, "deployment logs name the skipped security scheme")
	require.True(t, foundOperation, "deployment logs name the operation that needs only the skipped scheme")
}
