package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type headerParamsTestCall struct {
	plan        *HTTPToolCallPlan
	body        []byte
	userConfig  map[string]string
	recorder    *httptest.ResponseRecorder
	upstreamHit *http.Request
}

func newHeaderParamsTestPlan(serverURL string) *HTTPToolCallPlan {
	return &HTTPToolCallPlan{
		ServerEnvVar:       "TEST_SERVER_URL",
		DefaultServerUrl:   NullString{Value: serverURL, Valid: true},
		Security:           []*HTTPToolSecurity{},
		SecurityScopes:     map[string][]string{},
		Method:             http.MethodGet,
		Path:               "/test",
		Schema:             []byte{},
		HeaderParams:       map[string]*HTTPParameter{},
		QueryParams:        map[string]*HTTPParameter{},
		PathParams:         map[string]*HTTPParameter{},
		RequestContentType: NullString{Value: "application/json", Valid: true},
		ResponseFilter:     nil,
	}
}

func simpleHeaderParam(name string) *HTTPParameter {
	return &HTTPParameter{Name: name, Style: "simple", Explode: new(false), AllowEmptyValue: false}
}

func marshalToolCallBody(t *testing.T, headers map[string]any, query map[string]any) []byte {
	t.Helper()

	bodyBytes, err := json.Marshal(ToolCallBody{
		PathParameters:       nil,
		QueryParameters:      query,
		HeaderParameters:     headers,
		Body:                 nil,
		ResponseFilter:       nil,
		EnvironmentVariables: nil,
		GramRequestSummary:   "",
	})
	require.NoError(t, err)
	return bodyBytes
}

// runHeaderParamsTestCall sends call.body through the proxy for call.plan,
// whose server URL must point at a server that stores the received request in
// call.upstreamHit.
func runHeaderParamsTestCall(t *testing.T, call *headerParamsTestCall) error {
	t.Helper()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	meterProvider := testenv.NewMeterProvider(t)
	enc := testenv.NewEncryptionClient(t)
	policy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)

	userConfig := toolconfig.NewCaseInsensitiveEnv()
	for k, v := range call.userConfig {
		userConfig.Set(k, v)
	}

	proxy := NewToolProxy(logger, tracerProvider, meterProvider, ToolCallSourceDirect, enc, nil, policy, funcs, nil, nil)
	call.recorder = httptest.NewRecorder()

	return proxy.Do(t.Context(), call.recorder, bytes.NewReader(call.body), toolconfig.ToolCallEnv{
		SystemEnv:  toolconfig.NewCaseInsensitiveEnv(),
		UserConfig: userConfig,
	}, NewHTTPToolCallPlan(newTestToolDescriptor(), call.plan), tm.HTTPLogAttributes{})
}

func newCapturingUpstream(t *testing.T, call *headerParamsTestCall) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call.upstreamHit = r
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestHeaderParamsOnlyDeclaredHeadersReachUpstream(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	randomHeader := "X-Undeclared-" + uuid.NewString()

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.HeaderParams["X-Request-Id"] = simpleHeaderParam("X-Request-Id")
	call.plan.Security = []*HTTPToolSecurity{
		{
			ID:           "bearer",
			Key:          "bearerAuth",
			Type:         NullString{Value: "http", Valid: true},
			Scheme:       NullString{Value: "bearer", Valid: true},
			Name:         NullString{Value: "", Valid: false},
			Placement:    NullString{Value: "header", Valid: true},
			OAuthTypes:   nil,
			OAuthFlows:   nil,
			EnvVariables: []string{"TEST_BEARER_TOKEN"},
		},
	}
	call.userConfig = map[string]string{"TEST_BEARER_TOKEN": "tenant-token"}
	call.body = marshalToolCallBody(t, map[string]any{
		"X-Forwarded-For": "203.0.113.7",
		"Cookie":          "session=from-call",
		"Authorization":   "Bearer from-call",
		randomHeader:      "from-call",
		"X-Request-Id":    "req-123",
	}, nil)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit)

	require.Empty(t, call.upstreamHit.Header.Values("X-Forwarded-For"))
	require.Empty(t, call.upstreamHit.Header.Values("Cookie"))
	require.Empty(t, call.upstreamHit.Header.Values(randomHeader))
	require.Equal(t, []string{"Bearer tenant-token"}, call.upstreamHit.Header.Values("Authorization"))
	require.Equal(t, "req-123", call.upstreamHit.Header.Get("X-Request-Id"))
}

func TestHeaderParamsReservedHeadersNotSentEvenWhenDeclared(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header string
	}{
		{name: "authorization", header: "Authorization"},
		{name: "cookie", header: "Cookie"},
		{name: "connection", header: "Connection"},
		{name: "upgrade", header: "Upgrade"},
		{name: "content type", header: "Content-Type"},
		{name: "forwarded", header: "Forwarded"},
		{name: "x-forwarded-for", header: "X-Forwarded-For"},
		{name: "x-forwarded-host lowercase", header: "x-forwarded-host"},
		{name: "x-real-ip", header: "X-Real-Ip"},
		{name: "proxy-authorization", header: "Proxy-Authorization"},
		{name: "api key header of an unset credential", header: "X-Api-Key"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
			upstream := newCapturingUpstream(t, call)

			call.plan = newHeaderParamsTestPlan(upstream.URL)
			call.plan.HeaderParams[tt.header] = simpleHeaderParam(tt.header)
			call.plan.Security = []*HTTPToolSecurity{
				{
					ID:           "apikey",
					Key:          "apiKeyAuth",
					Type:         NullString{Value: "apiKey", Valid: true},
					Scheme:       NullString{Value: "", Valid: false},
					Name:         NullString{Value: "X-API-KEY", Valid: true},
					Placement:    NullString{Value: "header", Valid: true},
					OAuthTypes:   nil,
					OAuthFlows:   nil,
					EnvVariables: []string{"TEST_API_KEY"},
				},
			}
			call.body = marshalToolCallBody(t, map[string]any{tt.header: "from-call"}, nil)

			require.NoError(t, runHeaderParamsTestCall(t, call))
			require.NotNil(t, call.upstreamHit)
			for _, v := range call.upstreamHit.Header.Values(tt.header) {
				require.NotEqual(t, "from-call", v, "reserved header %s must not carry the tool call value", tt.header)
			}
		})
	}
}

func TestQueryParamsOnlyDeclaredParametersReachUpstream(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.QueryParams["page"] = &HTTPParameter{Name: "page", Style: "form", Explode: new(true), AllowEmptyValue: false}
	call.plan.QueryParams["api_key"] = &HTTPParameter{Name: "api_key", Style: "form", Explode: new(true), AllowEmptyValue: false}
	call.plan.Security = []*HTTPToolSecurity{
		{
			ID:           "apikey",
			Key:          "apiKeyAuth",
			Type:         NullString{Value: "apiKey", Valid: true},
			Scheme:       NullString{Value: "", Valid: false},
			Name:         NullString{Value: "api_key", Valid: true},
			Placement:    NullString{Value: "query", Valid: true},
			OAuthTypes:   nil,
			OAuthFlows:   nil,
			EnvVariables: []string{"TEST_API_KEY"},
		},
	}
	call.body = marshalToolCallBody(t, nil, map[string]any{
		"page":       "2",
		"undeclared": "from-call",
		"api_key":    "from-call",
	})

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit)

	query := call.upstreamHit.URL.Query()
	require.Equal(t, "2", query.Get("page"))
	require.False(t, query.Has("undeclared"))
	require.False(t, query.Has("api_key"))
}

func TestToolCallRefusedWhenSchemaDoesNotCompile(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.Schema = []byte(`{"type":"object","properties":{"id":{"type":"string","pattern":"("}}}`)
	call.body = marshalToolCallBody(t, nil, nil)

	err := runHeaderParamsTestCall(t, call)
	require.Error(t, err)
	shareable, ok := errors.AsType[*oops.ShareableError](err)
	require.True(t, ok, "refused call must return an oops.ShareableError")
	require.Equal(t, oops.CodeInvalid, shareable.Code)
	require.Nil(t, call.upstreamHit, "refused call must not reach upstream")
}

func TestToolCallRefusedWhenBodyHasTrailingData(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.HeaderParams["X-Request-Id"] = simpleHeaderParam("X-Request-Id")
	call.plan.Schema = []byte(`{"type":"object","additionalProperties":false,"properties":{"headerParameters":{"type":"object","additionalProperties":false,"properties":{"X-Request-Id":{"type":"string"}}}}}`)
	call.body = []byte(`{"headerParameters":{"X-Request-Id":7}} {"trailing":true}`)

	err := runHeaderParamsTestCall(t, call)
	if err == nil {
		require.Equal(t, http.StatusBadRequest, call.recorder.Code)
	}
	require.Nil(t, call.upstreamHit, "a body with trailing data must not reach upstream")
}

func TestToolCallSchemaStillAcceptsValidInput(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.HeaderParams["X-Request-Id"] = simpleHeaderParam("X-Request-Id")
	call.plan.Schema = []byte(`{"type":"object","additionalProperties":false,"properties":{"headerParameters":{"type":"object","additionalProperties":false,"properties":{"X-Request-Id":{"type":"string"}}}}}`)
	call.body = []byte(`{"headerParameters":{"X-Request-Id":"req-123"}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit)
	require.Equal(t, "req-123", call.upstreamHit.Header.Get("X-Request-Id"))
}

func TestToolCallWithoutSchemaRefusedWhenBodyHasTrailingData(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.body = []byte(`{"body":{"a":1}} {"body":{"b":2}}`)

	err := runHeaderParamsTestCall(t, call)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrToolInputRejected)
	require.Nil(t, call.upstreamHit, "a body with trailing data must not reach upstream")
}

func TestPlatformToolRefusedWhenBodyHasTrailingData(t *testing.T) {
	t.Parallel()

	tracerProvider := testenv.NewTracerProvider(t)
	policy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)

	descriptor := newTestToolDescriptor()
	descriptor.URN = urn.NewTool(urn.ToolKindPlatform, "logs", "search_logs")
	plan := NewPlatformToolCallPlan(descriptor, &PlatformToolCallPlan{
		SourceSlug:  "logs",
		Managed:     false,
		OwnerKind:   "",
		OwnerID:     "",
		InputSchema: nil,
		Executor:    nil,
	})

	executor := &mockPlatformExecutor{}
	proxy := NewToolProxy(testenv.NewLogger(t), tracerProvider, testenv.NewMeterProvider(t), ToolCallSourceDirect, testenv.NewEncryptionClient(t), nil, policy, funcs, executor, nil)

	err = proxy.Do(t.Context(), httptest.NewRecorder(), bytes.NewReader([]byte(`{"limit":1} {"limit":2}`)), toolconfig.ToolCallEnv{
		SystemEnv:  toolconfig.NewCaseInsensitiveEnv(),
		UserConfig: toolconfig.NewCaseInsensitiveEnv(),
	}, plan, tm.HTTPLogAttributes{})
	require.Error(t, err)
	require.ErrorIs(t, err, ErrToolInputRejected)
	require.Nil(t, executor.requestBody, "a body with trailing data must not reach the platform tool")
}

func TestValidateToolCallBodyPreservesNumbers(t *testing.T) {
	t.Parallel()

	require.NoError(t, validateToolCallBody([]byte(`9007199254740993`), `{"type":"integer","const":9007199254740993}`))
	require.Error(t, validateToolCallBody([]byte(`9007199254740992`), `{"type":"integer","const":9007199254740993}`))
	require.NoError(t, validateToolCallBody([]byte(`1e400`), `{"type":"number"}`))
	require.ErrorIs(t, validateToolCallBody([]byte(`{} {}`), `{"type":"object"}`), errTrailingJSONData)
}

func apiKeySecurity(placement, name string) *HTTPToolSecurity {
	return &HTTPToolSecurity{
		ID:           "apikey",
		Key:          "apiKeyAuth",
		Type:         NullString{Value: "apiKey", Valid: true},
		Scheme:       NullString{Value: "", Valid: false},
		Name:         NullString{Value: name, Valid: true},
		Placement:    NullString{Value: placement, Valid: true},
		OAuthTypes:   nil,
		OAuthFlows:   nil,
		EnvVariables: []string{"TEST_API_KEY"},
	}
}

func explodedQueryParam(name string) *HTTPParameter {
	return &HTTPParameter{Name: name, Style: "form", Explode: new(true), AllowEmptyValue: false}
}

// explodedQuerySchema declares the object query parameter filter with the
// plain members role, status and the literal name filter[size], and a member
// color reachable only through $ref, a second object parameter other with the member role, a deepObject
// parameter deep with the member anything, and a primitive parameter page.
const explodedQuerySchema = `{
	"type":"object",
	"additionalProperties":false,
	"$defs":{"Color":{"type":"object","properties":{"color":{"type":"string"}}}},
	"properties":{
		"queryParameters":{
			"type":"object",
			"additionalProperties":false,
			"properties":{
				"filter":{"type":"object","properties":{"role":{"type":"string"},"status":{"type":"string"},"filter[size]":{"type":"string"}},"allOf":[{"$ref":"#/$defs/Color"}]},
				"other":{"type":"object","properties":{"role":{"type":"string"}}},
				"deep":{"type":"object","properties":{"anything":{"type":"string"},"a]b":{"type":"string"},"a":{"type":"string"}}},
				"flat":{"type":"object","properties":{"role":{"type":"string"}}},
				"page":{"type":"string"}
			}
		}
	}
}`

func TestQueryParamsExplodedObjectWireNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		query         string
		expectRefused bool
		expectQuery   map[string]string
	}{
		{
			name:          "declared members are sent",
			query:         `{"filter":{"role":"admin","status":"active"}}`,
			expectRefused: false,
			expectQuery:   map[string]string{"role": "admin", "status": "active"},
		},
		{
			name:          "form member named like deep object syntax is a literal member",
			query:         `{"filter":{"filter[size]":"large"}}`,
			expectRefused: false,
			expectQuery:   map[string]string{"filter[size]": "large"},
		},
		{
			name:          "form member with bracket syntax for an undeclared member is refused",
			query:         `{"filter":{"filter[role]":"x"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "deep object members are scoped to the parameter",
			query:         `{"deep":{"anything":"x"}}`,
			expectRefused: false,
			expectQuery:   map[string]string{"deep[anything]": "x"},
		},
		{
			name:          "member declared only through another schema form is refused",
			query:         `{"filter":{"color":"red"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "deep object member with a closing bracket in its name is sent",
			query:         `{"deep":{"a]b":"x"}}`,
			expectRefused: false,
			expectQuery:   map[string]string{"deep[a]b]": "x"},
		},
		{
			name:          "deep object member that extends a declared name is refused",
			query:         `{"deep":{"anything]x":"y"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "deep object member whose name extends a declared member is refused",
			query:         `{"deep":{"a][x":"y"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "undeclared empty member name is refused",
			query:         `{"flat":{"":"x"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "undeclared member of a non-exploded object is refused",
			query:         `{"flat":{"role":"a","injected":"b"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "declared members of a non-exploded object are sent",
			query:         `{"flat":{"role":"a"}}`,
			expectRefused: false,
			expectQuery:   map[string]string{"flat": "role,a"},
		},
		{
			name:          "undeclared deep object member is refused",
			query:         `{"deep":{"other":"x"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "undeclared member is refused",
			query:         `{"filter":{"role":"admin","injected":"x"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "member reserved for credentials is refused",
			query:         `{"filter":{"api_key":"from-call"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "member named like a sibling parameter is refused",
			query:         `{"filter":{"page":"9"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
		{
			name:          "two parameters expanding to the same name are refused",
			query:         `{"filter":{"role":"a"},"other":{"role":"b"}}`,
			expectRefused: true,
			expectQuery:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
			upstream := newCapturingUpstream(t, call)

			call.plan = newHeaderParamsTestPlan(upstream.URL)
			call.plan.Schema = []byte(explodedQuerySchema)
			call.plan.QueryParams["filter"] = explodedQueryParam("filter")
			call.plan.QueryParams["other"] = explodedQueryParam("other")
			call.plan.QueryParams["deep"] = &HTTPParameter{Name: "deep", Style: "deepObject", Explode: new(true), AllowEmptyValue: false}
			call.plan.QueryParams["page"] = explodedQueryParam("page")
			call.plan.QueryParams["flat"] = &HTTPParameter{Name: "flat", Style: "form", Explode: new(false), AllowEmptyValue: false}
			call.plan.Security = []*HTTPToolSecurity{apiKeySecurity("query", "api_key")}
			call.userConfig = map[string]string{"TEST_API_KEY": "tenant-key"}
			call.body = []byte(`{"queryParameters":` + tt.query + `}`)

			err := runHeaderParamsTestCall(t, call)
			if tt.expectRefused {
				require.Error(t, err)
				require.ErrorIs(t, err, ErrToolInputRejected)
				require.Nil(t, call.upstreamHit, "refused call must not reach upstream")
				return
			}

			require.NoError(t, err)
			require.NotNil(t, call.upstreamHit)
			query := call.upstreamHit.URL.Query()
			for k, v := range tt.expectQuery {
				require.Equal(t, v, query.Get(k), "query parameter %s", k)
			}
			require.Equal(t, "tenant-key", query.Get("api_key"))
		})
	}
}

// storedSchemaWithRequiredCredential is a tool input schema persisted for an
// operation that declares its API key header and query carriers as required
// parameters.
const storedSchemaWithRequiredCredential = `{
	"type":"object",
	"additionalProperties":false,
	"required":["headerParameters","queryParameters"],
	"properties":{
		"headerParameters":{
			"type":"object",
			"additionalProperties":false,
			"required":["X-API-KEY"],
			"properties":{"X-API-KEY":{"type":"string"},"X-Request-Id":{"type":"string"}}
		},
		"queryParameters":{
			"type":"object",
			"additionalProperties":false,
			"required":["api_key","page"],
			"properties":{"api_key":{"type":"string"},"page":{"type":"string"}}
		}
	}
}`

func TestRequiredCredentialParametersAreNotAskedOfCallers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{name: "call omits the credential parameters", body: `{"queryParameters":{"page":"2"}}`},
		{name: "call supplies the credential parameters", body: `{"headerParameters":{"X-API-KEY":"from-call"},"queryParameters":{"page":"2","api_key":"from-call"}}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
			upstream := newCapturingUpstream(t, call)

			call.plan = newHeaderParamsTestPlan(upstream.URL)
			call.plan.Schema = []byte(storedSchemaWithRequiredCredential)
			call.plan.HeaderParams["X-API-KEY"] = simpleHeaderParam("X-API-KEY")
			call.plan.HeaderParams["X-Request-Id"] = simpleHeaderParam("X-Request-Id")
			call.plan.QueryParams["api_key"] = explodedQueryParam("api_key")
			call.plan.QueryParams["page"] = explodedQueryParam("page")
			call.plan.Security = []*HTTPToolSecurity{apiKeySecurity("header", "X-API-KEY"), apiKeySecurity("query", "api_key")}
			call.userConfig = map[string]string{"TEST_API_KEY": "tenant-key"}
			call.body = []byte(tt.body)

			require.NoError(t, runHeaderParamsTestCall(t, call))
			require.NotNil(t, call.upstreamHit, "an authenticated call must reach upstream")
			require.Equal(t, []string{"tenant-key"}, call.upstreamHit.Header.Values("X-Api-Key"))
			require.Equal(t, []string{"tenant-key"}, call.upstreamHit.URL.Query()["api_key"])
			require.Equal(t, "2", call.upstreamHit.URL.Query().Get("page"))
		})
	}
}

func TestWithoutGatewayOwnedParametersRemovesCredentialFields(t *testing.T) {
	t.Parallel()

	owned := gatewayOwnedParameters(&HTTPToolCallPlan{
		ServerEnvVar:       "",
		DefaultServerUrl:   NullString{Value: "", Valid: false},
		Security:           []*HTTPToolSecurity{apiKeySecurity("header", "X-API-KEY"), apiKeySecurity("query", "api_key")},
		SecurityScopes:     nil,
		Method:             http.MethodGet,
		Path:               "/",
		Schema:             nil,
		HeaderParams:       nil,
		QueryParams:        nil,
		PathParams:         nil,
		RequestContentType: NullString{Value: "", Valid: false},
		ResponseFilter:     nil,
	})

	out, err := withoutGatewayOwnedParameters([]byte(storedSchemaWithRequiredCredential), owned)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"type":"object",
		"additionalProperties":false,
		"required":["queryParameters"],
		"properties":{
			"headerParameters":{
				"type":"object",
				"additionalProperties":false,
				"properties":{"X-Request-Id":{"type":"string"}}
			},
			"queryParameters":{
				"type":"object",
				"additionalProperties":false,
				"required":["page"],
				"properties":{"page":{"type":"string"}}
			}
		}
	}`, string(out))
}

func TestHealedQueryParametersAreDispatched(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.Schema = []byte(`{
		"type":"object",
		"additionalProperties":false,
		"properties":{"queryParameters":{"type":"object","additionalProperties":false,"properties":{
			"deep":{"type":"object","properties":{"role":{"type":"string"}},"additionalProperties":false}
		}}}
	}`)
	call.plan.QueryParams["deep"] = &HTTPParameter{Name: "deep", Style: "deepObject", Explode: new(true), AllowEmptyValue: false}
	call.body = []byte(`{"queryParameters":{"deep":"{\"role\":\"admin\"}"}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit)
	query := call.upstreamHit.URL.Query()
	require.Equal(t, "admin", query.Get("deep[role]"))
	require.False(t, query.Has("deep"))
}

func TestFormBodyKeepsNumberPrecision(t *testing.T) {
	t.Parallel()

	var form string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err == nil {
			form = r.PostForm.Get("n")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.Method = http.MethodPost
	call.plan.RequestContentType = NullString{Value: "application/x-www-form-urlencoded", Valid: true}
	call.plan.Schema = []byte(`{"type":"object","properties":{"body":{"type":"object","properties":{"n":{"type":"integer","const":9007199254740993}}}}}`)
	call.body = []byte(`{"body":{"n":9007199254740993}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.Equal(t, "9007199254740993", form)
}

func TestExtractPlatformPayloadRejectsWhitespaceOnly(t *testing.T) {
	t.Parallel()

	_, err := extractPlatformPayload([]byte(" \t\n"))
	require.Error(t, err)
	payload, err := extractPlatformPayload(nil)
	require.NoError(t, err)
	require.Empty(t, payload)
}

// An exploded query object may serialize only to member names listed in the
// plain properties of the parameter in the effective input schema.
func TestDeclaredQueryMembersArePlainPropertiesOnly(t *testing.T) {
	t.Parallel()

	schema := []byte(`{"$defs":{"base":{"properties":{"color":{"type":"string"}}}},
		"properties":{"queryParameters":{"properties":{
			"filter":{"$ref":"#/$defs/base","properties":{"size":{"type":"string"}},"allOf":[{"properties":{"shape":{"type":"string"}}}],"patternProperties":{"^x-":{"type":"string"}}},
			"referenced":{"$ref":"#/$defs/base"}
		}}}}`)
	root := decodeSchemaForMembers(schema)

	require.Equal(t, map[string]struct{}{"size": {}}, declaredQueryObjectMembers(root, "filter"))
	require.Empty(t, declaredQueryObjectMembers(root, "referenced"))
	require.Empty(t, declaredQueryObjectMembers(root, "missing"))
	require.Empty(t, declaredQueryObjectMembers(nil, "filter"))
}

func TestHealingPreservesValidQuerySibling(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"queryParameters":{"properties":{"filter":{"type":"object"},"label":{"type":"string"}}}}}`
	input := []byte(`{"queryParameters":{"filter":"{}","label":"\"blue\""}}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"queryParameters":{"filter":{},"label":"\"blue\""}}`, string(got))
}

func TestOwnedArgumentGroupLeftEmptyIsDropped(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.Method = http.MethodPost
	call.plan.Schema = []byte(`{"type":"object","properties":{"body":{"type":"object"}},"additionalProperties":false}`)
	call.body = []byte(`{"headerParameters":{"Content-Length":"0"},"body":{"label":"blue"}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit, "a call whose only extra group held gateway-owned arguments must reach upstream")
	require.Equal(t, http.StatusOK, call.recorder.Code)
}

func TestHeaderParamWithCarrierNameIsSentWhenToolHasNoSecurity(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	// A tool extracted from an operation with `security: []` stores no
	// security requirements, so its plan carries no credential schemes.
	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.Schema = []byte(storedSchemaWithRequiredCredential)
	call.plan.HeaderParams["X-API-KEY"] = simpleHeaderParam("X-API-KEY")
	call.plan.QueryParams["api_key"] = explodedQueryParam("api_key")
	call.plan.QueryParams["page"] = explodedQueryParam("page")
	call.body = []byte(`{"headerParameters":{"X-API-KEY":"public-value"},"queryParameters":{"api_key":"public-query","page":"2"}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit)
	require.Equal(t, []string{"public-value"}, call.upstreamHit.Header.Values("X-Api-Key"))
	require.Equal(t, "public-query", call.upstreamHit.URL.Query().Get("api_key"))
}

func TestHealingUnquotesFailingString(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"queryParameters":{"properties":{"role":{"type":"string","enum":["admin"]},"label":{"type":"string"}}}}}`
	input := []byte(`{"queryParameters":{"role":"\"admin\"","label":"\"blue\""}}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"queryParameters":{"role":"admin","label":"\"blue\""}}`, string(got))
}

func TestHealingParsesNestedStringifiedValues(t *testing.T) {
	t.Parallel()

	schema := `{"properties":{"body":{"type":"object","properties":{"inner":{"type":"object"}}}}}`
	input := []byte(`{"body":"{\"inner\":\"{\\\"a\\\":1}\"}"}`)
	got, err := validateAndAttemptHealing(t.Context(), testenv.NewLogger(t), input, schema)
	require.NoError(t, err)
	require.JSONEq(t, `{"body":{"inner":{"a":1}}}`, string(got))
}

func TestBodyBytesAreDispatchedAsSentWhenOwnedArgumentsAreRemoved(t *testing.T) {
	t.Parallel()

	var received []byte
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.Method = http.MethodPost
	call.plan.HeaderParams["Keep-Alive"] = simpleHeaderParam("Keep-Alive")
	call.plan.Schema = []byte(`{"type":"object","additionalProperties":false,"properties":{
		"headerParameters":{"type":"object","additionalProperties":false,"properties":{"Keep-Alive":{"type":"string"}}},
		"body":{"type":"object"}
	}}`)
	call.body = []byte(`{"headerParameters":{"Keep-Alive":"timeout=5"},"body":{"z": 1, "a": 2}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.JSONEq(t, `{"z":1,"a":2}`, string(received))
	require.Equal(t, `{"z": 1, "a": 2}`, string(received))
}

func TestToolCallWithDuplicateKeysIsRefused(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		`{"headerParameters":{"X-Request-Id":7},"headerParameters":{"Keep-Alive":"x"}}`,
		`{"headerParameters":{"X-Request-Id":"a","X-Request-Id":"b"}}`,
		`{"body":{"a":1,"a":2}}`,
	} {
		call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
		upstream := newCapturingUpstream(t, call)

		call.plan = newHeaderParamsTestPlan(upstream.URL)
		call.plan.HeaderParams["X-Request-Id"] = simpleHeaderParam("X-Request-Id")
		call.plan.HeaderParams["Keep-Alive"] = simpleHeaderParam("Keep-Alive")
		call.plan.Schema = []byte(`{"type":"object","additionalProperties":false,"properties":{
			"headerParameters":{"type":"object","additionalProperties":false,"properties":{"X-Request-Id":{"type":"string"},"Keep-Alive":{"type":"string"}}},
			"body":{"type":"object"}
		}}`)
		call.body = []byte(body)

		err := runHeaderParamsTestCall(t, call)
		require.ErrorIs(t, err, ErrToolInputRejected, "body %s", body)
		require.ErrorIs(t, err, errDuplicateJSONKey, "body %s", body)
		require.Nil(t, call.upstreamHit, "a call with duplicate keys must not reach upstream: %s", body)
	}
}

func TestToolCallFieldsAreMatchedByExactName(t *testing.T) {
	t.Parallel()

	call := &headerParamsTestCall{plan: nil, body: nil, userConfig: nil, recorder: nil, upstreamHit: nil}
	upstream := newCapturingUpstream(t, call)

	call.plan = newHeaderParamsTestPlan(upstream.URL)
	call.plan.HeaderParams["X-Request-Id"] = simpleHeaderParam("X-Request-Id")
	// An open root lets a differently cased field pass validation unvalidated.
	call.plan.Schema = []byte(`{"type":"object","properties":{
		"headerParameters":{"type":"object","additionalProperties":false,"properties":{"X-Request-Id":{"type":"string"}}}
	}}`)
	call.body = []byte(`{"HeaderParameters":{"X-Request-Id":7}}`)

	require.NoError(t, runHeaderParamsTestCall(t, call))
	require.NotNil(t, call.upstreamHit)
	require.Empty(t, call.upstreamHit.Header.Values("X-Request-Id"), "a field that does not match its exact name is not dispatched")
}

func TestCheckNoDuplicateJSONKeys(t *testing.T) {
	t.Parallel()

	require.NoError(t, checkNoDuplicateJSONKeys([]byte(`{"a":{"b":[{"c":1},{"c":2}],"d":"a"},"e":[1,"a",{"a":{}}]}`)))
	require.ErrorIs(t, checkNoDuplicateJSONKeys([]byte(`{"a":1,"b":{"x":[{"y":1,"y":2}]}}`)), errDuplicateJSONKey)
	require.ErrorIs(t, checkNoDuplicateJSONKeys([]byte(`{"a":{"k":"v"},"a":2}`)), errDuplicateJSONKey)
	require.NoError(t, checkNoDuplicateJSONKeys([]byte(`["a","a"]`)))
	require.NoError(t, checkNoDuplicateJSONKeys([]byte(`{"a":"b","b":"a"}`)))
}
