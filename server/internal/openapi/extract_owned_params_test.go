package openapi

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestExtractLeavesGatewayOwnedParametersOutOfToolSchema(t *testing.T) {
	t.Parallel()

	doc := []byte(`
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
components:
  securitySchemes:
    headerKey:
      type: apiKey
      in: header
      name: X-API-KEY
    queryKey:
      type: apiKey
      in: query
      name: api_key
security:
  - headerKey: []
  - queryKey: []
paths:
  /items:
    get:
      operationId: listItems
      parameters:
        - name: x-api-key
          in: header
          required: true
          schema:
            type: string
        - name: Authorization
          in: header
          required: true
          schema:
            type: string
        - name: X-Request-Id
          in: header
          required: true
          schema:
            type: string
        - name: api_key
          in: query
          required: true
          schema:
            type: string
        - name: page
          in: query
          schema:
            type: integer
      responses:
        '200':
          description: OK
`)

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, ToolExtractorTask{
		Parser:             "speakeasy",
		DocInfo:            &types.OpenAPIv3DeploymentAsset{Name: "test", Slug: "test", ID: "a", AssetID: "b"},
		ProjectID:          uuid.New(),
		DeploymentID:       uuid.New(),
		DocumentID:         uuid.New(),
		DocURL:             nil,
		ProjectSlug:        "c",
		OrgSlug:            "d",
		OnOperationSkipped: nil,
	})
	require.NoError(t, err)
	require.Len(t, extracted.operations, 1)
	result := extracted.operations[0]
	require.NoError(t, result.err)
	require.NotNil(t, result.def)

	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Required   []string                   `json:"required"`
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(result.def.Schema, &schema))

	headers := schema.Properties["headerParameters"]
	require.Contains(t, headers.Properties, "X-Request-Id")
	require.NotContains(t, headers.Properties, "x-api-key")
	require.NotContains(t, headers.Properties, "Authorization")
	require.Equal(t, []string{"X-Request-Id"}, headers.Required)

	query := schema.Properties["queryParameters"]
	require.Contains(t, query.Properties, "page")
	require.NotContains(t, query.Properties, "api_key")
	require.Empty(t, query.Required)
	require.Contains(t, schema.Required, "headerParameters")
	require.NotContains(t, schema.Required, "queryParameters")

	var headerSettings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(result.def.HeaderSettings, &headerSettings))
	require.Contains(t, headerSettings, "X-Request-Id")
	require.NotContains(t, headerSettings, "x-api-key")
	require.NotContains(t, headerSettings, "Authorization")

	var querySettings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(result.def.QuerySettings, &querySettings))
	require.Contains(t, querySettings, "page")
	require.NotContains(t, querySettings, "api_key")
}

func TestExtractKeepsClosedSchemaWhenOnlyGatewayOwnedParameters(t *testing.T) {
	t.Parallel()

	doc := []byte(`
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
components:
  securitySchemes:
    queryKey:
      type: apiKey
      in: query
      name: api_key
security:
  - queryKey: []
paths:
  /items:
    get:
      operationId: listItems
      parameters:
        - name: api_key
          in: query
          required: true
          schema:
            type: string
      responses:
        '200':
          description: OK
`)

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, ToolExtractorTask{
		Parser:             "speakeasy",
		DocInfo:            &types.OpenAPIv3DeploymentAsset{Name: "test", Slug: "test", ID: "a", AssetID: "b"},
		ProjectID:          uuid.New(),
		DeploymentID:       uuid.New(),
		DocumentID:         uuid.New(),
		DocURL:             nil,
		ProjectSlug:        "c",
		OrgSlug:            "d",
		OnOperationSkipped: nil,
	})
	require.NoError(t, err)
	require.Len(t, extracted.operations, 1)
	result := extracted.operations[0]
	require.NoError(t, result.err)
	require.NotNil(t, result.def)
	require.JSONEq(t, `{"type":"object","properties":{},"additionalProperties":false}`, string(result.def.Schema))
}

func TestExtractOwnedParametersFollowOperationSecurity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		operationSection string
		expectCarrier    bool
	}{
		{name: "omitted operation security inherits the document schemes", operationSection: "", expectCarrier: false},
		{name: "explicit empty operation security owns no carriers", operationSection: "      security: []\n", expectCarrier: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := []byte(`
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
components:
  securitySchemes:
    headerKey:
      type: apiKey
      in: header
      name: X-API-KEY
    queryKey:
      type: apiKey
      in: query
      name: api_key
security:
  - headerKey: []
    queryKey: []
paths:
  /items:
    get:
      operationId: listItems
` + tt.operationSection + `      parameters:
        - name: X-API-KEY
          in: header
          required: true
          schema:
            type: string
        - name: api_key
          in: query
          required: true
          schema:
            type: string
        - name: Authorization
          in: header
          schema:
            type: string
      responses:
        '200':
          description: OK
`)

			logger := testenv.NewLogger(t)
			tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
			extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, ToolExtractorTask{
				Parser:             "speakeasy",
				DocInfo:            &types.OpenAPIv3DeploymentAsset{Name: "test", Slug: "test", ID: "a", AssetID: "b"},
				ProjectID:          uuid.New(),
				DeploymentID:       uuid.New(),
				DocumentID:         uuid.New(),
				DocURL:             nil,
				ProjectSlug:        "c",
				OrgSlug:            "d",
				OnOperationSkipped: nil,
			})
			require.NoError(t, err)
			require.Len(t, extracted.operations, 1)
			result := extracted.operations[0]
			require.NoError(t, result.err)
			require.NotNil(t, result.def)

			var schema struct {
				Properties map[string]struct {
					Required   []string                   `json:"required"`
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"properties"`
			}
			require.NoError(t, json.Unmarshal(result.def.Schema, &schema))

			var headerSettings, querySettings map[string]json.RawMessage
			if len(result.def.HeaderSettings) > 0 {
				require.NoError(t, json.Unmarshal(result.def.HeaderSettings, &headerSettings))
			}
			if len(result.def.QuerySettings) > 0 {
				require.NoError(t, json.Unmarshal(result.def.QuerySettings, &querySettings))
			}

			if tt.expectCarrier {
				require.JSONEq(t, `[]`, string(result.def.Security), "an explicit opt-out stores no security requirements")
			} else {
				require.JSONEq(t, `[{"headerKey":[],"queryKey":[]}]`, string(result.def.Security), "omitted security inherits the document requirements")
			}

			headers := schema.Properties["headerParameters"]
			query := schema.Properties["queryParameters"]
			require.NotContains(t, headers.Properties, "Authorization", "reserved headers belong to the gateway for every operation")
			require.NotContains(t, headerSettings, "Authorization")
			if tt.expectCarrier {
				require.Contains(t, headers.Properties, "X-API-KEY")
				require.Contains(t, headers.Required, "X-API-KEY")
				require.Contains(t, headerSettings, "X-API-KEY")
				require.Contains(t, query.Properties, "api_key")
				require.Contains(t, query.Required, "api_key")
				require.Contains(t, querySettings, "api_key")
				return
			}
			require.NotContains(t, headers.Properties, "X-API-KEY")
			require.NotContains(t, headerSettings, "X-API-KEY")
			require.NotContains(t, query.Properties, "api_key")
			require.NotContains(t, querySettings, "api_key")
		})
	}
}

func TestOperationOptsOutOfSecurityKeepsNilAndEmptyApart(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name     string
		section  string
		expected bool
	}{
		{name: "omitted", section: "", expected: false},
		{name: "explicit empty", section: "      security: []\n", expected: true},
		{name: "explicit requirement", section: "      security:\n        - headerKey: []\n", expected: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := []byte(`
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
paths:
  /items:
    get:
      operationId: listItems
` + tt.section + `      responses:
        '200':
          description: OK
`)
			parsed, err := parseSpeakeasy(t.Context(), testenv.NewTracerProvider(t).Tracer("test"), bytes.NewReader(doc))
			require.NoError(t, err)
			pathItem, ok := parsed.Paths.Get("/items")
			require.True(t, ok)
			require.Equal(t, tt.expected, operationOptsOutOfSecurity(pathItem.GetObject().Get()))
		})
	}
}
