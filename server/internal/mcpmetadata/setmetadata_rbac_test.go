package mcpmetadata_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	keys_repo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/remotemcptest"
	remotemcp_repo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// memberRoleGrants are the grants of the built-in member role: read and
// connect, no write.
func memberRoleGrants() []authz.Grant {
	roleGrants := authz.SystemRoleGrants[authz.SystemRoleMember]
	grants := make([]authz.Grant, 0, len(roleGrants))
	for _, grant := range roleGrants {
		grants = append(grants, authz.NewGrant(authz.Scope(grant.Scope), authz.WildcardResource))
	}
	return grants
}

func requireForbidden(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

// requireNoMetadata asserts, as an admin, that the backend still has no install
// page metadata: a refused save must not write.
func requireNoMetadata(t *testing.T, adminCtx context.Context, ti *testInstance, payload *gen.SetMcpMetadataPayload) {
	t.Helper()

	_, err := ti.service.GetMcpMetadata(adminCtx, &gen.GetMcpMetadataPayload{
		ToolsetSlug: payload.ToolsetSlug,
		McpServerID: payload.McpServerID,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func TestService_SetMcpMetadata_RBAC_ToolsetBackend(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		grants  func(projectID, toolsetID string) []authz.Grant
		allowed bool
	}{
		{
			name: "no grants",
			grants: func(string, string) []authz.Grant {
				return nil
			},
			allowed: false,
		},
		{
			name: "built-in member role",
			grants: func(string, string) []authz.Grant {
				return memberRoleGrants()
			},
			allowed: false,
		},
		{
			name: "mcp:read on the server",
			grants: func(_, toolsetID string) []authz.Grant {
				return []authz.Grant{authz.NewGrant(authz.ScopeMCPRead, toolsetID)}
			},
			allowed: false,
		},
		{
			name: "mcp:write on another server",
			grants: func(string, string) []authz.Grant {
				return []authz.Grant{authz.NewGrant(authz.ScopeMCPWrite, uuid.NewString())}
			},
			allowed: false,
		},
		{
			name: "mcp:write on the server",
			grants: func(_, toolsetID string) []authz.Grant {
				return []authz.Grant{authz.NewGrant(authz.ScopeMCPWrite, toolsetID)}
			},
			allowed: true,
		},
		{
			name: "mcp:write on every server in the project",
			grants: func(projectID, _ string) []authz.Grant {
				return []authz.Grant{authz.NewGrantWithSelector(authz.ScopeMCPWrite, authz.ProjectServersSelector(projectID))}
			},
			allowed: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			adminCtx, ti := newTestMCPMetadataService(t)
			toolset := createTestToolset(t, adminCtx, ti, "rbac-"+uuid.NewString()[:8])

			payload := &gen.SetMcpMetadataPayload{
				ToolsetSlug:             conv.PtrEmpty(types.Slug(toolset.Slug)),
				Instructions:            new("Sign in at the address below."),
				InstallationOverrideURL: new("https://install.example.com/start"),
				EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
					{VariableName: "API_KEY", ProvidedBy: "user"},
				},
			}

			authCtx, ok := contextvalues.GetAuthContext(adminCtx)
			require.True(t, ok)
			require.NotNil(t, authCtx.ProjectID)

			callerCtx := authztest.WithExactGrants(t, adminCtx, tc.grants(authCtx.ProjectID.String(), toolset.ID.String())...)
			result, err := ti.service.SetMcpMetadata(callerCtx, payload)
			if !tc.allowed {
				requireForbidden(t, err)
				requireNoMetadata(t, adminCtx, ti, payload)
				return
			}

			require.NoError(t, err)
			require.NotNil(t, result.InstallationOverrideURL)
			require.Equal(t, "https://install.example.com/start", *result.InstallationOverrideURL)
			require.Len(t, result.EnvironmentConfigs, 1)
		})
	}
}

func TestService_SetMcpMetadata_RBAC_McpServerBackend(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	remoteServer := remotemcptest.SeedServer(t, adminCtx, ti.conn, remotemcp_repo.CreateServerParams{
		ProjectID:     *authCtx.ProjectID,
		TransportType: "streamable-http",
		Url:           "https://upstream.example.com/mcp",
	})
	server, _ := createMcpServerWithEndpoint(t, adminCtx, ti, mcpServerFixtureOptions{
		remoteMcpServerID: uuid.NullUUID{UUID: remoteServer.ID, Valid: true},
	})

	payload := &gen.SetMcpMetadataPayload{
		McpServerID:             new(server.ID.String()),
		InstallationOverrideURL: new("https://install.example.com/start"),
	}

	memberCtx := authztest.WithExactGrants(t, adminCtx, memberRoleGrants()...)
	_, err := ti.service.SetMcpMetadata(memberCtx, payload)
	requireForbidden(t, err)
	requireNoMetadata(t, adminCtx, ti, payload)

	writerCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, server.ID.String()))
	result, err := ti.service.SetMcpMetadata(writerCtx, payload)
	require.NoError(t, err)
	require.NotNil(t, result.InstallationOverrideURL)
	require.Equal(t, "https://install.example.com/start", *result.InstallationOverrideURL)
}

// A toolset-backed server's grants name its toolset, as mcpServers.update
// reads them, so the save by mcp_server_id asks about the toolset id.
func TestService_SetMcpMetadata_RBAC_ToolsetBackedServerUsesToolsetGrant(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	server, _ := createMcpServerWithEndpoint(t, adminCtx, ti, mcpServerFixtureOptions{})
	require.True(t, server.ToolsetID.Valid)
	require.NotEqual(t, server.ID, server.ToolsetID.UUID)

	payload := &gen.SetMcpMetadataPayload{
		McpServerID:  new(server.ID.String()),
		Instructions: new("Sign in at the address below."),
	}

	serverKeyedCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, server.ID.String()))
	_, err := ti.service.SetMcpMetadata(serverKeyedCtx, payload)
	requireForbidden(t, err)

	toolsetKeyedCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, server.ToolsetID.UUID.String()))
	_, err = ti.service.SetMcpMetadata(toolsetKeyedCtx, payload)
	require.NoError(t, err)
}

// The API key scope is enforced by the generated endpoint, not the handler, so
// this drives the endpoint with real keys: a consumer key must not reach the
// save, and a producer key still does.
func TestService_SetMcpMetadata_EndpointRefusesConsumerKey(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	toolset := createTestToolset(t, adminCtx, ti, "key-scope-"+uuid.NewString()[:8])

	makeKey := func(scope string) string {
		key := "gram_local_" + uuid.NewString()
		hash, err := auth.GetAPIKeyHash(key)
		require.NoError(t, err)
		_, err = keys_repo.New(ti.conn).CreateAPIKey(adminCtx, keys_repo.CreateAPIKeyParams{
			OrganizationID:  authCtx.ActiveOrganizationID,
			ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
			CreatedByUserID: authCtx.UserID,
			Name:            scope + "-" + uuid.NewString()[:8],
			KeyPrefix:       key[:16],
			KeyHash:         hash,
			Scopes:          []string{scope},
		})
		require.NoError(t, err)
		return key
	}

	endpoint := gen.NewSetMcpMetadataEndpoint(ti.service, ti.service.APIKeyAuth)
	payload := func(key string) *gen.SetMcpMetadataPayload {
		return &gen.SetMcpMetadataPayload{
			ApikeyToken:             &key,
			ProjectSlugInput:        authCtx.ProjectSlug,
			ToolsetSlug:             conv.PtrEmpty(types.Slug(toolset.Slug)),
			InstallationOverrideURL: new("https://install.example.com/start"),
		}
	}

	_, err := endpoint(t.Context(), payload(makeKey("consumer")))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	// The key scheme refuses with forbidden; the endpoint then tries the
	// session scheme, which has no token and answers unauthorized.
	require.Contains(t, []oops.Code{oops.CodeForbidden, oops.CodeUnauthorized}, oopsErr.Code)
	requireNoMetadata(t, adminCtx, ti, payload(""))

	result, err := endpoint(t.Context(), payload(makeKey("producer")))
	require.NoError(t, err)
	metadata, ok := result.(*types.McpMetadata)
	require.True(t, ok)
	require.NotNil(t, metadata.InstallationOverrideURL)
	require.Equal(t, "https://install.example.com/start", *metadata.InstallationOverrideURL)
}
