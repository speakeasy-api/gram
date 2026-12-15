package platformmcp

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	skillsservice "github.com/speakeasy-api/gram/server/internal/skills"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
)

// A plugin's inventory reports which distributed skills have no version the
// plugin package can ship, as the dashboard's "No valid version" badge does.
func TestGetPluginReportsSkillsWithoutAValidVersion(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_plugin_skill_validity")
	require.NoError(t, err)

	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	plugin := seedPlugin(t, ctx, conn, principal.OrganizationID, project.ID, "Skill Validity", "skill-validity")
	ctx = withOrganizationGrant(ctx, authz.ScopeOrgAdmin, principal.OrganizationID)

	// A skill with only captured versions keeps serving its captured version.
	captureOnly := capturePluginSkill(t, ctx, conn, project.ID, "capture-only")
	distributePluginSkill(t, ctx, conn, principal.UserID, project.ID, plugin.ID, captureOnly.SkillID, uuid.NullUUID{})

	// An invalid authored version leaves a distribution that follows the
	// latest version with nothing to serve; a pin keeps serving its version.
	tracking := capturePluginSkill(t, ctx, conn, project.ID, "tracking")
	addInvalidAuthoredVersion(t, ctx, conn, principal.UserID, project.ID, tracking.SkillID)
	distributePluginSkill(t, ctx, conn, principal.UserID, project.ID, plugin.ID, tracking.SkillID, uuid.NullUUID{})
	pinned := capturePluginSkill(t, ctx, conn, project.ID, "pinned")
	addInvalidAuthoredVersion(t, ctx, conn, principal.UserID, project.ID, pinned.SkillID)
	distributePluginSkill(t, ctx, conn, principal.UserID, project.ID, plugin.ID, pinned.SkillID, uuid.NullUUID{UUID: pinned.SkillVersionID, Valid: true})

	got, err := testPluginTargets(conn).GetPlugin(ctx, principal, GetPluginInput{ProjectID: project.ID.String(), Plugin: "skill-validity"})
	require.NoError(t, err)
	require.Equal(t, []PluginSkill{
		{Name: "capture-only", PinnedVersionID: "", FollowsLatest: true, HasValidVersion: true},
		{Name: "pinned", PinnedVersionID: pinned.SkillVersionID.String(), FollowsLatest: false, HasValidVersion: true},
		{Name: "tracking", PinnedVersionID: "", FollowsLatest: true, HasValidVersion: false},
	}, got.Skills)
}

func capturePluginSkill(t *testing.T, ctx context.Context, conn *pgxpool.Pool, projectID uuid.UUID, name string) *skillsservice.CaptureResult {
	t.Helper()

	captured, err := skillsservice.CaptureSkillContent(ctx, conn, projectID, skillsFixtureManifest(name, "Captured.", "# Captured"))
	require.NoError(t, err)
	return captured
}

func addInvalidAuthoredVersion(t *testing.T, ctx context.Context, conn *pgxpool.Pool, userID string, projectID, skillID uuid.UUID) {
	t.Helper()

	_, err := skillsrepo.New(conn).CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
		Content:          skillsFixtureManifest("invalid", "Authored.", "# Authored"),
		CanonicalSha256:  uuid.NewString(),
		RawSha256:        uuid.NewString(),
		Description:      pgtype.Text{String: "Authored.", Valid: true},
		Metadata:         []byte(`{}`),
		SpecValid:        false,
		ValidationErrors: []byte(`[]`),
		CreatedByUserID:  userID,
		ProjectID:        projectID,
		SkillID:          skillID,
	})
	require.NoError(t, err)
}

func distributePluginSkill(t *testing.T, ctx context.Context, conn *pgxpool.Pool, userID string, projectID, pluginID, skillID uuid.UUID, pinnedVersionID uuid.NullUUID) {
	t.Helper()

	_, err := skillsrepo.New(conn).CreateSkillDistribution(ctx, skillsrepo.CreateSkillDistributionParams{
		PluginID:        uuid.NullUUID{UUID: pluginID, Valid: true},
		AssistantID:     uuid.NullUUID{},
		PinnedVersionID: pinnedVersionID,
		Channel:         "plugin",
		CreatedByUserID: userID,
		ProjectID:       projectID,
		SkillID:         skillID,
	})
	require.NoError(t, err)
}
