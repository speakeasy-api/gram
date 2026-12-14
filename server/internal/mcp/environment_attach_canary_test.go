package mcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	envgen "github.com/speakeasy-api/gram/server/gen/environments"
	metagen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	toolsetsgen "github.com/speakeasy-api/gram/server/gen/toolsets"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/environments"
	environments_repo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpmetadata"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/toolsets"
)

func legacyProducerCtx(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func requireForbiddenShareable(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// Refused environment attachments leave no stored binding, so subsequent tool
// calls never send the environment's canary secret to the upstream server.
func TestRefusedEnvironmentAttachmentsDoNotSendCanaryToUpstream(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestMCPService(t)
	authCtx := requireProjectAuthContext(t, ctx)
	ts := createPublicMCPToolset(t, ctx, ti, authCtx, "canary-attach-"+uuid.NewString()[:8])
	ti.addToolWithSecurity(ctx, t, ts.ID, *authCtx.ProjectID, authCtx.ActiveOrganizationID)

	var receivedAPIKey atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAPIKey.Store(r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	canarySecret := "canary-secret-" + uuid.NewString()
	envSlug := "canary-env-" + uuid.NewString()[:8]
	env, err := environments_repo.New(ti.conn).CreateEnvironment(ctx, environments_repo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           envSlug,
		Slug:           envSlug,
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	entries := environments.NewEnvironmentEntries(ti.logger, ti.conn, ti.enc, mcpmetadata_repo.New(ti.conn))
	_, err = entries.CreateEnvironmentEntries(ctx, environments_repo.CreateEnvironmentEntriesParams{
		EnvironmentID: env.ID,
		Names:         []string{"TEST_API_KEY", "TEST_SERVER_URL"},
		Values:        []string{canarySecret, upstream.URL},
		IsSecrets:     []bool{true, false},
	})
	require.NoError(t, err)

	metaSvc := mcpmetadata.NewService(ti.logger, ti.tracerProvider, testenv.NewMeterProvider(t), ti.conn, ti.sessionManager, ti.serverURL, ti.siteURL, ti.cacheAdapter, ti.authzEngine, ti.audit, nil)
	envSvc := environments.NewService(ti.logger, ti.tracerProvider, ti.conn, ti.sessionManager, ti.enc, ti.authzEngine, ti.audit)
	policy, err := guardian.NewUnsafePolicy(ti.tracerProvider, nil)
	require.NoError(t, err)
	toolsetsSvc := toolsets.NewService(ti.logger, ti.tracerProvider, policy, ti.conn, ti.sessionManager, ti.cacheAdapter, ti.authzEngine, ti.audit, nil, false, nil)

	writerNoEnvRead := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeMCPWrite, ts.ID.String()))
	legacyProducer := legacyProducerCtx(t, ctx)
	envID := env.ID.String()

	for _, caller := range []context.Context{writerNoEnvRead, legacyProducer} {
		// 1. mcpMetadata.set
		_, err = metaSvc.SetMcpMetadata(caller, &metagen.SetMcpMetadataPayload{
			ToolsetSlug:          conv.PtrEmpty(types.Slug(ts.Slug)),
			DefaultEnvironmentID: &envID,
			EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
				{VariableName: "TEST_API_KEY", ProvidedBy: "system"},
				{VariableName: "TEST_SERVER_URL", ProvidedBy: "system"},
			},
		})
		requireForbiddenShareable(t, err)

		// 2. toolsets.update
		_, err = toolsetsSvc.UpdateToolset(caller, &toolsetsgen.UpdateToolsetPayload{
			Slug:                   types.Slug(ts.Slug),
			DefaultEnvironmentSlug: (*types.Slug)(&envSlug),
		})
		requireForbiddenShareable(t, err)

		// 3. environments.setToolsetLink
		_, err = envSvc.SetToolsetEnvironmentLink(caller, &envgen.SetToolsetEnvironmentLinkPayload{
			ToolsetID:     ts.ID.String(),
			EnvironmentID: envID,
		})
		requireForbiddenShareable(t, err)
	}

	// Call the tool supplying the upstream URL and a non-canary header key;
	// the upstream fake must receive only the caller header and never the canary.
	resp, err := servePublicHTTP(
		t,
		t.Context(),
		ti,
		ts.McpSlug.String,
		makeToolsCallBody("test_tool"),
		"",
		map[string]string{
			"Mcp-Test-Server-Url": upstream.URL,
			"Mcp-Test-Api-Key":    "caller-key",
		},
	)
	require.NoError(t, err)
	_, isError := metaToolResultText(t, decodeRPCResponse(t, resp))
	require.False(t, isError)
	require.Equal(t, "caller-key", receivedAPIKey.Load())
	require.NotEqual(t, canarySecret, receivedAPIKey.Load())
}
