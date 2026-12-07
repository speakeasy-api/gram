package mcp_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func TestHandleGetServer_ContentNegotiation(t *testing.T) {
	t.Parallel()
	ctx, testInstance := newTestMCPService(t)

	// Create metadata service using the same dependencies
	metadataService := mcpmetadata.NewService(
		testInstance.logger,
		testInstance.tracerProvider,
		testenv.NewMeterProvider(t),
		testInstance.conn,
		testInstance.sessionManager,
		testInstance.serverURL,
		testInstance.siteURL,
		testInstance.cacheAdapter,
		authz.NewEngine(testInstance.logger, testInstance.conn, nil, workos.NewStubClient()),
		testInstance.audit,
		nil,
	)

	tests := []struct {
		name                string
		acceptHeader        string
		expectedStatusCode  int
		expectedContentType string
		shouldReturnJSON    bool
	}{
		{
			name:                "no accept header returns 405 JSON",
			acceptHeader:        "",
			expectedStatusCode:  http.StatusMethodNotAllowed,
			expectedContentType: "application/json",
			shouldReturnJSON:    true,
		},
		{
			name:                "application/json accept header returns 405 JSON",
			acceptHeader:        "application/json",
			expectedStatusCode:  http.StatusMethodNotAllowed,
			expectedContentType: "application/json",
			shouldReturnJSON:    true,
		},
		{
			name:                "text/html accept header delegates to metadata service",
			acceptHeader:        "text/html",
			expectedStatusCode:  0, // We won't check status for HTML since metadata service behavior varies
			expectedContentType: "",
			shouldReturnJSON:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Create a test request
			req := httptest.NewRequest("GET", "/mcp/test-slug", nil)
			req = req.WithContext(ctx)

			if tt.acceptHeader != "" {
				req.Header.Set("Accept", tt.acceptHeader)
			}

			// Add URL param for mcpSlug
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("mcpSlug", "test-slug")
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

			// Create a response recorder
			rr := httptest.NewRecorder()

			handler := oops.MCPErrHandle(testInstance.logger, func(w http.ResponseWriter, r *http.Request) error {
				return testInstance.service.HandleGetServer(w, r, metadataService)
			})
			handler.ServeHTTP(rr, req)

			if tt.shouldReturnJSON {
				assert.Equal(t, tt.expectedStatusCode, rr.Code)
				assert.Equal(t, tt.expectedContentType, rr.Header().Get("Content-Type"))

				var response struct {
					JSONRPC string `json:"jsonrpc"`
					Error   struct {
						Code    oops.MCPCode `json:"code"`
						Message string       `json:"message"`
					} `json:"error"`
				}
				unmarshalErr := json.Unmarshal(rr.Body.Bytes(), &response)
				require.NoError(t, unmarshalErr, "Response should be valid JSON")
				assert.Equal(t, "2.0", response.JSONRPC)
				assert.Equal(t, oops.MCPCodeServerError, response.Error.Code)
				assert.NotEmpty(t, response.Error.Message)
			} else {
				// For HTML responses, we expect delegation to metadata service
				// The key test here is content negotiation - we should NOT return JSON
				assert.NotEqual(t, "application/json", rr.Header().Get("Content-Type"))
			}
		})
	}
}

// signedOutBrowserGet opens a bare MCP URL signed out, for a server with the
// given visibility.
func signedOutBrowserGet(t *testing.T, visibility string) (*httptest.ResponseRecorder, string) {
	t.Helper()
	ctx, ti := newTestMCPService(t)

	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	testenv.SetHostedMCP(t, ctx, ti.conn, toolset.ProjectID, toolset.ID, testenv.HostedMCP{Visibility: visibility})
	mcpSlug := toolset.McpSlug.String

	req := httptest.NewRequest(http.MethodGet, "/mcp/"+mcpSlug+"?tags=read", nil)
	req.Header.Set("Accept", "text/html")
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(context.Background(), chi.RouteCtxKey, rctx))

	rr := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleGetServer(rr, req, newInstallPageService(t, ti)))
	return rr, mcpSlug
}

func TestHandleGetServer_SignedOutBrowserSeesPublicInstallPage(t *testing.T) {
	t.Parallel()
	rr, mcpSlug := signedOutBrowserGet(t, "public")
	require.Equal(t, http.StatusOK, rr.Code)
	require.Contains(t, rr.Body.String(), mcpSlug)
}

// A signed-out browser on a private server's bare MCP URL returns to the
// install page after login.
func TestHandleGetServer_SignedOutBrowserReturnsToInstallPage(t *testing.T) {
	t.Parallel()
	rr, mcpSlug := signedOutBrowserGet(t, "private")

	require.Equal(t, http.StatusFound, rr.Code)
	loginURL, err := url.Parse(rr.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/login", loginURL.Path)
	require.Equal(t, "/mcp/"+mcpSlug+"/install?tags=read", loginURL.Query().Get("redirect"))
}

func newInstallPageService(t *testing.T, ti *testInstance) *mcpmetadata.Service {
	t.Helper()
	return mcpmetadata.NewService(
		ti.logger,
		ti.tracerProvider,
		testenv.NewMeterProvider(t),
		ti.conn,
		ti.sessionManager,
		ti.serverURL,
		ti.siteURL,
		ti.cacheAdapter,
		authz.NewEngine(ti.logger, ti.conn, nil, workos.NewStubClient()),
		ti.audit,
		nil,
	)
}
