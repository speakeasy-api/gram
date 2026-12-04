package mcp

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	"github.com/speakeasy-api/gram/server/internal/toolconfig"
)

type recordingEnvironmentLoader struct {
	toolconfig.EnvironmentLoader
	loaded []toolconfig.SlugOrID
}

func (l *recordingEnvironmentLoader) Load(_ context.Context, _ uuid.UUID, ref toolconfig.SlugOrID) (map[string]string, error) {
	l.loaded = append(l.loaded, ref)
	return map[string]string{"KEY": "value"}, nil
}

func TestLiveEnvironmentLoader_RequiresLiveEnvironmentForIDLoads(t *testing.T) {
	t.Parallel()

	pool, err := TestInfra.CloneTestDatabase(t, "live_environment_loader")
	require.NoError(t, err)
	f := newAuthClientFixture(t, pool)
	ctx := t.Context()

	envs := environmentsrepo.New(pool)
	live, err := envs.CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: f.orgID,
		ProjectID:      f.projectID,
		Name:           "live",
		Slug:           "live",
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	deleted, err := envs.CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: f.orgID,
		ProjectID:      f.projectID,
		Name:           "deleted",
		Slug:           "deleted",
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = envs.DeleteEnvironment(ctx, environmentsrepo.DeleteEnvironmentParams{Slug: deleted.Slug, ProjectID: f.projectID})
	require.NoError(t, err)

	inner := &recordingEnvironmentLoader{EnvironmentLoader: nil, loaded: nil}
	loader := liveEnvironmentLoader{EnvironmentLoader: inner, db: pool}

	got, err := loader.Load(ctx, f.projectID, toolconfig.ID(live.ID))
	require.NoError(t, err)
	require.Equal(t, map[string]string{"KEY": "value"}, got)

	// A deleted environment, or one in another project, is not loaded by ID.
	_, err = loader.Load(ctx, f.projectID, toolconfig.ID(deleted.ID))
	require.ErrorIs(t, err, toolconfig.ErrNotFound)
	_, err = loader.Load(ctx, uuid.New(), toolconfig.ID(live.ID))
	require.ErrorIs(t, err, toolconfig.ErrNotFound)

	// Slug loads pass through; the wrapped loader applies its own lookup.
	_, err = loader.Load(ctx, f.projectID, toolconfig.Slug("live"))
	require.NoError(t, err)

	require.Equal(t, []toolconfig.SlugOrID{toolconfig.ID(live.ID), toolconfig.Slug("live")}, inner.loaded)
}
