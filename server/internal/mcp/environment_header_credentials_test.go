package mcp_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	keys_gen "github.com/speakeasy-api/gram/server/gen/keys"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/keys"
)

func TestServePublic_EnvironmentHeader_LegacyAPIKeyScopesRestrictedToAttachedEnvironment(t *testing.T) {
	t.Parallel()

	for _, scope := range []string{"consumer", "chat", "producer"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestMCPServiceWithoutTemporal(t)
			fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
			callBody := makeToolsCallBody("test_tool")

			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			projectID := authCtx.ProjectID.String()
			keysService := keys.NewService(ti.logger, ti.tracerProvider, ti.conn, ti.sessionManager, "local", ti.authzEngine, ti.audit)
			key, err := keysService.CreateKey(ctx, &keys_gen.CreateKeyPayload{
				Name:      "env-header-" + scope + "-" + uuid.NewString()[:8],
				Scopes:    []string{scope},
				ProjectID: &projectID,
			})
			require.NoError(t, err)
			apiKey := *key.Key

			// The toolset's attached default environment is selectable.
			resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
				"Authorization":    "Bearer " + apiKey,
				"Gram-Environment": fx.stagingEnv.Slug,
			})
			require.Equal(t, http.StatusOK, resp.Code, "body=%s", resp.Body.String())
			require.Equal(t, []string{fx.stagingValue}, fx.upstream.takeKeys())

			// An unattached environment and an unknown slug receive the same refusal.
			deniedExisting := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
				"Authorization":    "Bearer " + apiKey,
				"Gram-Environment": fx.prodEnv.Slug,
			})
			deniedMissing := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
				"Authorization":    "Bearer " + apiKey,
				"Gram-Environment": "missing-env-" + uuid.NewString()[:8],
			})
			require.Equal(t, http.StatusForbidden, deniedExisting.Code, "body=%s", deniedExisting.Body.String())
			require.Equal(t, deniedExisting.Code, deniedMissing.Code)
			require.Equal(t, deniedExisting.Body.String(), deniedMissing.Body.String())
			require.Empty(t, fx.upstream.takeKeys())
		})
	}
}

func TestServePublic_EnvironmentHeader_AnonymousPublicCallerIgnoresHeader(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "public", noIssuer())

	// An unauthenticated caller on a public server receives no environment values, whatever the header selects,
	// so the tool's security inputs stay unsatisfied and nothing reaches the upstream.
	for _, selected := range []string{fx.stagingEnv.Slug, fx.prodEnv.Slug, "missing-env-" + uuid.NewString()[:8]} {
		resp := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeToolsCallBody("test_tool"), map[string]string{
			"Gram-Environment": selected,
		})
		require.Equal(t, http.StatusUnauthorized, resp.Code, "body=%s", resp.Body.String())
		require.Empty(t, fx.upstream.takeKeys())
	}
}

func TestServePublic_EnvironmentHeader_ToolsetLinkedEnvironmentIsAttached(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPServiceWithoutTemporal(t)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
	apiKey := ti.createTestAPIKey(ctx, t)
	callBody := makeToolsCallBody("test_tool")

	_, err := environmentsrepo.New(ti.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
		ToolsetID:     fx.toolset.ID,
		ProjectID:     fx.toolset.ProjectID,
		EnvironmentID: fx.otherEnv.ID,
	})
	require.NoError(t, err)

	// The environment linked to the serving toolset is selectable without environment:read.
	linked := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.otherEnv.Slug,
	})
	require.Equal(t, http.StatusOK, linked.Code, "body=%s", linked.Body.String())
	require.Equal(t, []string{fx.otherValue}, fx.upstream.takeKeys())

	// Environments outside the attached set stay refused.
	denied := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, callBody, map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusForbidden, denied.Code, "body=%s", denied.Body.String())
	require.Empty(t, fx.upstream.takeKeys())
}
