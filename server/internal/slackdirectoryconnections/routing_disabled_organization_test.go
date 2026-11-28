package slackdirectoryconnections_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/slack_directory_connections"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/repo"
)

// The Speakeasy Slack app finds the workspace an event, a Home tab or a Home
// interaction belongs to through this lookup, so a disabled organization's
// workspace must drop out of it and come back once the organization is enabled.
func TestRoutingConnectionsSkipDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, f := newService(t)
	const team = "TEXAMPLE01"
	connection := authorize(t, ctx, f, begin(t, ctx, f, nil), team)
	projectID := createProject(t, f, f.auth.ActiveOrganizationID)
	_, err := f.service.SetDefaultProject(ctx, &gen.SetDefaultProjectPayload{SessionToken: nil, ID: connection.ID, ProjectID: &projectID})
	require.NoError(t, err)

	routing := func() []repo.SlackDirectoryConnection {
		rows, err := repo.New(f.db).ListSlackRoutingConnectionsByTeam(ctx, team)
		require.NoError(t, err)
		return rows
	}

	require.Len(t, routing(), 1)

	rows, err := adminrepo.New(f.db).AdminDisableOrganization(ctx, f.auth.ActiveOrganizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be disabled")

	require.Empty(t, routing())

	rows, err = adminrepo.New(f.db).AdminEnableOrganization(ctx, f.auth.ActiveOrganizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization to be enabled")

	require.Len(t, routing(), 1)
}
