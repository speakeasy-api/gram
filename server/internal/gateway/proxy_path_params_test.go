package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/oops"
	tm "github.com/speakeasy-api/gram/server/internal/telemetry"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

func TestPathParamsStayUnderOperationPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		basePath        string
		id              string
		expectRejected  bool
		expectedEscaped string
		expectedDecoded string
	}{
		{
			name:           "parent dot segment with trailing path",
			basePath:       "",
			id:             "../admin",
			expectRejected: true,
		},
		{
			name:           "multiple parent dot segments leaving server base path",
			basePath:       "/api/v1",
			id:             "../../admin",
			expectRejected: true,
		},
		{
			name:           "bare parent dot segment",
			basePath:       "/api/v1",
			id:             "..",
			expectRejected: true,
		},
		{
			name:           "bare current dot segment",
			basePath:       "/api/v1",
			id:             ".",
			expectRejected: true,
		},
		{
			name:           "current dot segment with trailing path",
			basePath:       "/api/v1",
			id:             "./admin",
			expectRejected: true,
		},
		{
			name:           "backslash dot segment",
			basePath:       "/api/v1",
			id:             `..\admin`,
			expectRejected: true,
		},
		{
			name:           "encoded parent dot segment with slash",
			basePath:       "/api/v1",
			id:             "%2e%2e/admin",
			expectRejected: true,
		},
		{
			name:           "encoded bare parent dot segment",
			basePath:       "/api/v1",
			id:             "%2e%2e",
			expectRejected: true,
		},
		{
			name:           "encoded current dot segment",
			basePath:       "/api/v1",
			id:             "%2e",
			expectRejected: true,
		},
		{
			name:           "encoded dot segment and slash",
			basePath:       "/api/v1",
			id:             "%2e%2e%2fadmin",
			expectRejected: true,
		},
		{
			name:           "uppercase encoded dot segment",
			basePath:       "/api/v1",
			id:             "%2E%2E/admin",
			expectRejected: true,
		},
		{
			name:           "double encoded dot segment",
			basePath:       "/api/v1",
			id:             "%252e%252e",
			expectRejected: true,
		},
		{
			name:           "encoded dot segment alongside invalid escape",
			basePath:       "/api/v1",
			id:             "%2e%2e%2f%ZZ",
			expectRejected: true,
		},
		{
			name:           "deeply nested encoded dot segment",
			basePath:       "/api/v1",
			id:             "%25252525252e%25252525252e",
			expectRejected: true,
		},
		{
			name:            "question mark in path parameter",
			basePath:        "/api/v1",
			id:              "123?admin=true",
			expectRejected:  false,
			expectedEscaped: "/api/v1/users/123%3Fadmin%3Dtrue",
			expectedDecoded: "/api/v1/users/123?admin=true",
		},
		{
			name:           "question mark followed by dot segment",
			basePath:       "/api/v1",
			id:             "123?a=b/../admin",
			expectRejected: true,
		},
		{
			name:            "fragment delimiter in path parameter",
			basePath:        "/api/v1",
			id:              "123#frag",
			expectRejected:  false,
			expectedEscaped: "/api/v1/users/123%23frag",
			expectedDecoded: "/api/v1/users/123#frag",
		},
		{
			name:           "fragment delimiter followed by dot segment",
			basePath:       "/api/v1",
			id:             "123#a/../admin",
			expectRejected: true,
		},
		{
			name:            "placeholder syntax in path parameter",
			basePath:        "/api/v1",
			id:              "{other}",
			expectRejected:  false,
			expectedEscaped: "/api/v1/users/%7Bother%7D",
			expectedDecoded: "/api/v1/users/{other}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var capturedRequest *http.Request
			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedRequest = r
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			t.Cleanup(mockServer.Close)

			err := callHTTPProxyForPathTest(t, mockServer.URL+tt.basePath, "/users/{id}", map[string]*HTTPParameter{
				"id": {
					Name:            "id",
					Style:           "simple",
					Explode:         new(false),
					AllowEmptyValue: false,
				},
			}, map[string]any{"id": tt.id})

			if tt.expectRejected {
				require.Error(t, err)
				shareable, ok := errors.AsType[*oops.ShareableError](err)
				require.True(t, ok, "rejected path parameter must return an oops.ShareableError")
				require.Equal(t, oops.CodeInvalid, shareable.Code)
				require.Nil(t, capturedRequest, "rejected request must not reach upstream")
				return
			}

			require.NoError(t, err)
			require.NotNil(t, capturedRequest)

			expectedPrefix := tt.basePath + "/users/"
			escapedPath := capturedRequest.URL.EscapedPath()
			require.True(t, strings.HasPrefix(escapedPath, expectedPrefix), "escaped path %q must stay under %q", escapedPath, expectedPrefix)

			remainder := strings.TrimPrefix(escapedPath, expectedPrefix)
			require.NotEmpty(t, remainder, "path segment after %q must not be empty", expectedPrefix)
			require.NotContains(t, remainder, "/", "substituted value must remain a single path segment in %q", escapedPath)
			require.Empty(t, capturedRequest.URL.RawQuery, "path parameter must not introduce a query string")
			require.Empty(t, capturedRequest.URL.Fragment, "path parameter must not introduce a fragment")

			cleanedPath := path.Clean(capturedRequest.URL.Path)
			require.True(t, strings.HasPrefix(cleanedPath, expectedPrefix), "cleaned decoded path %q must stay under %q", cleanedPath, expectedPrefix)

			require.Equal(t, tt.expectedEscaped, escapedPath)
			require.Equal(t, tt.expectedDecoded, capturedRequest.URL.Path)
		})
	}
}

func TestPathParamsLegitimateValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		basePath        string
		pathTemplate    string
		paramDefs       map[string]*HTTPParameter
		params          map[string]any
		expectedEscaped string
		expectedDecoded string
	}{
		{
			name:            "spaces in path parameter",
			basePath:        "/api/v1",
			pathTemplate:    "/users/{id}",
			params:          map[string]any{"id": "hello world"},
			expectedEscaped: "/api/v1/users/hello%20world",
			expectedDecoded: "/api/v1/users/hello world",
		},
		{
			name:            "literal percent-encoded sequence preserved",
			basePath:        "/api/v1",
			pathTemplate:    "/users/{id}",
			params:          map[string]any{"id": "hello%20world"},
			expectedEscaped: "/api/v1/users/hello%2520world",
			expectedDecoded: "/api/v1/users/hello%20world",
		},
		{
			name:            "bare percent sign encoded",
			basePath:        "/api/v1",
			pathTemplate:    "/users/{id}",
			params:          map[string]any{"id": "100%"},
			expectedEscaped: "/api/v1/users/100%25",
			expectedDecoded: "/api/v1/users/100%",
		},
		{
			name:            "slash inside identifier encoded as single segment",
			basePath:        "/api/v1",
			pathTemplate:    "/projects/{id}",
			params:          map[string]any{"id": "group/project"},
			expectedEscaped: "/api/v1/projects/group%2Fproject",
			expectedDecoded: "/api/v1/projects/group/project",
		},
		{
			name:            "dots inside non-dot segment names",
			basePath:        "/api/v1",
			pathTemplate:    "/releases/{version}",
			params:          map[string]any{"version": "v1.2.3..rc1"},
			expectedEscaped: "/api/v1/releases/v1.2.3..rc1",
			expectedDecoded: "/api/v1/releases/v1.2.3..rc1",
		},
		{
			name:         "simple style array preserves comma delimiter and escapes elements",
			basePath:     "",
			pathTemplate: "/users/{ids}",
			paramDefs: map[string]*HTTPParameter{
				"ids": {Name: "ids", Style: "simple", Explode: new(false), AllowEmptyValue: false},
			},
			params:          map[string]any{"ids": []string{"a/b", "c?d", "e"}},
			expectedEscaped: "/users/a%2Fb,c%3Fd,e",
			expectedDecoded: "/users/a/b,c?d,e",
		},
		{
			name:         "simple style object explode true",
			basePath:     "",
			pathTemplate: "/users/{filter}",
			paramDefs: map[string]*HTTPParameter{
				"filter": {Name: "filter", Style: "simple", Explode: new(true), AllowEmptyValue: false},
			},
			params:          map[string]any{"filter": map[string]any{"role": "a/b"}},
			expectedEscaped: "/users/role=a%2Fb",
			expectedDecoded: "/users/role=a/b",
		},
		{
			name:         "simple style object explode false",
			basePath:     "",
			pathTemplate: "/users/{filter}",
			paramDefs: map[string]*HTTPParameter{
				"filter": {Name: "filter", Style: "simple", Explode: new(false), AllowEmptyValue: false},
			},
			params:          map[string]any{"filter": map[string]any{"role": "a/b"}},
			expectedEscaped: "/users/role,a%2Fb",
			expectedDecoded: "/users/role,a/b",
		},
		{
			name:            "placeholder syntax does not expand a second parameter",
			basePath:        "/api/v1",
			pathTemplate:    "/users/{id}/items/{other}",
			params:          map[string]any{"id": "{other}", "other": "42"},
			expectedEscaped: "/api/v1/users/%7Bother%7D/items/42",
			expectedDecoded: "/api/v1/users/{other}/items/42",
		},
		{
			name:         "simple style object explode true escapes equals in key and value",
			basePath:     "",
			pathTemplate: "/users/{filter}",
			paramDefs: map[string]*HTTPParameter{
				"filter": {Name: "filter", Style: "simple", Explode: new(true), AllowEmptyValue: false},
			},
			params:          map[string]any{"filter": map[string]any{"display=name": "a=b/c"}},
			expectedEscaped: "/users/display%3Dname=a%3Db%2Fc",
			expectedDecoded: "/users/display=name=a=b/c",
		},
		{
			name:            "odata style parentheses in static template preserved with escaped slash",
			basePath:        "",
			pathTemplate:    "/Products({id})",
			params:          map[string]any{"id": "group/project"},
			expectedEscaped: "/Products(group%2Fproject)",
			expectedDecoded: "/Products(group/project)",
		},
		{
			name:            "colon inside parameter value encoded without colliding with template colon",
			basePath:        "",
			pathTemplate:    "/entries/{namespace}:{name}",
			params:          map[string]any{"namespace": "team:west", "name": "report"},
			expectedEscaped: "/entries/team%3Awest:report",
			expectedDecoded: "/entries/team:west:report",
		},
		{
			name:            "configured route with literal current dot segment still normalizes",
			basePath:        "",
			pathTemplate:    "/catalog/./items/{id}",
			params:          map[string]any{"id": "123"},
			expectedEscaped: "/catalog/items/123",
			expectedDecoded: "/catalog/items/123",
		},
		{
			name:            "unicode literal template preserves escaped slash in parameter",
			basePath:        "",
			pathTemplate:    "/café/{id}",
			params:          map[string]any{"id": "group/project"},
			expectedEscaped: "/caf%C3%A9/group%2Fproject",
			expectedDecoded: "/café/group/project",
		},
		{
			name:            "template with existing percent escape preserves parameter escape",
			basePath:        "",
			pathTemplate:    "/users/hello%20world/{id}",
			params:          map[string]any{"id": "group/project"},
			expectedEscaped: "/users/hello%20world/group%2Fproject",
			expectedDecoded: "/users/hello world/group/project",
		},
		{
			name:            "server URL with trailing slash",
			basePath:        "/api/v1/",
			pathTemplate:    "/users/{id}",
			params:          map[string]any{"id": "123"},
			expectedEscaped: "/api/v1/users/123",
			expectedDecoded: "/api/v1/users/123",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var capturedRequest *http.Request
			mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				capturedRequest = r
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			t.Cleanup(mockServer.Close)

			paramDefs := tt.paramDefs
			if paramDefs == nil {
				paramDefs = make(map[string]*HTTPParameter, len(tt.params))
				for name := range tt.params {
					paramDefs[name] = &HTTPParameter{
						Name:            name,
						Style:           "simple",
						Explode:         new(false),
						AllowEmptyValue: false,
					}
				}
			}

			err := callHTTPProxyForPathTest(t, mockServer.URL+tt.basePath, tt.pathTemplate, paramDefs, tt.params)
			require.NoError(t, err)
			require.NotNil(t, capturedRequest)
			require.Equal(t, tt.expectedEscaped, capturedRequest.URL.EscapedPath())
			require.Equal(t, tt.expectedEscaped, capturedRequest.RequestURI)
			require.Equal(t, tt.expectedDecoded, capturedRequest.URL.Path)
			require.Empty(t, capturedRequest.URL.RawQuery)
		})
	}
}

func TestSubstitutePathParamsAndJoinServerPath(t *testing.T) {
	t.Parallel()

	t.Run("substitutePathParams rejects unencoded separators and dot segments", func(t *testing.T) {
		t.Parallel()

		for _, bad := range []string{"../admin", "..", ".", "%2e%2e", "a/b", `a\b`, "a?b=1", "a#frag"} {
			_, err := substitutePathParams("/users/{id}", map[string]string{"id": bad})
			require.ErrorIs(t, err, errInvalidPathParamValue, "value %q should be rejected", bad)
		}
	})

	t.Run("substitutePathParams rejects dot segment formed with template prefix", func(t *testing.T) {
		t.Parallel()

		_, err := substitutePathParams("/users/.{id}", map[string]string{"id": "."})
		require.ErrorIs(t, err, errInvalidPathParamValue)
	})

	t.Run("joinServerPath enforces server base path", func(t *testing.T) {
		t.Parallel()

		got, err := joinServerPath("https://api.example.com/api/v1", "/users/123")
		require.NoError(t, err)
		require.Equal(t, "https://api.example.com/api/v1/users/123", got)

		got, err = joinServerPath("https://api.example.com/api/v1?version=2", "/users/123")
		require.NoError(t, err)
		require.Equal(t, "https://api.example.com/api/v1/users/123?version=2", got)

		got, err = joinServerPath("https://api.example.com/api/%76%31", "/café")
		require.NoError(t, err)
		require.Equal(t, "https://api.example.com/api/%76%31/caf%C3%A9", got)

		for _, escaped := range []string{"/../../admin", "/../v10/users", "/users/%2e%2e/%2e%2e/admin"} {
			_, err := joinServerPath("https://api.example.com/api/v1", escaped)
			require.ErrorIs(t, err, errPathOutsideServerBase, "path %q should be rejected", escaped)
		}
	})
}

func callHTTPProxyForPathTest(
	t *testing.T,
	serverURL string,
	pathTemplate string,
	paramDefs map[string]*HTTPParameter,
	pathParams map[string]any,
) error {
	t.Helper()

	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	meterProvider := testenv.NewMeterProvider(t)
	enc := testenv.NewEncryptionClient(t)
	policy, err := guardian.NewUnsafePolicy(tracerProvider, []string{})
	require.NoError(t, err)

	plan := &HTTPToolCallPlan{
		ServerEnvVar:       "TEST_SERVER_URL",
		DefaultServerUrl:   NullString{Value: serverURL, Valid: true},
		Security:           []*HTTPToolSecurity{},
		SecurityScopes:     map[string][]string{},
		Method:             http.MethodGet,
		Path:               pathTemplate,
		Schema:             []byte{},
		HeaderParams:       map[string]*HTTPParameter{},
		QueryParams:        map[string]*HTTPParameter{},
		PathParams:         paramDefs,
		RequestContentType: NullString{Value: "application/json", Valid: true},
		ResponseFilter:     nil,
	}

	bodyBytes, err := json.Marshal(ToolCallBody{
		PathParameters:       pathParams,
		QueryParameters:      nil,
		HeaderParameters:     nil,
		Body:                 nil,
		ResponseFilter:       nil,
		EnvironmentVariables: nil,
		GramRequestSummary:   "",
	})
	require.NoError(t, err)

	proxy := NewToolProxy(
		logger,
		tracerProvider,
		meterProvider,
		ToolCallSourceDirect,
		enc,
		nil,
		policy,
		funcs,
		nil,
		nil,
	)

	return proxy.Do(t.Context(), httptest.NewRecorder(), bytes.NewReader(bodyBytes), toolconfig.ToolCallEnv{
		SystemEnv:  toolconfig.NewCaseInsensitiveEnv(),
		UserConfig: toolconfig.NewCaseInsensitiveEnv(),
	}, NewHTTPToolCallPlan(newTestToolDescriptor(), plan), tm.HTTPLogAttributes{})
}
