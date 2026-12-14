package platformmcp

import (
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	environmentsrepo "github.com/speakeasy-api/gram/server/internal/environments/repo"
	toolsetsrepo "github.com/speakeasy-api/gram/server/internal/toolsets/repo"
)

// Added tools receive the values of the environment linked to the toolset
// behind the server, so adding them requires environment:read on it. Removing tools
// exposes nothing new and needs no environment grant.
func TestAddToolsToMCPRequiresEnvironmentReadOnToolsetEnvironment(t *testing.T) {
	t.Parallel()
	ctx, fixture := seedToolExposureFixture(t, t.Context(), "platform_mcp_add_tools_environment")

	env, err := environmentsrepo.New(fixture.conn).CreateEnvironment(ctx, environmentsrepo.CreateEnvironmentParams{
		OrganizationID: fixture.principal.OrganizationID,
		ProjectID:      fixture.project.ID,
		Name:           "Serving",
		Slug:           "serving-" + uuid.NewString()[:8],
		Description:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)
	_, err = environmentsrepo.New(fixture.conn).SetToolsetEnvironment(ctx, environmentsrepo.SetToolsetEnvironmentParams{
		ToolsetID: fixture.toolsetID, ProjectID: fixture.project.ID, EnvironmentID: env.ID,
	})
	require.NoError(t, err)

	empty, err := fixture.service.Exposure(ctx, fixture.principal, fixture.project.ID, fixture.toolsetID)
	require.NoError(t, err)

	_, err = fixture.add(t, ctx, empty.ExposureVersion, fixture.tools[0])
	var denied *ExternalAuthorizationError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, string(authz.ScopeEnvironmentRead), denied.RequiredScope)

	_, err = toolsetsrepo.New(fixture.conn).GetLatestToolsetVersion(ctx, fixture.toolsetID)
	require.ErrorIs(t, err, pgx.ErrNoRows, "nothing was written")

	reader := authz.GrantsToContext(ctx, append(fixture.grants, authz.NewGrant(authz.ScopeEnvironmentRead, env.ID.String())))
	applied, err := fixture.add(t, reader, empty.ExposureVersion, fixture.tools[0])
	require.NoError(t, err)
	require.Equal(t, "applied", applied.Outcome)

	// Requesting a tool the server already exposes adds nothing, so it stays a
	// no-op without the environment grant.
	repeated, err := fixture.add(t, ctx, applied.Exposure.ExposureVersion, fixture.tools[0])
	require.NoError(t, err)
	require.Equal(t, "no_op", repeated.Outcome)
	require.Equal(t, []string{fixture.tools[0]}, repeated.Unchanged)

	removed, err := fixture.service.RemoveTools(ctx, fixture.principal, ChangeMCPToolsInput{
		ProjectID: fixture.project.ID.String(), MCPID: fixture.toolsetID.String(), ToolURNs: []string{fixture.tools[0]},
		ExpectedVersion: applied.Exposure.ExposureVersion, IdempotencyKey: uuid.NewString(), Confirmed: true,
	})
	require.NoError(t, err)
	require.Equal(t, "applied", removed.Outcome)
}
