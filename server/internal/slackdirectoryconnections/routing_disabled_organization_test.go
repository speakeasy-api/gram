package slackdirectoryconnections_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/slack_directory_connections"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/slackdirectoryconnections/repo"
)

const routingTeam = "TEXAMPLE01"

// routeToProject connects the fixture's organization to routingTeam and
// points the connection at a project, so the workspace routes.
func routeToProject(t *testing.T, ctx context.Context, f *fixture) uuid.UUID {
	t.Helper()

	connection := authorize(t, ctx, f, begin(t, ctx, f, nil), routingTeam)
	projectID := createProject(t, f, f.auth.ActiveOrganizationID)
	_, err := f.service.SetDefaultProject(ctx, &gen.SetDefaultProjectPayload{SessionToken: nil, ID: connection.ID, ProjectID: &projectID})
	require.NoError(t, err)

	return uuid.MustParse(projectID)
}

// connectOtherOrganization connects a second organization to routingTeam, as
// when one Slack workspace is shared by several organizations, and returns
// that organization's id.
func connectOtherOrganization(t *testing.T, ctx context.Context, f *fixture) string {
	t.Helper()

	organizationID := "org-" + uuid.NewString()
	_, err := orgrepo.New(f.db).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{
		ID:             organizationID,
		Name:           "Other organization",
		Slug:           organizationID,
		WorkosID:       pgtype.Text{String: "", Valid: false},
		Whitelisted:    pgtype.Bool{Bool: true, Valid: true},
		CreationSource: pgtype.Text{String: "", Valid: false},
		DefaultHost:    pgtype.Text{String: "", Valid: false},
	})
	require.NoError(t, err)

	// A new connection answers for its organization's "default" project.
	_, err = projectsrepo.New(f.db).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Default", Slug: "default", OrganizationID: organizationID})
	require.NoError(t, err)

	connection, err := repo.New(f.db).CreateSlackDirectoryConnection(ctx, repo.CreateSlackDirectoryConnectionParams{
		OrganizationID:       organizationID,
		SlackTeamID:          routingTeam,
		SlackTeamName:        pgtype.Text{String: "Example workspace", Valid: true},
		CredentialsEncrypted: pgtype.Text{String: "", Valid: false},
		GrantedScopes:        []string{},
		Generation:           uuid.New(),
	})
	require.NoError(t, err)
	require.True(t, connection.DefaultProjectID.Valid, "the other organization's connection must route to a project")

	return organizationID
}

func setOrganizationDisabled(t *testing.T, ctx context.Context, f *fixture, organizationID string, disabled bool) {
	t.Helper()

	change := adminrepo.New(f.db).AdminEnableOrganization
	if disabled {
		change = adminrepo.New(f.db).AdminDisableOrganization
	}
	rows, err := change(ctx, organizationID)
	require.NoError(t, err)
	require.Equal(t, int64(1), rows, "expected the organization's state to change")
}

func routingOrganizations(t *testing.T, ctx context.Context, f *fixture) []string {
	t.Helper()

	rows, err := repo.New(f.db).ListSlackRoutingConnectionsByTeam(ctx, routingTeam)
	require.NoError(t, err)
	organizations := make([]string, 0, len(rows))
	for _, row := range rows {
		organizations = append(organizations, row.OrganizationID)
	}

	return organizations
}

// The Speakeasy Slack app finds the workspace an event, a Home tab or a Home
// interaction belongs to through the team lookup. A disabled organization's
// workspace drops out of it and comes back once the organization is enabled,
// while another organization that shares the Slack workspace keeps routing.
func TestRoutingConnectionsByTeamSkipDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, f := newService(t)
	routeToProject(t, ctx, f)
	organizationID := f.auth.ActiveOrganizationID
	otherOrganizationID := connectOtherOrganization(t, ctx, f)

	require.ElementsMatch(t, []string{organizationID, otherOrganizationID}, routingOrganizations(t, ctx, f))

	setOrganizationDisabled(t, ctx, f, organizationID, true)

	require.Equal(t, []string{otherOrganizationID}, routingOrganizations(t, ctx, f))

	setOrganizationDisabled(t, ctx, f, organizationID, false)

	require.ElementsMatch(t, []string{organizationID, otherOrganizationID}, routingOrganizations(t, ctx, f))
}

// The Speakeasy Slack app replies for a project through the project lookup,
// so a disabled organization's workspace must not answer it either.
func TestRoutingConnectionByProjectSkipsDisabledOrganization(t *testing.T) {
	t.Parallel()

	ctx, f := newService(t)
	projectID := routeToProject(t, ctx, f)
	organizationID := f.auth.ActiveOrganizationID
	lookup := repo.GetSlackRoutingConnectionByProjectParams{OrganizationID: organizationID, DefaultProjectID: uuid.NullUUID{UUID: projectID, Valid: true}}

	_, err := repo.New(f.db).GetSlackRoutingConnectionByProject(ctx, lookup)
	require.NoError(t, err)

	setOrganizationDisabled(t, ctx, f, organizationID, true)

	_, err = repo.New(f.db).GetSlackRoutingConnectionByProject(ctx, lookup)
	require.ErrorIs(t, err, pgx.ErrNoRows)

	setOrganizationDisabled(t, ctx, f, organizationID, false)

	_, err = repo.New(f.db).GetSlackRoutingConnectionByProject(ctx, lookup)
	require.NoError(t, err)
}
