package projects_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/projects"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestProjectsService_GetProject_CredentialProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProjectsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectA := *authCtx.ProjectID
	slugA := *authCtx.ProjectSlug
	projectB, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name: "Other project", Slug: "other-project", OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)

	t.Run("project-bound key reads its own project", func(t *testing.T) {
		t.Parallel()
		keyCtx := testenv.WithLegacyAPIKey(t, ctx, &projectA)
		result, err := ti.service.GetProject(keyCtx, &gen.GetProjectPayload{Slug: types.Slug(slugA)})
		require.NoError(t, err)
		require.Equal(t, projectA.String(), result.Project.ID)
	})

	t.Run("project-bound key cannot read another project", func(t *testing.T) {
		t.Parallel()
		keyCtx := testenv.WithLegacyAPIKey(t, ctx, &projectA)
		_, err := ti.service.GetProject(keyCtx, &gen.GetProjectPayload{Slug: types.Slug(projectB.Slug)})
		var shareable *oops.ShareableError
		require.ErrorAs(t, err, &shareable)
		require.Equal(t, oops.CodeNotFound, shareable.Code)
	})

	t.Run("organization-wide key reads any project", func(t *testing.T) {
		t.Parallel()
		keyCtx := testenv.WithLegacyAPIKey(t, ctx, nil)
		result, err := ti.service.GetProject(keyCtx, &gen.GetProjectPayload{Slug: types.Slug(projectB.Slug)})
		require.NoError(t, err)
		require.Equal(t, projectB.ID.String(), result.Project.ID)
	})
}
