package openapi

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
)

func extractVariableNamesTestDocument(t *testing.T, doc string) *extractedDocumentSpeakeasy {
	t.Helper()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, []byte(doc), ToolExtractorTask{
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

	return extracted
}

func TestExtractSecuritySchemesSkipsKeysOutsideVariableNameGrammar(t *testing.T) {
	t.Parallel()

	extracted := extractVariableNamesTestDocument(t, `
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
components:
  securitySchemes:
    validKey:
      type: apiKey
      in: header
      name: X-API-KEY
    'bad"key$(id)':
      type: http
      scheme: bearer
paths:
  /items:
    get:
      operationId: listItems
      responses:
        '200':
          description: OK
`)

	require.Contains(t, extracted.securitySchemes, "validKey")
	require.Equal(t, []string{"TEST_VALID_KEY"}, extracted.securitySchemes["validKey"].EnvVariables)
	require.NotContains(t, extracted.securitySchemes, `bad"key$(id)`)

	require.Len(t, extracted.securitySchemeErrors, 1)
	require.Contains(t, extracted.securitySchemeErrors[0].Error(), `"bad\"key$(id)"`)
	require.Contains(t, extracted.securitySchemeErrors[0].Error(), "skipping security scheme")

	require.Len(t, extracted.operations, 1)
	require.NoError(t, extracted.operations[0].err)
}

func TestExtractSecuritySchemesSkipsSchemesWithOverlongVariableNames(t *testing.T) {
	t.Parallel()

	// "TEST_" plus the key is exactly the length limit, so the bearer
	// scheme's single variable fits and the basic scheme's _USERNAME and
	// _PASSWORD variables do not.
	key := strings.Repeat("a", constants.VariableNameMaxLength-len("TEST_"))
	basicKey := strings.Repeat("b", constants.VariableNameMaxLength-len("TEST_"))

	extracted := extractVariableNamesTestDocument(t, `
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
components:
  securitySchemes:
    `+key+`:
      type: http
      scheme: bearer
    `+basicKey+`:
      type: http
      scheme: basic
paths:
  /items:
    get:
      operationId: listItems
      responses:
        '200':
          description: OK
`)

	require.Contains(t, extracted.securitySchemes, key)
	require.NotContains(t, extracted.securitySchemes, basicKey)
	require.Len(t, extracted.securitySchemeErrors, 1)
	require.Contains(t, extracted.securitySchemeErrors[0].Error(), "skipping security scheme")
	require.Contains(t, extracted.securitySchemeErrors[0].Error(), "_USERNAME")
}

func TestExtractOperationsDropSecurityAlternativesThatNeedASkippedScheme(t *testing.T) {
	t.Parallel()

	extracted := extractVariableNamesTestDocument(t, `
openapi: 3.1.0
info:
  title: Test API
  version: 1.0.0
components:
  securitySchemes:
    validKey:
      type: apiKey
      in: header
      name: X-API-KEY
    'bad key':
      type: http
      scheme: bearer
security:
  - 'bad key': []
paths:
  /only-skipped:
    get:
      operationId: onlySkipped
      responses:
        '200':
          description: OK
  /with-alternative:
    get:
      operationId: withAlternative
      security:
        - 'bad key': []
        - validKey: []
      responses:
        '200':
          description: OK
  /skipped-or-anonymous:
    get:
      operationId: skippedOrAnonymous
      security:
        - 'bad key': []
          validKey: []
        - {}
      responses:
        '200':
          description: OK
  /unaffected:
    get:
      operationId: unaffected
      security:
        - validKey: []
      responses:
        '200':
          description: OK
`)

	byOpID := map[string]operationResult{}
	for _, op := range extracted.operations {
		byOpID[op.opID] = op
	}

	require.Error(t, byOpID["onlySkipped"].err, "an operation whose every security alternative needs a skipped scheme is skipped")
	require.Contains(t, byOpID["onlySkipped"].err.Error(), "skipped security scheme")
	require.Nil(t, byOpID["onlySkipped"].def)

	require.NoError(t, byOpID["withAlternative"].err)
	require.JSONEq(t, `[{"validKey":[]}]`, string(byOpID["withAlternative"].def.Security))

	require.NoError(t, byOpID["skippedOrAnonymous"].err)
	require.JSONEq(t, `[{}]`, string(byOpID["skippedOrAnonymous"].def.Security))

	require.NoError(t, byOpID["unaffected"].err)
	require.JSONEq(t, `[{"validKey":[]}]`, string(byOpID["unaffected"].def.Security))
}

func TestWithoutSkippedSecuritySchemesLeavesOptOutUnchanged(t *testing.T) {
	t.Parallel()

	skipped := map[string]skippedSecurityScheme{"bad key": {apiKeyIn: "", apiKeyName: ""}}

	got, err := withoutSkippedSecuritySchemes([]byte("[]"), skipped)
	require.NoError(t, err)
	require.Equal(t, "[]", string(got))

	got, err = withoutSkippedSecuritySchemes(nil, skipped)
	require.NoError(t, err)
	require.Nil(t, got)
}

func TestExtractOperationsKeepCredentialCarriersOfDroppedAlternativesOutOfToolInputs(t *testing.T) {
	t.Parallel()

	extracted := extractVariableNamesTestDocument(t, `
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
    'bad key':
      type: apiKey
      in: header
      name: X-BAD-KEY
    bearer:
      type: http
      scheme: bearer
paths:
  /items:
    get:
      operationId: listItems
      security:
        - headerKey: []
          'bad key': []
        - bearer: []
      parameters:
        - name: X-API-KEY
          in: header
          required: true
          schema:
            type: string
        - name: X-BAD-KEY
          in: header
          required: true
          schema:
            type: string
        - name: X-Request-Id
          in: header
          schema:
            type: string
      responses:
        '200':
          description: OK
`)

	require.Len(t, extracted.operations, 1)
	op := extracted.operations[0]
	require.NoError(t, op.err)
	require.NotNil(t, op.def)
	require.JSONEq(t, `[{"bearer":[]}]`, string(op.def.Security))

	schema := strings.ToLower(string(op.def.Schema))
	require.Contains(t, schema, "x-request-id")
	require.NotContains(t, schema, "x-api-key", "a credential of a dropped alternative is not a tool input")
	require.NotContains(t, schema, "x-bad-key", "a skipped scheme's credential is not a tool input")

	headerSettings := strings.ToLower(string(op.def.HeaderSettings))
	require.NotContains(t, headerSettings, "x-api-key")
	require.NotContains(t, headerSettings, "x-bad-key")
}
