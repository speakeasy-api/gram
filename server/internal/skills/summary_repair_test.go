package skills_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/skills"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
)

func setSkillSummary(t *testing.T, ctx context.Context, ti *testInstance, projectID, skillID uuid.UUID, summary string) {
	t.Helper()
	_, err := ti.repo.SyncSkillSummary(ctx, repo.SyncSkillSummaryParams{ProjectID: projectID, ID: skillID, Summary: conv.ToPGText(summary)})
	require.NoError(t, err)
}

func skillSummary(t *testing.T, ctx context.Context, ti *testInstance, projectID, skillID uuid.UUID) string {
	t.Helper()
	skill, err := ti.repo.GetSkill(ctx, repo.GetSkillParams{ProjectID: projectID, ID: skillID})
	require.NoError(t, err)
	return conv.FromPGTextOrEmpty[string](skill.Summary)
}

func TestRepairCapturedSkillSummariesRestoresAuthoredSummary(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)

	// A capture overwrote the summary of an authored skill.
	polluted := createSkill(t, ctx, ti, "repair-polluted", "Authored summary.")
	pollutedID := uuid.MustParse(polluted.Skill.ID)
	_, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-polluted", "Captured summary.", "# Captured"))
	require.NoError(t, err)
	setSkillSummary(t, ctx, ti, ti.projectID, pollutedID, "Captured summary.")

	// The owner edited the summary of an authored skill that also has a capture.
	edited := createSkill(t, ctx, ti, "repair-owner-edit", "Authored edit summary.")
	editedID := uuid.MustParse(edited.Skill.ID)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-owner-edit", "Captured edit summary.", "# Captured"))
	require.NoError(t, err)
	setSkillSummary(t, ctx, ti, ti.projectID, editedID, "Owner summary.")

	// The owner chose the captured description as the summary after the
	// capture was recorded.
	chosen := createSkill(t, ctx, ti, "repair-owner-chose", "Authored chosen summary.")
	chosenID := uuid.MustParse(chosen.Skill.ID)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-owner-chose", "Preferred summary.", "# Captured"))
	require.NoError(t, err)
	_, err = ti.service.Update(ctx, &gen.UpdatePayload{
		ID: chosen.Skill.ID, Name: "repair-owner-chose", DisplayName: chosen.Skill.DisplayName, Summary: new("Preferred summary."),
		Tags: []string{}, ExpectedLatestVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	// The captured version predates the authored version, so no capture could
	// have written the summary that matches it.
	older, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-older-capture", "Older capture.", "# Captured"))
	require.NoError(t, err)
	_, err = recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: older.SkillID.String(), Content: skillManifest("repair-older-capture", "Newer authored.", "# Authored"),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	setSkillSummary(t, ctx, ti, ti.projectID, older.SkillID, "Older capture.")

	// A skill with only captured versions follows its newest capture.
	captureOnly, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-capture-only", "Old capture.", "# Old"))
	require.NoError(t, err)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-capture-only", "New capture.", "# New"))
	require.NoError(t, err)
	setSkillSummary(t, ctx, ti, ti.projectID, captureOnly.SkillID, "Old capture.")

	// A polluted skill in another project.
	otherCtx, otherProjectID := createProjectContext(t, ctx, ti, authz.ScopeSkillWrite)
	other := createSkill(t, otherCtx, ti, "repair-other-project", "Other authored.")
	otherID := uuid.MustParse(other.Skill.ID)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, otherProjectID, capturedManifest("repair-other-project", "Other captured.", "# Captured"))
	require.NoError(t, err)
	setSkillSummary(t, ctx, ti, otherProjectID, otherID, "Other captured.")

	// A capture with no description wrote a NULL summary.
	cleared := createSkill(t, ctx, ti, "repair-null-capture", "Authored null summary.")
	clearedID := uuid.MustParse(cleared.Skill.ID)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, "---\nname: repair-null-capture\n---\n\n# Captured\n")
	require.NoError(t, err)
	_, err = ti.repo.SyncSkillSummary(ctx, repo.SyncSkillSummaryParams{ProjectID: ti.projectID, ID: clearedID, Summary: pgtype.Text{String: "", Valid: false}})
	require.NoError(t, err)

	// Authored-first ranking is deployed when the next authored version is
	// recorded: later captures never write summaries.
	late := createSkill(t, ctx, ti, "repair-late-capture", "Authored late summary.")
	lateID := uuid.MustParse(late.Skill.ID)
	cutoffVersion, err := ti.repo.GetProjectSkillVersion(ctx, repo.GetProjectSkillVersionParams{ProjectID: ti.projectID, SkillVersionID: uuid.MustParse(late.Version.ID)})
	require.NoError(t, err)
	cutoff := cutoffVersion.CreatedAt.Time

	// A later capture whose description matches a summary the owner set.
	setSkillSummary(t, ctx, ti, ti.projectID, lateID, "Late capture.")
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("repair-late-capture", "Late capture.", "# Captured"))
	require.NoError(t, err)

	// The owner cleared the summary, then a capture with no description came in.
	ownerCleared := createSkill(t, ctx, ti, "repair-owner-cleared", "Authored cleared summary.")
	ownerClearedID := uuid.MustParse(ownerCleared.Skill.ID)
	_, err = ti.service.Update(ctx, &gen.UpdatePayload{
		ID: ownerCleared.Skill.ID, Name: "repair-owner-cleared", DisplayName: ownerCleared.Skill.DisplayName, Summary: nil,
		Tags: []string{}, ExpectedLatestVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, "---\nname: repair-owner-cleared\n---\n\n# Captured\n")
	require.NoError(t, err)

	// A dry run reports the repair and leaves the summary.
	dryRun, err := skills.RepairCapturedSkillSummaries(ctx, ti.conn, conv.ToNullUUID(ti.projectID), cutoff, true)
	require.NoError(t, err)
	require.True(t, dryRun.DryRun)
	require.Equal(t, 2, dryRun.Repaired)
	require.ElementsMatch(t, []skills.SummaryRepairedSkill{
		{ProjectID: ti.projectID.String(), SkillID: polluted.Skill.ID},
		{ProjectID: ti.projectID.String(), SkillID: cleared.Skill.ID},
	}, dryRun.Skills)
	require.Equal(t, "Captured summary.", skillSummary(t, ctx, ti, ti.projectID, pollutedID))

	// Applying to one project repairs only that project.
	applied, err := skills.RepairCapturedSkillSummaries(ctx, ti.conn, conv.ToNullUUID(ti.projectID), cutoff, false)
	require.NoError(t, err)
	require.Equal(t, 2, applied.Repaired)
	require.Equal(t, "Authored summary.", skillSummary(t, ctx, ti, ti.projectID, pollutedID))
	require.Equal(t, "Authored null summary.", skillSummary(t, ctx, ti, ti.projectID, clearedID))
	require.Equal(t, "Late capture.", skillSummary(t, ctx, ti, ti.projectID, lateID))
	require.Empty(t, skillSummary(t, ctx, ti, ti.projectID, ownerClearedID))
	require.Equal(t, "Owner summary.", skillSummary(t, ctx, ti, ti.projectID, editedID))
	require.Equal(t, "Old capture.", skillSummary(t, ctx, ti, ti.projectID, captureOnly.SkillID))
	require.Equal(t, "Preferred summary.", skillSummary(t, ctx, ti, ti.projectID, chosenID))
	require.Equal(t, "Older capture.", skillSummary(t, ctx, ti, ti.projectID, older.SkillID))
	require.Equal(t, "Other captured.", skillSummary(t, ctx, ti, otherProjectID, otherID))

	// Without a project it repairs every project, and a rerun changes nothing.
	all, err := skills.RepairCapturedSkillSummaries(ctx, ti.conn, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, cutoff, false)
	require.NoError(t, err)
	require.Equal(t, []skills.SummaryRepairedSkill{{ProjectID: otherProjectID.String(), SkillID: other.Skill.ID}}, all.Skills)
	require.Equal(t, "Other authored.", skillSummary(t, ctx, ti, otherProjectID, otherID))
	rerun, err := skills.RepairCapturedSkillSummaries(ctx, ti.conn, uuid.NullUUID{UUID: uuid.Nil, Valid: false}, cutoff, false)
	require.NoError(t, err)
	require.Zero(t, rerun.Repaired)
	require.Empty(t, rerun.Skills)
}
