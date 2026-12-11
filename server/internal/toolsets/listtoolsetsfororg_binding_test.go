package toolsets_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/toolsets"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	projectsRepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestToolsetsService_ListToolsetsForOrg_CredentialProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestToolsetsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectA := *authCtx.ProjectID

	toolsetA, err := ti.service.CreateToolset(ctx, &gen.CreateToolsetPayload{
		SessionToken: nil, Name: "Bound Project Toolset", Description: nil, ToolUrns: []string{},
		ResourceUrns: nil, DefaultEnvironmentSlug: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	slugB := fmt.Sprintf("test-%s", uuid.NewString()[:8])
	projectB, err := projectsRepo.New(ti.conn).CreateProject(ctx, projectsRepo.CreateProjectParams{
		Name: slugB, Slug: slugB, OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	authB := *authCtx
	authB.ProjectID = &projectB.ID
	authB.ProjectSlug = &projectB.Slug
	ctxB := contextvalues.SetAuthContext(ctx, &authB)
	toolsetB, err := ti.service.CreateToolset(ctxB, &gen.CreateToolsetPayload{
		SessionToken: nil, Name: "Other Project Toolset", Description: nil, ToolUrns: []string{},
		ResourceUrns: nil, DefaultEnvironmentSlug: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	listIDs := func(t *testing.T, ctx context.Context) []string {
		t.Helper()
		result, err := ti.service.ListToolsetsForOrg(ctx, &gen.ListToolsetsForOrgPayload{SessionToken: nil})
		require.NoError(t, err)
		ids := make([]string, 0, len(result.Toolsets))
		for _, ts := range result.Toolsets {
			ids = append(ids, ts.ID)
		}
		return ids
	}

	t.Run("project-bound key sees its own project only", func(t *testing.T) {
		t.Parallel()
		keyCtx := testenv.WithLegacyAPIKey(t, ctx, &projectA)
		require.ElementsMatch(t, []string{toolsetA.ID}, listIDs(t, keyCtx))
	})

	t.Run("organization-wide key sees every project", func(t *testing.T) {
		t.Parallel()
		keyCtx := testenv.WithLegacyAPIKey(t, ctx, nil)
		require.ElementsMatch(t, []string{toolsetA.ID, toolsetB.ID}, listIDs(t, keyCtx))
	})

}
