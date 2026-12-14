package mcpmetadata_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_metadata"
	"github.com/speakeasy-api/gram/server/gen/types"
	assistants_repo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/environments"
	environments_repo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	keys_repo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	mcpmetadata_repo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpservers_repo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/networkaccess"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	toolsets_repo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func requireForbiddenErr(t *testing.T, err error) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeForbidden, oopsErr.Code)
}

func requireNoMetadataStored(t *testing.T, adminCtx context.Context, ti *testInstance, payload *gen.SetMcpMetadataPayload) {
	t.Helper()

	_, err := ti.service.GetMcpMetadata(adminCtx, &gen.GetMcpMetadataPayload{
		ToolsetSlug:      payload.ToolsetSlug,
		McpServerID:      payload.McpServerID,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeNotFound, oopsErr.Code)
}

func asLegacyProducerKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

func seedEnvironmentWithCanary(t *testing.T, ctx context.Context, ti *testInstance, slug string, varName string, canary string) environments_repo.Environment {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	env, err := environments_repo.New(ti.conn).CreateEnvironment(ctx, environments_repo.CreateEnvironmentParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		ProjectID:      *authCtx.ProjectID,
		Name:           slug,
		Slug:           slug,
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	enc := testenv.NewEncryptionClient(t)
	entries := environments.NewEnvironmentEntries(testenv.NewLogger(t), ti.conn, enc, mcpmetadata_repo.New(ti.conn))
	_, err = entries.CreateEnvironmentEntries(ctx, environments_repo.CreateEnvironmentEntriesParams{
		EnvironmentID: env.ID,
		Names:         []string{varName},
		Values:        []string{canary},
		IsSecrets:     []bool{true},
	})
	require.NoError(t, err)
	return env
}

func TestSetMcpMetadata_EnvironmentAttachmentAuthorization(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "env-attach-"+uuid.NewString()[:8])
	canary := "canary-secret-" + uuid.NewString()
	env := seedEnvironmentWithCanary(t, adminCtx, ti, "secret-env-"+uuid.NewString()[:8], "API_TOKEN", canary)
	envID := env.ID.String()

	payload := &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &envID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_TOKEN", ProvidedBy: "system"},
		},
	}

	// Caller with mcp:write on the toolset but no environment:read must be refused.
	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
	_, err := ti.service.SetMcpMetadata(writerOnlyCtx, payload)
	requireForbiddenErr(t, err)
	requireNoMetadataStored(t, adminCtx, ti, payload)

	// Caller with environment:read but no mcp:write must be refused.
	envReaderOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeEnvironmentRead, envID))
	_, err = ti.service.SetMcpMetadata(envReaderOnlyCtx, payload)
	requireForbiddenErr(t, err)
	requireNoMetadataStored(t, adminCtx, ti, payload)

	// Legacy producer API key must be refused when attaching an environment.
	_, err = ti.service.SetMcpMetadata(asLegacyProducerKey(t, adminCtx), payload)
	requireForbiddenErr(t, err)
	requireNoMetadataStored(t, adminCtx, ti, payload)

	// Attached runtime environment must not expose the canary after refused writes.
	entries := environments.NewEnvironmentEntries(testenv.NewLogger(t), ti.conn, testenv.NewEncryptionClient(t), mcpmetadata_repo.New(ti.conn))
	loaded, err := entries.LoadMCPAttachedEnvironment(adminCtx, *authCtx.ProjectID, toolset.ID)
	require.NoError(t, err)
	require.NotContains(t, loaded, "API_TOKEN")

	// Caller with both mcp:write on the toolset and environment:read on the environment succeeds.
	allowedCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, envID),
	)
	result, err := ti.service.SetMcpMetadata(allowedCtx, payload)
	require.NoError(t, err)
	require.NotNil(t, result.DefaultEnvironmentID)
	require.Equal(t, envID, *result.DefaultEnvironmentID)
}

func TestSetMcpMetadata_EndpointRefusesConsumerAndLegacyProducerAttachment(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)
	require.NotNil(t, authCtx.ProjectSlug)

	toolset := createTestToolset(t, adminCtx, ti, "endpoint-env-"+uuid.NewString()[:8])
	env := seedEnvironmentWithCanary(t, adminCtx, ti, "endpoint-env-"+uuid.NewString()[:8], "API_TOKEN", "canary-val")
	envID := env.ID.String()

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
	payloadForKey := func(key string) *gen.SetMcpMetadataPayload {
		return &gen.SetMcpMetadataPayload{
			ApikeyToken:          &key,
			ProjectSlugInput:     authCtx.ProjectSlug,
			ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
			DefaultEnvironmentID: &envID,
			EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
				{VariableName: "API_TOKEN", ProvidedBy: "system"},
			},
		}
	}

	// Consumer API key is refused at the endpoint.
	_, err := endpoint(t.Context(), payloadForKey(makeKey("consumer")))
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Contains(t, []oops.Code{oops.CodeForbidden, oops.CodeUnauthorized}, oopsErr.Code)
	requireNoMetadataStored(t, adminCtx, ti, payloadForKey(""))

	// Legacy producer API key is refused when attaching an environment.
	_, err = endpoint(t.Context(), payloadForKey(makeKey("producer")))
	requireForbiddenErr(t, err)
	requireNoMetadataStored(t, adminCtx, ti, payloadForKey(""))
}

func TestSetMcpMetadata_SystemVariableOnExistingEnvironmentRequiresEnvironmentRead(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "existing-env-ts-"+uuid.NewString()[:8])

	env := seedEnvironmentWithCanary(t, adminCtx, ti, "existing-env-"+uuid.NewString()[:8], "ADMIN_SECRET", "top-secret")
	envID := env.ID.String()

	// Admin attaches the environment with no system variables configured yet.
	_, err := ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &envID,
		EnvironmentConfigs:   []*types.McpEnvironmentConfigInput{},
	})
	require.NoError(t, err)

	// A caller with mcp:write on the toolset but no environment:read tries to add
	// a system variable via mcp_server_id (which preserves existing DefaultEnvironmentID).
	serverID := toolset.ID.String()
	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
	_, err = ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		McpServerID: &serverID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "ADMIN_SECRET", ProvidedBy: "system"},
		},
	})
	requireForbiddenErr(t, err)

	// Legacy producer key trying the same via mcp_server_id must also be refused.
	_, err = ti.service.SetMcpMetadata(asLegacyProducerKey(t, adminCtx), &gen.SetMcpMetadataPayload{
		McpServerID: &serverID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "ADMIN_SECRET", ProvidedBy: "system"},
		},
	})
	requireForbiddenErr(t, err)
}

func TestSetMcpMetadata_BrandingUpdatePreservesDefaultEnvironmentAndFiltering(t *testing.T) {
	t.Parallel()

	// Branding-only edits via both toolset_slug and mcp_server_id preserve
	// default_environment_id and existing variable-filtering configs.
	for _, keyKind := range []string{"toolset_slug", "mcp_server_id"} {
		t.Run(keyKind, func(t *testing.T) {
			t.Parallel()

			adminCtx, ti := newTestMCPMetadataService(t)
			authCtx, ok := contextvalues.GetAuthContext(adminCtx)
			require.True(t, ok)
			require.NotNil(t, authCtx.ProjectID)

			toolset := createTestToolset(t, adminCtx, ti, "branding-preserve-"+uuid.NewString()[:8])
			env := seedEnvironmentWithCanary(t, adminCtx, ti, "branding-env-"+uuid.NewString()[:8], "API_TOKEN", "canary-val")
			envID := env.ID.String()

			_, err := ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
				ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
				DefaultEnvironmentID: &envID,
				EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
					{VariableName: "API_TOKEN", ProvidedBy: "user"},
				},
			})
			require.NoError(t, err)

			writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
			payload := &gen.SetMcpMetadataPayload{Instructions: new("branding via " + keyKind)}
			if keyKind == "toolset_slug" {
				payload.ToolsetSlug = conv.PtrEmpty(types.Slug(toolset.Slug))
			} else {
				serverID := toolset.ID.String()
				payload.McpServerID = &serverID
			}

			updated, updateErr := ti.service.SetMcpMetadata(writerOnlyCtx, payload)
			require.NoError(t, updateErr)
			require.NotNil(t, updated.DefaultEnvironmentID)
			require.Equal(t, envID, *updated.DefaultEnvironmentID)
			require.Len(t, updated.EnvironmentConfigs, 1)
			require.Equal(t, "API_TOKEN", updated.EnvironmentConfigs[0].VariableName)
			require.Equal(t, "user", updated.EnvironmentConfigs[0].ProvidedBy)
		})
	}
}

func TestSetMcpMetadata_DetachDefaultEnvironmentRequiresAuthorization(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "detach-authz-"+uuid.NewString()[:8])
	env := seedEnvironmentWithCanary(t, adminCtx, ti, "detach-env-"+uuid.NewString()[:8], "API_TOKEN", "canary-val")
	envID := env.ID.String()

	_, err := ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &envID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_TOKEN", ProvidedBy: "none"},
		},
	})
	require.NoError(t, err)

	detachPayload := &gen.SetMcpMetadataPayload{
		ToolsetSlug:        conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{},
	}

	// mcp:write without environment:read is refused from detaching the default environment.
	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
	_, err = ti.service.SetMcpMetadata(writerOnlyCtx, detachPayload)
	requireForbiddenErr(t, err)

	// Legacy producer key is refused from detaching the default environment.
	_, err = ti.service.SetMcpMetadata(asLegacyProducerKey(t, adminCtx), detachPayload)
	requireForbiddenErr(t, err)

	// Verify default_environment_id is intact after refused detaches.
	current, err := ti.service.GetMcpMetadata(adminCtx, &gen.GetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
	})
	require.NoError(t, err)
	require.NotNil(t, current.Metadata.DefaultEnvironmentID)
	require.Equal(t, envID, *current.Metadata.DefaultEnvironmentID)

	// With both mcp:write and environment:read, detach succeeds.
	allowedCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, envID),
	)
	detached, err := ti.service.SetMcpMetadata(allowedCtx, detachPayload)
	require.NoError(t, err)
	require.Nil(t, detached.DefaultEnvironmentID)
}

func TestSetMcpMetadata_SystemVariableRequiresReadOnLinkedToolsetAndSourceEnvironments(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "linked-sys-"+uuid.NewString()[:8])
	sourceSlug := "linked-src-" + uuid.NewString()[:8]
	toolURN, err := urn.ParseTool("tools:http:" + sourceSlug + ":get_item")
	require.NoError(t, err)
	_, err = toolsets_repo.New(ti.conn).CreateToolsetVersion(adminCtx, toolsets_repo.CreateToolsetVersionParams{
		ToolsetID:     toolset.ID,
		Version:       1,
		ToolUrns:      []urn.Tool{toolURN},
		ResourceUrns:  []urn.Resource{},
		PredecessorID: uuid.NullUUID{},
	})
	require.NoError(t, err)

	readableEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "readable-env-"+uuid.NewString()[:8], "PUBLIC_FLAG", "yes")
	toolsetSecretEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "ts-secret-env-"+uuid.NewString()[:8], "TOOLSET_SECRET", "canary-ts")
	sourceSecretEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "src-secret-env-"+uuid.NewString()[:8], "SOURCE_SECRET", "canary-src")

	envRepo := environments_repo.New(ti.conn)
	_, err = envRepo.SetToolsetEnvironment(adminCtx, environments_repo.SetToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: toolsetSecretEnv.ID,
	})
	require.NoError(t, err)

	readableEnvID := readableEnv.ID.String()
	// Caller can write the MCP server and read readableEnv, but cannot read toolsetSecretEnv.
	partialCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, readableEnvID),
	)

	_, err = ti.service.SetMcpMetadata(partialCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &readableEnvID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "TOOLSET_SECRET", ProvidedBy: "system"},
		},
	})
	requireForbiddenErr(t, err)

	// Link a source environment for the toolset's source; caller can read readableEnv and
	// toolsetSecretEnv, but cannot read sourceSecretEnv.
	_, err = envRepo.SetSourceEnvironment(adminCtx, environments_repo.SetSourceEnvironmentParams{
		SourceKind:    "http",
		SourceSlug:    sourceSlug,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: sourceSecretEnv.ID,
	})
	require.NoError(t, err)

	missingSourceReadCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, readableEnvID),
		authz.NewGrant(authz.ScopeEnvironmentRead, toolsetSecretEnv.ID.String()),
	)
	_, err = ti.service.SetMcpMetadata(missingSourceReadCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &readableEnvID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "SOURCE_SECRET", ProvidedBy: "system"},
		},
	})
	requireForbiddenErr(t, err)

	// With read grants on all supplying environments, the save succeeds.
	fullCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, readableEnvID),
		authz.NewGrant(authz.ScopeEnvironmentRead, toolsetSecretEnv.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, sourceSecretEnv.ID.String()),
	)
	saved, err := ti.service.SetMcpMetadata(fullCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &readableEnvID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "SOURCE_SECRET", ProvidedBy: "system"},
		},
	})
	require.NoError(t, err)
	require.NotNil(t, saved.DefaultEnvironmentID)
	require.Equal(t, readableEnvID, *saved.DefaultEnvironmentID)

	// Detaching the default environment while a linked toolset/source environment
	// exists requires read access on those linked environments too.
	_, err = ti.service.SetMcpMetadata(missingSourceReadCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:        conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{},
	})
	requireForbiddenErr(t, err)
}

func TestSetMcpMetadata_VariablePolicyChangeAndDefaultReplacementRequireLinkedRead(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "policy-and-replace-"+uuid.NewString()[:8])
	linkedEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "linked-only-"+uuid.NewString()[:8], "LINKED_VAR", "canary")
	_, err := environments_repo.New(ti.conn).SetToolsetEnvironment(adminCtx, environments_repo.SetToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: linkedEnv.ID,
	})
	require.NoError(t, err)

	// Admin seeds an initial user-provided variable with no default environment.
	_, err = ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "LINKED_VAR", ProvidedBy: "user"},
		},
	})
	require.NoError(t, err)

	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))

	// Updating only header_display_name while keeping the same variable policy
	// succeeds without environment:read on the linked environment.
	saved, err := ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "LINKED_VAR", ProvidedBy: "user", HeaderDisplayName: new("X-Linked-Var")},
		},
	})
	require.NoError(t, err)
	require.Nil(t, saved.DefaultEnvironmentID)
	require.Len(t, saved.EnvironmentConfigs, 1)

	// Changing the variable policy without a default environment (promoting linked
	// credentials over caller headers) requires environment:read on the linked environment.
	_, err = ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "LINKED_VAR", ProvidedBy: "system"},
		},
	})
	requireForbiddenErr(t, err)

	// Admin attaches envA with a system variable; replacing default_environment_id
	// with envB while omitting environment_configs retains the system variable and
	// requires environment:read on the linked environment as well as envB.
	envA := seedEnvironmentWithCanary(t, adminCtx, ti, "replace-a-"+uuid.NewString()[:8], "LINKED_VAR", "val-a")
	envB := seedEnvironmentWithCanary(t, adminCtx, ti, "replace-b-"+uuid.NewString()[:8], "OTHER_VAR", "val-b")
	envAID := envA.ID.String()
	envBID := envB.ID.String()

	_, err = ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &envAID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "LINKED_VAR", ProvidedBy: "system"},
		},
	})
	require.NoError(t, err)

	readEnvBOnlyCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, envBID),
	)
	_, err = ti.service.SetMcpMetadata(readEnvBOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &envBID,
	})
	requireForbiddenErr(t, err)
}

func TestSetMcpMetadata_RejectsVariableNamesThatDifferOnlyInCase(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, adminCtx, ti, "case-dup-"+uuid.NewString()[:8])

	payload := &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_TOKEN", ProvidedBy: "user"},
			{VariableName: "api_token", ProvidedBy: "system"},
		},
	}
	_, err := ti.service.SetMcpMetadata(adminCtx, payload)
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	requireNoMetadataStored(t, adminCtx, ti, payload)
}

func TestSetMcpMetadata_VariableNameSpellingChangeRequiresLinkedRead(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "spelling-"+uuid.NewString()[:8])
	linkedEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "linked-spelling-"+uuid.NewString()[:8], "API_TOKEN", "linked-canary")
	_, err := environments_repo.New(ti.conn).SetToolsetEnvironment(adminCtx, environments_repo.SetToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: linkedEnv.ID,
	})
	require.NoError(t, err)

	defaultEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "default-spelling-"+uuid.NewString()[:8], "API_TOKEN", "default-value")
	defaultEnvID := defaultEnv.ID.String()
	_, err = ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &defaultEnvID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "API_TOKEN", ProvidedBy: "system"},
		},
	})
	require.NoError(t, err)

	// The attached-default loader matches names exactly, so a spelling-only
	// change drops the default's value and leaves the linked environment's value
	// as the one a hosted call receives.
	writerCtx := authztest.WithExactGrants(
		t,
		adminCtx,
		authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
		authz.NewGrant(authz.ScopeEnvironmentRead, defaultEnvID),
	)
	_, err = ti.service.SetMcpMetadata(writerCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          conv.PtrEmpty(types.Slug(toolset.Slug)),
		DefaultEnvironmentID: &defaultEnvID,
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "api_token", ProvidedBy: "system"},
		},
	})
	requireForbiddenErr(t, err)

	stored, err := ti.service.GetMcpMetadata(adminCtx, &gen.GetMcpMetadataPayload{
		ToolsetSlug:      conv.PtrEmpty(types.Slug(toolset.Slug)),
		McpServerID:      nil,
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.NotNil(t, stored.Metadata)
	names := make([]string, 0, len(stored.Metadata.EnvironmentConfigs))
	for _, cfg := range stored.Metadata.EnvironmentConfigs {
		names = append(names, cfg.VariableName)
	}
	require.Equal(t, []string{"API_TOKEN"}, names)
}

func TestSetMcpMetadata_NoneAndSystemWithoutDefaultSkipLinkedRead(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	authCtx, ok := contextvalues.GetAuthContext(adminCtx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset := createTestToolset(t, adminCtx, ti, "none-system-"+uuid.NewString()[:8])
	linkedEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "linked-none-"+uuid.NewString()[:8], "LINKED_VAR", "canary")
	_, err := environments_repo.New(ti.conn).SetToolsetEnvironment(adminCtx, environments_repo.SetToolsetEnvironmentParams{
		ToolsetID:     toolset.ID,
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: linkedEnv.ID,
	})
	require.NoError(t, err)

	_, err = ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "LINKED_VAR", ProvidedBy: "none"},
		},
	})
	require.NoError(t, err)

	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
	for _, providedBy := range []string{"system", "none"} {
		saved, err := ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
			ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
			EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
				{VariableName: "LINKED_VAR", ProvidedBy: providedBy},
			},
		})
		require.NoError(t, err, providedBy)
		require.Nil(t, saved.DefaultEnvironmentID)
		require.Len(t, saved.EnvironmentConfigs, 1)
		require.Equal(t, providedBy, saved.EnvironmentConfigs[0].ProvidedBy)
	}

	// Switching to a caller-supplied provider changes header eligibility and
	// keeps the linked-environment check.
	_, err = ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug: conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{
			{VariableName: "LINKED_VAR", ProvidedBy: "user"},
		},
	})
	requireForbiddenErr(t, err)
}

func TestSetMcpMetadata_PolicyChangeRequiresReadOnServingEnvironments(t *testing.T) {
	t.Parallel()

	// Each case makes one environment reachable by hosted calls to the toolset.
	cases := map[string]func(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, env environments_repo.Environment){
		"toolset default environment": func(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, env environments_repo.Environment) {
			t.Helper()
			setToolsetDefaultEnvironment(t, ctx, ti, toolset, env.Slug)
		},
		"environment on a server fronting the toolset": func(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, env environments_repo.Environment) {
			t.Helper()
			createFrontingServer(t, ctx, ti, toolset, uuid.NullUUID{UUID: env.ID, Valid: true})
		},
		"environment an assistant binds to the server": func(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, env environments_repo.Environment) {
			t.Helper()
			assistantID := createTestAssistant(t, ctx, ti, toolset)
			bindAssistantServer(t, ctx, ti, toolset, assistantID, toolset.ID, env.ID)
		},
		"environment an assistant binds to a server fronting the toolset": func(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, env environments_repo.Environment) {
			t.Helper()
			server := createFrontingServer(t, ctx, ti, toolset, uuid.NullUUID{UUID: uuid.Nil, Valid: false})
			assistantID := createTestAssistant(t, ctx, ti, toolset)
			bindAssistantServer(t, ctx, ti, toolset, assistantID, server.ID, env.ID)
		},
	}

	for name, serve := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			adminCtx, ti := newTestMCPMetadataService(t)
			toolset := createTestToolset(t, adminCtx, ti, "serving-"+uuid.NewString()[:8])
			slug := conv.PtrEmpty(types.Slug(toolset.Slug))
			attached := seedEnvironmentWithCanary(t, adminCtx, ti, "attached-"+uuid.NewString()[:8], "PUBLIC_FLAG", "yes")
			attachedID := attached.ID.String()
			serving := seedEnvironmentWithCanary(t, adminCtx, ti, "serving-"+uuid.NewString()[:8], "API_TOKEN", "canary")
			serve(t, adminCtx, ti, toolset, serving)

			_, err := ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
				ToolsetSlug:          slug,
				DefaultEnvironmentID: &attachedID,
				EnvironmentConfigs:   []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "none"}},
			})
			require.NoError(t, err)

			saves := []*gen.SetMcpMetadataPayload{
				// Admits the serving environment's value.
				{
					ToolsetSlug:          slug,
					DefaultEnvironmentID: &attachedID,
					EnvironmentConfigs:   []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "user"}},
				},
				{
					McpServerID:        new(toolset.ID.String()),
					EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "user"}},
				},
				// Detaching the default turns variable filtering off.
				{
					ToolsetSlug:        slug,
					EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "none"}},
				},
			}

			partialCtx := authztest.WithExactGrants(
				t,
				adminCtx,
				authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
				authz.NewGrant(authz.ScopeEnvironmentRead, attachedID),
			)
			for _, save := range saves {
				_, err = ti.service.SetMcpMetadata(partialCtx, save)
				requireForbiddenErr(t, err)
			}

			// A save that keeps the default and policy needs no environment:read.
			writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
			_, err = ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
				ToolsetSlug:          slug,
				DefaultEnvironmentID: &attachedID,
				EnvironmentConfigs:   []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "none"}},
			})
			require.NoError(t, err)

			fullCtx := authztest.WithExactGrants(
				t,
				adminCtx,
				authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()),
				authz.NewGrant(authz.ScopeEnvironmentRead, attachedID),
				authz.NewGrant(authz.ScopeEnvironmentRead, serving.ID.String()),
			)
			for _, save := range saves {
				_, err = ti.service.SetMcpMetadata(fullCtx, save)
				require.NoError(t, err)
			}
		})
	}
}

func TestSetMcpMetadata_UnchangedDefaultEnvironmentNeedsNoEnvironmentRead(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, adminCtx, ti, "unchanged-default-"+uuid.NewString()[:8])
	slug := conv.PtrEmpty(types.Slug(toolset.Slug))
	env := seedEnvironmentWithCanary(t, adminCtx, ti, "unchanged-env-"+uuid.NewString()[:8], "API_TOKEN", "canary")
	envID := env.ID.String()
	other := seedEnvironmentWithCanary(t, adminCtx, ti, "other-env-"+uuid.NewString()[:8], "API_TOKEN", "canary")
	otherID := other.ID.String()

	_, err := ti.service.SetMcpMetadata(adminCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          slug,
		DefaultEnvironmentID: &envID,
		EnvironmentConfigs:   []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "user"}},
	})
	require.NoError(t, err)

	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))

	saved, err := ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          slug,
		DefaultEnvironmentID: &envID,
		EnvironmentConfigs:   []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "user", HeaderDisplayName: new("X-Token")}},
	})
	require.NoError(t, err)
	require.Equal(t, &envID, saved.DefaultEnvironmentID)
	require.Len(t, saved.EnvironmentConfigs, 1)
	require.Equal(t, "X-Token", *saved.EnvironmentConfigs[0].HeaderDisplayName)

	saved, err = ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:          slug,
		DefaultEnvironmentID: &envID,
		Instructions:         new("branding"),
	})
	require.NoError(t, err)
	require.Equal(t, &envID, saved.DefaultEnvironmentID)

	// The same default with a different policy, or a different default with the
	// same policy, is a new selection.
	refused := []*gen.SetMcpMetadataPayload{
		{ToolsetSlug: slug, DefaultEnvironmentID: &envID, EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "system"}}},
		{ToolsetSlug: slug, DefaultEnvironmentID: &envID, EnvironmentConfigs: []*types.McpEnvironmentConfigInput{}},
		{ToolsetSlug: slug, DefaultEnvironmentID: &otherID, EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "user"}}},
		{ToolsetSlug: slug, DefaultEnvironmentID: &otherID},
	}
	for _, caller := range []context.Context{writerOnlyCtx, asLegacyProducerKey(t, adminCtx)} {
		for _, payload := range refused {
			_, err = ti.service.SetMcpMetadata(caller, payload)
			requireForbiddenErr(t, err)
		}
	}

	current, err := ti.service.GetMcpMetadata(adminCtx, &gen.GetMcpMetadataPayload{ToolsetSlug: slug})
	require.NoError(t, err)
	require.Equal(t, &envID, current.Metadata.DefaultEnvironmentID)
	require.Len(t, current.Metadata.EnvironmentConfigs, 1)
	require.Equal(t, "user", current.Metadata.EnvironmentConfigs[0].ProvidedBy)
}

func TestSetMcpMetadata_PolicyChangeSkipsEnvironmentsThatSupplyNothing(t *testing.T) {
	t.Parallel()

	adminCtx, ti := newTestMCPMetadataService(t)
	toolset := createTestToolset(t, adminCtx, ti, "nothing-"+uuid.NewString()[:8])

	// A default slug that names no live environment loads no values, and
	// neither does an environment bound to another toolset's server.
	setToolsetDefaultEnvironment(t, adminCtx, ti, toolset, "missing-"+uuid.NewString()[:8])
	otherToolset := createTestToolset(t, adminCtx, ti, "other-"+uuid.NewString()[:8])
	otherEnv := seedEnvironmentWithCanary(t, adminCtx, ti, "other-env-"+uuid.NewString()[:8], "API_TOKEN", "canary")
	createFrontingServer(t, adminCtx, ti, otherToolset, uuid.NullUUID{UUID: otherEnv.ID, Valid: true})

	writerOnlyCtx := authztest.WithExactGrants(t, adminCtx, authz.NewGrant(authz.ScopeMCPWrite, toolset.ID.String()))
	_, err := ti.service.SetMcpMetadata(writerOnlyCtx, &gen.SetMcpMetadataPayload{
		ToolsetSlug:        conv.PtrEmpty(types.Slug(toolset.Slug)),
		EnvironmentConfigs: []*types.McpEnvironmentConfigInput{{VariableName: "API_TOKEN", ProvidedBy: "user"}},
	})
	require.NoError(t, err)
}

func setToolsetDefaultEnvironment(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, slug string) {
	t.Helper()

	_, err := toolsets_repo.New(ti.conn).UpdateToolsetDetails(ctx, toolsets_repo.UpdateToolsetDetailsParams{
		Name:                   toolset.Name,
		Description:            toolset.Description,
		DefaultEnvironmentSlug: conv.ToPGText(slug),
		ToolSelectionMode:      toolset.ToolSelectionMode,
		Slug:                   toolset.Slug,
		ProjectID:              toolset.ProjectID,
	})
	require.NoError(t, err)
}

// createFrontingServer adds an MCP server over the toolset besides its
// canonical wrapper.
func createFrontingServer(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, environmentID uuid.NullUUID) mcpservers_repo.McpServer {
	t.Helper()

	id := uuid.New()
	server, err := mcpservers_repo.New(ti.conn).CreateMCPServer(ctx, mcpservers_repo.CreateMCPServerParams{
		ID:                id,
		ProjectID:         toolset.ProjectID,
		Name:              conv.ToPGText("Fronting server"),
		Slug:              conv.ToPGText("fronting-" + id.String()[:8]),
		EnvironmentID:     environmentID,
		ToolsetID:         uuid.NullUUID{UUID: toolset.ID, Valid: true},
		Visibility:        mcpservers.VisibilityPrivate,
		NetworkAccessMode: networkaccess.Storage(networkaccess.ModePublicOnly),
	})
	require.NoError(t, err)
	return server
}

func createTestAssistant(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset) uuid.UUID {
	t.Helper()

	assistant, err := assistants_repo.New(ti.conn).CreateAssistant(ctx, assistants_repo.CreateAssistantParams{
		ProjectID:      toolset.ProjectID,
		OrganizationID: toolset.OrganizationID,
		Name:           "Test assistant",
		Model:          "test-model",
		Instructions:   "test",
		WarmTtlSeconds: 60,
		MaxConcurrency: 1,
		Status:         "active",
	})
	require.NoError(t, err)
	return assistant.ID
}

func bindAssistantServer(t *testing.T, ctx context.Context, ti *testInstance, toolset toolsets_repo.Toolset, assistantID, serverID, environmentID uuid.UUID) {
	t.Helper()

	_, err := assistants_repo.New(ti.conn).AddAssistantMcpServers(ctx, []assistants_repo.AddAssistantMcpServersParams{{
		AssistantID:   assistantID,
		McpServerID:   serverID,
		EnvironmentID: uuid.NullUUID{UUID: environmentID, Valid: true},
		ProjectID:     toolset.ProjectID,
	}})
	require.NoError(t, err)
}
