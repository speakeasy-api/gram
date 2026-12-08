package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// A private MCP called with a revoked key answers with why the key stopped
// working, not the generic "expired or invalid access token".
func TestServePublic_RevokedKeyOnPrivateMCPSaysRevoked(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	mcpSlug := privateMCPForDeadKey(t, ctx, ti, "private-revoked-key-mcp")
	rawKey, key := createMCPKey(t, ctx, ti, "revoked-mcp-key")
	_, err := keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: key.OrganizationID})
	require.NoError(t, err)

	err = callPrivateMCP(t, ti, mcpSlug, rawKey)
	require.Error(t, err)
	require.Contains(t, err.Error(), "api key has been revoked; create a new key in the dashboard")
}

// A key the idle key revocation job revoked keeps its specific reason through
// every MCP authentication strategy instead of the plain "revoked" message.
func TestServePublic_IdleRevokedKeyOnPrivateMCPSaysWhy(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	mcpSlug := privateMCPForDeadKey(t, ctx, ti, "private-idle-key-mcp")
	rawKey, key := createMCPKey(t, ctx, ti, "idle-mcp-key")
	_, err := keysrepo.New(ti.conn).DeleteAPIKey(ctx, keysrepo.DeleteAPIKeyParams{ID: key.ID, OrganizationID: key.OrganizationID})
	require.NoError(t, err)
	require.NoError(t, audit.NewLogger().LogKeyRevoke(ctx, ti.conn, audit.LogKeyRevokeEvent{
		OrganizationID:   key.OrganizationID,
		ProjectID:        key.ProjectID,
		Actor:            urn.NewSystemPrincipal(auth.IdleAPIKeyRevokerComponent),
		ActorDisplayName: nil,
		ActorSlug:        nil,
		KeyURN:           urn.NewAPIKey(key.ID),
		KeyName:          key.Name,
		Scopes:           key.Scopes,
		AgentCredential:  nil,
		PolicyGrants:     nil,
	}))

	err = callPrivateMCP(t, ti, mcpSlug, rawKey)
	require.Error(t, err)
	require.ErrorIs(t, err, auth.ErrIdleAPIKeyRevoked)
	require.Contains(t, err.Error(), "this API key was revoked automatically on ")
	require.Contains(t, err.Error(), "because it was not used for 30 days")
	require.NotContains(t, err.Error(), "api key has been revoked; create a new key in the dashboard")
}

// An expired key says it expired rather than the generic MCP denial.
func TestServePublic_ExpiredKeyOnPrivateMCPSaysExpired(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	mcpSlug := privateMCPForDeadKey(t, ctx, ti, "private-expired-key-mcp")
	rawKey, key := createMCPKey(t, ctx, ti, "expired-mcp-key")
	require.NoError(t, testrepo.New(ti.conn).ExpireAPIKeyFixture(ctx, testrepo.ExpireAPIKeyFixtureParams{ID: key.ID, OrganizationID: key.OrganizationID}))

	err := callPrivateMCP(t, ti, mcpSlug, rawKey)
	require.Error(t, err)
	require.Contains(t, err.Error(), "api key has expired; create a new key in the dashboard")
}

func privateMCPForDeadKey(t *testing.T, ctx context.Context, ti *testInstance, slug string) string {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolsetRow, err := toolsets_repo.New(ti.conn).CreateToolset(ctx, toolsets_repo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   slug,
		Slug:                   slug,
		Description:            conv.ToPGText("A private MCP called with a key that no longer works"),
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	toolset := hostToolset(t, ctx, ti, toolsetRow, slug, "private", noIssuer())
	return toolset.McpSlug.String
}

func createMCPKey(t *testing.T, ctx context.Context, ti *testInstance, name string) (string, keysrepo.ApiKey) {
	t.Helper()
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	rawKey := "gram_local_" + uuid.NewString()
	keyHash, err := auth.GetAPIKeyHash(rawKey)
	require.NoError(t, err)
	key, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
		OrganizationID:  authCtx.ActiveOrganizationID,
		ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		CreatedByUserID: authCtx.UserID,
		Name:            name,
		KeyPrefix:       rawKey[:16],
		KeyHash:         keyHash,
		Scopes:          []string{"consumer"},
	})
	require.NoError(t, err)
	return rawKey, key
}

func callPrivateMCP(t *testing.T, ti *testInstance, mcpSlug string, rawKey string) error {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+mcpSlug, bytes.NewReader(body))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rawKey)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", mcpSlug)
	req = req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))

	return ti.service.ServePublic(httptest.NewRecorder(), req)
}
