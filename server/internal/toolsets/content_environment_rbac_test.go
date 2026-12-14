package toolsets_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/toolsets"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	environmentsRepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	mcpmetadatarepo "github.com/speakeasy-api/gram/server/internal/mcpmetadata/repo"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	toolsetsRepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

const (
	contentToolA = "tools:http:content-source:first"
	contentToolB = "tools:http:content-source:second"
)

func updateToolsetTools(ctx context.Context, ti *testInstance, toolsetSlug types.Slug, toolURNs []string, resourceURNs []string) (*types.Toolset, error) {
	toolset, err := ti.service.UpdateToolset(ctx, &gen.UpdateToolsetPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		ProjectSlugInput:       nil,
		Slug:                   toolsetSlug,
		Name:                   nil,
		Description:            nil,
		DefaultEnvironmentSlug: nil,
		ToolUrns:               toolURNs,
		ResourceUrns:           resourceURNs,
		PromptTemplateNames:    nil,
		McpSlug:                nil,
		McpEnabled:             nil,
		McpIsPublic:            nil,
		CustomDomainID:         nil,
	})
	if err != nil {
		return nil, fmt.Errorf("update toolset tools: %w", err)
	}
	return toolset, nil
}

func toolsetWriteGrant(toolset *types.Toolset) authz.Grant {
	return authz.Grant{Scope: authz.ScopeMCPWrite, Selector: authz.NewSelector(authz.ScopeMCPWrite, toolset.ID)}
}

func storedToolURNs(t *testing.T, ctx context.Context, ti *testInstance, toolset *types.Toolset) []string {
	t.Helper()

	version, err := toolsetsRepo.New(ti.conn).GetLatestToolsetVersion(ctx, uuid.MustParse(toolset.ID))
	require.NoError(t, err)
	urns := make([]string, 0, len(version.ToolUrns))
	for _, toolURN := range version.ToolUrns {
		urns = append(urns, toolURN.String())
	}
	return urns
}

func TestToolsets_RBAC_Update_AddingToolsRequiresDefaultEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	env := ensureProjectEnvironment(t, ctx, ti, "content-default-env")
	toolset, err := createToolsetWithDefaultEnvironment(ctx, ti, "content-default-env-toolset", &env.Slug)
	require.NoError(t, err)
	_, err = updateToolsetTools(ctx, ti, toolset.Slug, []string{contentToolA}, nil)
	require.NoError(t, err)

	writer := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(toolset))

	_, err = updateToolsetTools(writer, ti, toolset.Slug, []string{contentToolA, contentToolB}, nil)
	requireForbidden(t, err)
	require.Equal(t, []string{contentToolA}, storedToolURNs(t, ctx, ti, toolset))

	_, err = updateToolsetTools(writer, ti, toolset.Slug, nil, []string{"resources:function:content-source:readme"})
	requireForbidden(t, err)

	// Removing tools and resubmitting the current list expose nothing new.
	_, err = updateToolsetTools(writer, ti, toolset.Slug, []string{contentToolA}, nil)
	require.NoError(t, err)
	_, err = updateToolsetTools(writer, ti, toolset.Slug, []string{}, nil)
	require.NoError(t, err)

	reader := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(toolset), authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
	_, err = updateToolsetTools(reader, ti, toolset.Slug, []string{contentToolA, contentToolB}, nil)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{contentToolA, contentToolB}, storedToolURNs(t, ctx, ti, toolset))
}

func TestToolsets_RBAC_Update_AddingToolsRequiresServingMCPServerEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	// No default environment, so only the serving MCP server's environment
	// applies.
	toolset, err := toolsetsRepo.New(ti.conn).CreateToolset(ctx, toolsetsRepo.CreateToolsetParams{
		OrganizationID:         authCtx.ActiveOrganizationID,
		ProjectID:              *authCtx.ProjectID,
		Name:                   "content-server-env-toolset",
		Slug:                   "content-server-env-" + uuid.NewString()[:8],
		Description:            pgtype.Text{String: "", Valid: false},
		DefaultEnvironmentSlug: pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	view := &types.Toolset{ID: toolset.ID.String(), Slug: types.Slug(toolset.Slug)}

	writer := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(view))

	// With no environment serving the toolset, mcp:write is enough.
	_, err = updateToolsetTools(writer, ti, view.Slug, []string{contentToolA}, nil)
	require.NoError(t, err)

	env := ensureProjectEnvironment(t, ctx, ti, "content-server-env")
	_, err = mcpserversrepo.New(ti.conn).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                    uuid.New(),
		ProjectID:             *authCtx.ProjectID,
		Name:                  conv.ToPGText("Content server"),
		Slug:                  conv.ToPGText("content-server-" + uuid.NewString()[:8]),
		EnvironmentID:         uuid.NullUUID{UUID: env.ID, Valid: true},
		UserSessionIssuerID:   uuid.NullUUID{},
		RemoteMcpServerID:     uuid.NullUUID{},
		TunneledMcpServerID:   uuid.NullUUID{},
		ToolsetID:             uuid.NullUUID{UUID: toolset.ID, Valid: true},
		UnproxiedMcpServerID:  uuid.NullUUID{},
		ToolVariationsGroupID: uuid.NullUUID{},
		Visibility:            "private",
		NetworkAccessMode:     pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	_, err = updateToolsetTools(writer, ti, view.Slug, []string{contentToolA, contentToolB}, nil)
	requireForbidden(t, err)
	require.Equal(t, []string{contentToolA}, storedToolURNs(t, ctx, ti, view))

	reader := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(view), authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
	_, err = updateToolsetTools(reader, ti, view.Slug, []string{contentToolA, contentToolB}, nil)
	require.NoError(t, err)
}

func TestToolsets_Update_AddingToolsRefusesLegacyProducerKeyWhenEnvironmentServes(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	env := ensureProjectEnvironment(t, ctx, ti, "content-legacy-env")
	toolset, err := createToolsetWithDefaultEnvironment(ctx, ti, "content-legacy-toolset", &env.Slug)
	require.NoError(t, err)

	_, err = updateToolsetTools(asLegacyProducerKey(t, ctx), ti, toolset.Slug, []string{contentToolA}, nil)
	requireForbidden(t, err)
}

func TestToolsets_RBAC_Update_AddingToolsRequiresSourceAndMetadataEnvironmentRead(t *testing.T) {
	t.Parallel()

	for _, layer := range []string{"source link", "metadata default"} {
		t.Run(layer, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestToolsetsService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			require.NotNil(t, authCtx.ProjectID)

			toolset, err := createToolsetWithDefaultEnvironment(ctx, ti, "content-layer-toolset", nil)
			require.NoError(t, err)
			require.Nil(t, toolset.DefaultEnvironmentSlug)
			_, err = updateToolsetTools(ctx, ti, toolset.Slug, []string{contentToolA}, nil)
			require.NoError(t, err)

			env := ensureProjectEnvironment(t, ctx, ti, "content-layer-env")
			switch layer {
			case "source link":
				_, err = environmentsRepo.New(ti.conn).SetSourceEnvironment(ctx, environmentsRepo.SetSourceEnvironmentParams{
					SourceKind:    "http",
					SourceSlug:    "content-source",
					ProjectID:     *authCtx.ProjectID,
					EnvironmentID: env.ID,
				})
				require.NoError(t, err)
			case "metadata default":
				_, err = mcpmetadatarepo.New(ti.conn).UpsertMetadataByMcpServerID(ctx, mcpmetadatarepo.UpsertMetadataByMcpServerIDParams{
					McpServerID:               uuid.MustParse(toolset.ID),
					ProjectID:                 *authCtx.ProjectID,
					ExternalDocumentationUrl:  pgtype.Text{String: "", Valid: false},
					ExternalDocumentationText: pgtype.Text{String: "", Valid: false},
					LogoID:                    uuid.NullUUID{},
					Instructions:              pgtype.Text{String: "", Valid: false},
					DefaultEnvironmentID:      uuid.NullUUID{UUID: env.ID, Valid: true},
					InstallationOverrideUrl:   pgtype.Text{String: "", Valid: false},
				})
				require.NoError(t, err)
			}

			writer := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(toolset))
			_, err = updateToolsetTools(writer, ti, toolset.Slug, []string{contentToolA, contentToolB}, nil)
			requireForbidden(t, err)
			require.Equal(t, []string{contentToolA}, storedToolURNs(t, ctx, ti, toolset))

			reader := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(toolset), authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
			_, err = updateToolsetTools(reader, ti, toolset.Slug, []string{contentToolA, contentToolB}, nil)
			require.NoError(t, err)
		})
	}
}

// A source-linked environment applies only to that source's tools, so adding
// a tool from another source does not require reading it.
func TestToolsets_RBAC_Update_SourceEnvironmentAppliesOnlyToItsSource(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	toolset, err := createToolsetWithDefaultEnvironment(ctx, ti, "content-other-source", nil)
	require.NoError(t, err)
	require.Nil(t, toolset.DefaultEnvironmentSlug)

	env := ensureProjectEnvironment(t, ctx, ti, "content-other-source-env")
	_, err = environmentsRepo.New(ti.conn).SetSourceEnvironment(ctx, environmentsRepo.SetSourceEnvironmentParams{
		SourceKind:    "http",
		SourceSlug:    "linked-source",
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: env.ID,
	})
	require.NoError(t, err)

	writer := authztest.WithExactGrants(t, ctx, toolsetWriteGrant(toolset))
	_, err = updateToolsetTools(writer, ti, toolset.Slug, []string{contentToolA}, nil)
	require.NoError(t, err)
	_, err = updateToolsetTools(writer, ti, toolset.Slug, []string{contentToolA, "tools:http:linked-source:op"}, nil)
	requireForbidden(t, err)
}

func TestToolsets_RBAC_CreateAndClone_SourceEnvironmentRequiresEnvironmentRead(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.ProjectID)

	env := ensureProjectEnvironment(t, ctx, ti, "content-create-source-env")
	_, err := environmentsRepo.New(ti.conn).SetSourceEnvironment(ctx, environmentsRepo.SetSourceEnvironmentParams{
		SourceKind:    "http",
		SourceSlug:    "content-source",
		ProjectID:     *authCtx.ProjectID,
		EnvironmentID: env.ID,
	})
	require.NoError(t, err)

	create := func(ctx context.Context, name string) (*types.Toolset, error) {
		toolset, err := ti.service.CreateToolset(ctx, &gen.CreateToolsetPayload{
			SessionToken:           nil,
			ApikeyToken:            nil,
			ProjectSlugInput:       nil,
			Name:                   name,
			Description:            nil,
			ToolUrns:               []string{contentToolA},
			ResourceUrns:           []string{},
			DefaultEnvironmentSlug: nil,
		})
		if err != nil {
			return nil, fmt.Errorf("create toolset: %w", err)
		}
		return toolset, nil
	}

	creator := authztest.WithExactGrants(t, ctx, projectMCPWriteGrant(t, ctx))
	_, err = create(creator, "content-create-denied")
	requireForbidden(t, err)

	reader := authztest.WithExactGrants(t, ctx, projectMCPWriteGrant(t, ctx), authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))
	original, err := create(reader, "content-create-allowed")
	require.NoError(t, err)

	clone := func(ctx context.Context) error {
		_, err := ti.service.CloneToolset(ctx, &gen.CloneToolsetPayload{
			Slug:             original.Slug,
			SessionToken:     nil,
			ApikeyToken:      nil,
			ProjectSlugInput: nil,
		})
		if err != nil {
			return fmt.Errorf("clone toolset: %w", err)
		}
		return nil
	}
	cloneGrants := []authz.Grant{projectMCPWriteGrant(t, ctx), {Scope: authz.ScopeMCPRead, Selector: authz.NewSelector(authz.ScopeMCPRead, original.ID)}}
	requireForbidden(t, clone(authztest.WithExactGrants(t, ctx, cloneGrants...)))
	require.NoError(t, clone(authztest.WithExactGrants(t, ctx, append(cloneGrants, authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String()))...)))
}
