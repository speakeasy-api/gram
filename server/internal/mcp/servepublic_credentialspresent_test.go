// Tests for credential presence/absence behavior on public MCP endpoints.
// Each test verifies that requests with missing, invalid, or correct credentials
// are accepted or rejected as expected based on security definitions, OAuth
// configuration, and server visibility (public vs private).
package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ---------------------------------------------------------------------------
// Tests from servepublic_auth_test.go (all except helpers and BatchRequest)
// ---------------------------------------------------------------------------

func TestServePublicAuth_NoSecurityDefs_InitializeSucceeds(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "pub-no-sec-init")

	unauthCtx := context.Background()
	w, err := servePublicHTTP(t, unauthCtx, ti, toolset.McpSlug.String, makeInitializeBody(), "", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestServePublicAuth_WithSecurityDefs_NoCredentials_Returns401(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "pub-sec-no-creds")
	ti.addToolWithSecurity(ctx, t, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	// Initialize without any credentials — should get 401
	unauthCtx := context.Background()
	_, err := servePublicHTTP(t, unauthCtx, ti, toolset.McpSlug.String, makeInitializeBody(), "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unauthorized")
}

func TestServePublicAuth_WithSecurityDefs_ValidMCPHeader_Succeeds(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "pub-sec-valid-hdr")
	envVar := ti.addToolWithSecurity(ctx, t, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	// Send the matching MCP header — env var is TEST_API_KEY, so header is MCP-Test-Api-Key
	_ = envVar
	unauthCtx := context.Background()
	w, err := servePublicHTTP(t, unauthCtx, ti, toolset.McpSlug.String, makeInitializeBody(), "", map[string]string{
		"MCP-Test-Api-Key": "some-secret-value",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestServePublicAuth_WithSecurityDefs_WrongMCPHeader_Returns401(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "pub-sec-wrong-hdr")
	ti.addToolWithSecurity(ctx, t, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	// Send an MCP header that doesn't match any security env var
	unauthCtx := context.Background()
	_, err := servePublicHTTP(t, unauthCtx, ti, toolset.McpSlug.String, makeInitializeBody(), "", map[string]string{
		"MCP-Wrong-Key": "some-value",
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "unauthorized")
}

// TestServePublicAuth_PrivateServer_NoToken_LogsNoError pins AIM-160. An
// unauthenticated POST answered with a 401 challenge is the normal first step
// of the MCP OAuth handshake, so it is a success path and must not log at
// ERROR. The regression this guards against is deferred cleanup promoting an
// expected failure: closing the unread request body through o11y.LogDefer used
// to return io.EOF, which net/http reports for any body a handler leaves
// unconsumed, and that single line accounted for the bulk of gram-server's
// error volume. Asserting on the log level rather than on whether Close was
// called keeps the test tied to the symptom instead of to one implementation.
func TestServePublicAuth_PrivateServer_NoToken_LogsNoError(t *testing.T) {
	t.Parallel()

	logs := &errorLogRecorder{mu: sync.Mutex{}, msgs: nil}
	ctx, ti := newTestMCPServiceWithLogger(t, slog.New(logs))
	toolsetsRepo := toolsets_repo.New(ti.conn)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolsetRow, err := toolsetsRepo.CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Private Auth Log Test MCP",
		Slug:                   "priv-auth-log-test",
		Description:            conv.ToPGText("A private MCP for auth logging tests"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, "priv-auth-log-test", "private", noIssuer())

	// Fixture setup shares the service logger; only the request matters here.
	logs.reset()

	// The body reports io.EOF on Close, the way net/http's does for a request
	// body the handler answered without consuming. Any cleanup that closes it
	// and logs the result is what produced the noise.
	reqBody := makeInitializeBody()
	_, err = servePublicHTTPWithBody(
		t,
		context.Background(),
		ti,
		toolset.McpSlug.String,
		eofOnCloseBody{Reader: bytes.NewReader(reqBody)},
		int64(len(reqBody)),
		"",
		nil,
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "expired or invalid access token")

	require.Empty(t, logs.recorded(), "answering an unauthenticated MCP POST with a 401 challenge must not log at ERROR")
}

func TestServePublicAuth_PrivateServer_NoToken_Returns401(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	toolsetsRepo := toolsets_repo.New(ti.conn)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolsetRow, err := toolsetsRepo.CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Private Auth Test MCP",
		Slug:                   "priv-auth-test",
		Description:            conv.ToPGText("A private MCP for auth testing"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, "priv-auth-test", "private", noIssuer())

	unauthCtx := context.Background()
	_, err = servePublicHTTP(t, unauthCtx, ti, toolset.McpSlug.String, makeInitializeBody(), "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "expired or invalid access token")
}

// ---------------------------------------------------------------------------
// Tests from servepublic_oauth_test.go (selected)
// ---------------------------------------------------------------------------

// TestServePublicOAuth_ExternalNoSecurityDefs_NoToken_Returns401 verifies the
// same behavior for external OAuth servers (ExternalOauthServerID).
func TestServePublicOAuth_ExternalNoSecurityDefs_NoToken_Returns401(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	result := oauthtest.CreateExternalOAuthToolset(t, ctx, ti.conn, authCtx, oauthtest.ExternalOAuthToolsetOpts{
		Slug:     "ext-nosec",
		IsPublic: true,
	})

	mcpSlug := result.McpSlug
	_, err := servePublicHTTP(t, context.Background(), ti, mcpSlug, makeInitializeBody(), "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unauthorized", "should return unauthorized when no token provided for external OAuth server")
}

// TestServePublicOAuth_NoOAuth_NoSecurityDefs_Succeeds verifies that a public
// toolset without OAuth and without security annotations succeeds without any
// credentials (baseline behavior).
func TestServePublicOAuth_NoOAuth_NoSecurityDefs_Succeeds(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "no-oauth-nosec-"+uuid.New().String()[:8])

	mcpSlug := toolset.McpSlug.String
	_, err := servePublicHTTP(t, context.Background(), ti, mcpSlug, makeInitializeBody(), "", nil)
	require.NoError(t, err, "public MCP without OAuth should succeed without credentials")
}

// ---------------------------------------------------------------------------
// Tests flattened from servepublic_test.go subtests
// ---------------------------------------------------------------------------

func TestServePublic_DeniesUnauthenticatedAccessToPrivateMCP(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	toolsetsRepo := toolsets_repo.New(ti.conn)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	// Create a PRIVATE toolset
	toolsetRow, err := toolsetsRepo.CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Private Unauthenticated MCP",
		Slug:                   "private-unauth-mcp",
		Description:            conv.ToPGText("A private MCP not accessible without auth"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
		// McpIsPublic defaults to false
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, "private-unauth-mcp", "private", noIssuer())

	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
	}
	bodyBytes, err := json.Marshal(reqBody)
	require.NoError(t, err)

	mcpSlug := toolset.McpSlug.String
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug, bytes.NewReader(bodyBytes))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	// Use a context WITHOUT any auth
	unauthCtx := context.WithValue(t.Context(), chi.RouteCtxKey, rctx)
	req = req.WithContext(unauthCtx)

	w := httptest.NewRecorder()

	// This should fail - private MCPs require authentication
	err = ti.service.ServePublic(w, req)
	require.Error(t, err, "private MCP should NOT be accessible without authentication")
	require.Contains(t, err.Error(), "expired or invalid access token")
}

func TestServePublic_PrivateWithoutOAuth_InvalidAPIKey_Returns401(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	// Create private toolset WITHOUT OAuth proxy server
	toolsetsRepo := toolsets_repo.New(ti.conn)
	toolsetRow, err := toolsetsRepo.CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Private No-OAuth MCP",
		Slug:                   "private-no-oauth-mcp-" + uuid.New().String()[:8],
		Description:            conv.ToPGText("A private MCP server without OAuth"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, "private-no-oauth-mcp-"+uuid.New().String()[:8], "private", noIssuer())

	mcpSlug := toolset.McpSlug.String
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug, bytes.NewReader(makeInitializeBody()))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer invalid-api-key")

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	reqCtx := context.WithValue(t.Context(), chi.RouteCtxKey, rctx)
	req = req.WithContext(reqCtx)

	w := httptest.NewRecorder()
	err = ti.service.ServePublic(w, req)
	require.Error(t, err)
	require.Contains(t, err.Error(), "expired or invalid access token")

	// WWW-Authenticate should NOT be present when OAuth is not configured
	require.Empty(t, w.Header().Get("WWW-Authenticate"), "WWW-Authenticate header should not be present when OAuth is not configured")
}

func TestServePublic_PrivateWithoutOAuth_BearerTokenFails(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	// Create private toolset WITHOUT OAuth proxy server
	toolsetsRepo := toolsets_repo.New(ti.conn)
	toolsetRow, err := toolsetsRepo.CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Private No-OAuth MCP",
		Slug:                   "private-no-oauth-mcp-" + uuid.New().String()[:8],
		Description:            conv.ToPGText("A private MCP server without OAuth"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, "private-no-oauth-mcp-"+uuid.New().String()[:8], "private", noIssuer())

	mcpSlug := toolset.McpSlug.String
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug, bytes.NewReader(makeInitializeBody()))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer some-random-bearer-token")

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	reqCtx := context.WithValue(t.Context(), chi.RouteCtxKey, rctx)
	req = req.WithContext(reqCtx)

	w := httptest.NewRecorder()
	err = ti.service.ServePublic(w, req)
	require.Error(t, err)
	require.Contains(t, err.Error(), "expired or invalid access token")

	// WWW-Authenticate should NOT be present when OAuth is not configured
	require.Empty(t, w.Header().Get("WWW-Authenticate"), "WWW-Authenticate header should not be present when OAuth is not configured")
}

// ---------------------------------------------------------------------------
// Dual security scheme tests: toolsets with BOTH apiKey AND oauth2 security.
// These exercise the anySchemeSatisfied logic where either credential satisfies.
// ---------------------------------------------------------------------------

// TestServePublic_DualSecurity_NoCredentials_Returns401 verifies that a public
// toolset with both apiKey and oauth2 security returns 401 when no credentials
// are provided.
func TestServePublic_DualSecurity_NoCredentials_Returns401(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "dual-sec-nocreds")
	ti.addToolWithDualSecurity(ctx, t, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	_, err := servePublicHTTP(t, context.Background(), ti, toolset.McpSlug.String, makeInitializeBody(), "", nil)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unauthorized")
}

// TestServePublic_DualSecurity_APIKeyOnly_Succeeds verifies that providing only
// an apiKey header satisfies the security check when both apiKey and oauth2
// schemes are defined — the apiKey scheme alone is sufficient.
func TestServePublic_DualSecurity_APIKeyOnly_Succeeds(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createPublicMCPToolset(t, ctx, ti, authCtx, "dual-sec-apikey")
	ti.addToolWithDualSecurity(ctx, t, toolset.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	w, err := servePublicHTTP(t, context.Background(), ti, toolset.McpSlug.String, makeInitializeBody(), "", map[string]string{
		"MCP-Test-Api-Key": "some-api-key-value",
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, w.Code)
}

func TestServePublic_PrivateWithoutOAuth_IdleRevokedAPIKey_ExplainsTheRevocation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolsetsRepo := toolsets_repo.New(ti.conn)
	slug := "private-idle-key-mcp-" + uuid.New().String()[:8]
	toolsetRow, err := toolsetsRepo.CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "Private Idle Key MCP",
		Slug:                   slug,
		Description:            conv.ToPGText("A private MCP server for the idle key denial"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, slug, "private", noIssuer())

	// A consumer key the idle key revocation job revoked: deleted, with the
	// job's audit entry.
	token, keyHash, keyPrefix, err := auth.GenerateAPIKeyMaterial(auth.APIKeyPrefix("test"))
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            "idle revoked key",
		KeyHash:         keyHash,
		KeyPrefix:       keyPrefix,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)
	_, err = keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: authCtx.ActiveOrganizationID})
	require.NoError(t, err)
	err = audit.NewLogger().LogKeyRevoke(ctx, ti.conn, audit.LogKeyRevokeEvent{
		OrganizationID:   authCtx.ActiveOrganizationID,
		ProjectID:        key.ProjectID,
		Actor:            urn.NewSystemPrincipal(auth.IdleAPIKeyRevokerComponent),
		ActorDisplayName: nil,
		ActorSlug:        nil,
		KeyURN:           urn.NewAPIKey(key.ID),
		KeyName:          key.Name,
		Scopes:           key.Scopes,
		AgentCredential:  nil,
		PolicyGrants:     nil,
	})
	require.NoError(t, err)

	mcpSlug := toolset.McpSlug.String
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug, bytes.NewReader(makeInitializeBody()))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)

	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	err = ti.service.ServePublic(w, req)
	require.Error(t, err)
	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	require.Contains(t, err.Error(), "this API key was revoked automatically on ")
	require.NotContains(t, err.Error(), "expired or invalid access token")
}
