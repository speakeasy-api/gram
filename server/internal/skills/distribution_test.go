package skills_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	hooksrepo "github.com/speakeasy-api/gram/server/internal/hooks/repo"
	"github.com/speakeasy-api/gram/server/internal/mcp/mcpskills"
	"github.com/speakeasy-api/gram/server/internal/oops"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/skills"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestSkillDistributionFullLifecycle(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "distributed-skill", "First valid version.")
	require.True(t, created.Version.SpecValid)
	plugin := createPlugin(t, ctx, ti, ti.projectID, "lifecycle-plugin")

	distribution, err := ti.service.Distribute(ctx, &gen.DistributePayload{
		ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, created.Skill.ID, distribution.SkillID)
	require.Equal(t, plugin.ID.String(), *distribution.PluginID)
	require.Equal(t, "lifecycle-plugin", *distribution.PluginName)
	require.Equal(t, created.Version.ID, distribution.ResolvedVersionID)
	require.Nil(t, distribution.PinnedVersionID)
	require.Equal(t, "plugin", distribution.Channel)
	require.Equal(t, ti.authContext.UserID, distribution.CreatedByUserID)

	listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.Equal(t, distribution.ID, listed.Distributions[0].ID)
	require.Equal(t, plugin.ID.String(), listed.Distributions[0].PluginID)

	second, err := recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: created.Skill.ID, Content: skillManifest("distributed-skill", "Second valid version.", "second"),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.True(t, second.Version.SpecValid)
	listed, err = ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, &second.Version.ID, listed.Distributions[0].ResolvedVersionID)

	pinned, err := ti.service.Distribute(ctx, &gen.DistributePayload{
		ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &created.Version.ID,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, distribution.ID, pinned.ID)
	require.Equal(t, distribution.CreatedAt, pinned.CreatedAt)
	require.Equal(t, distribution.CreatedByUserID, pinned.CreatedByUserID)
	require.Equal(t, created.Version.ID, *pinned.PinnedVersionID)
	require.Equal(t, created.Version.ID, pinned.ResolvedVersionID)

	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	listed, err = ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotNil(t, listed.Distributions)
	require.Empty(t, listed.Distributions)

	recreated, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotEqual(t, distribution.ID, recreated.ID)
	require.Equal(t, second.Version.ID, recreated.ResolvedVersionID)
}

func TestSkillDistributionMultiPluginEdges(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "multi-plugin-skill", "First valid version.")
	second, err := recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: created.Skill.ID, Content: skillManifest("multi-plugin-skill", "Second valid version.", "second"),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	pluginA := createPlugin(t, ctx, ti, ti.projectID, "plugin-a")
	pluginB := createPlugin(t, ctx, ti, ti.projectID, "plugin-b")

	tracked, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(pluginA.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	pinnedEdge, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(pluginB.ID.String()), PinnedVersionID: &created.Version.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotEqual(t, tracked.ID, pinnedEdge.ID)
	require.Equal(t, second.Version.ID, tracked.ResolvedVersionID)
	require.Equal(t, created.Version.ID, pinnedEdge.ResolvedVersionID)

	listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 2)
	require.Equal(t, "multi-plugin-skill", listed.Distributions[0].SkillName)

	pluginID := pluginA.ID.String()
	byPlugin, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{PluginID: &pluginID, Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, byPlugin.Distributions, 1)
	require.Equal(t, tracked.ID, byPlugin.Distributions[0].ID)

	bySkill, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, bySkill.Distributions, 2)

	otherSkillID := uuid.New().String()
	byOtherSkill, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &otherSkillID, Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, byOtherSkill.Distributions)

	badFilter := "not-a-uuid"
	_, err = ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &badFilter, Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	// Revoking one edge leaves the other plugin's distribution active.
	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(pluginA.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	listed, err = ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.Equal(t, pinnedEdge.ID, listed.Distributions[0].ID)
}

func TestSkillDistributionQueriesRejectMalformedTargets(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "malformed-target-guard", "Valid.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "malformed-target-plugin")
	assistant := createAssistant(t, ctx, ti, ti.projectID, "Malformed target assistant")
	valid, err := ti.service.Distribute(ctx, &gen.DistributePayload{
		ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	skillID := uuid.MustParse(created.Skill.ID)
	versionID := uuid.MustParse(created.Version.ID)

	malformedTargets := []struct {
		pluginID    uuid.NullUUID
		assistantID uuid.NullUUID
	}{
		{pluginID: uuid.NullUUID{}, assistantID: uuid.NullUUID{}},
		{pluginID: uuid.NullUUID{UUID: plugin.ID, Valid: true}, assistantID: uuid.NullUUID{UUID: assistant.ID, Valid: true}},
	}
	for _, target := range malformedTargets {
		_, err = ti.repo.CreateSkillDistribution(ctx, repo.CreateSkillDistributionParams{
			PluginID: target.pluginID, AssistantID: target.assistantID, PinnedVersionID: uuid.NullUUID{},
			Channel: "plugin", CreatedByUserID: ti.authContext.UserID, ProjectID: ti.projectID, SkillID: skillID,
		})
		require.ErrorIs(t, err, pgx.ErrNoRows)

		_, err = ti.repo.GetActiveSkillDistributionRecord(ctx, repo.GetActiveSkillDistributionRecordParams{
			ProjectID: ti.projectID, SkillID: skillID,
			PluginID: target.pluginID, AssistantID: target.assistantID, Channel: "plugin",
		})
		require.ErrorIs(t, err, pgx.ErrNoRows)

		_, err = ti.repo.UpdateSkillDistribution(ctx, repo.UpdateSkillDistributionParams{
			PinnedVersionID: uuid.NullUUID{UUID: versionID, Valid: true},
			ProjectID:       ti.projectID, SkillID: skillID,
			PluginID: target.pluginID, AssistantID: target.assistantID, Channel: "plugin",
		})
		require.ErrorIs(t, err, pgx.ErrNoRows)

		_, err = ti.repo.RevokeActiveSkillDistribution(ctx, repo.RevokeActiveSkillDistributionParams{
			ProjectID: ti.projectID, SkillID: skillID,
			PluginID: target.pluginID, AssistantID: target.assistantID, Channel: "plugin",
		})
		require.ErrorIs(t, err, pgx.ErrNoRows)
	}

	active, err := ti.repo.GetActiveSkillDistributionRecord(ctx, repo.GetActiveSkillDistributionRecordParams{
		ProjectID: ti.projectID, SkillID: skillID,
		PluginID: uuid.NullUUID{UUID: plugin.ID, Valid: true}, AssistantID: uuid.NullUUID{}, Channel: "plugin",
	})
	require.NoError(t, err)
	require.Equal(t, valid.ID, active.SkillDistribution.ID.String())
	require.False(t, active.SkillDistribution.PinnedVersionID.Valid)
}

func TestSkillDistributionVersionValidation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	plugin := createPlugin(t, ctx, ti, ti.projectID, "version-plugin")
	invalidOnly := createSkill(t, ctx, ti, "Invalid_Only", "Invalid name format.")
	require.False(t, invalidOnly.Version.SpecValid)
	_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: invalidOnly.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	valid := createSkill(t, ctx, ti, "pin-target", "Valid target.")
	other := createSkill(t, ctx, ti, "other-pin-target", "Other valid target.")
	newerInvalid, err := recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: valid.Skill.ID, Content: skillManifest("Pin_Target", "Newer invalid version.", "newer"),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.False(t, newerInvalid.Version.SpecValid)

	tracked, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: valid.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, valid.Version.ID, tracked.ResolvedVersionID)

	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: valid.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &newerInvalid.Version.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: valid.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &other.Version.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	badUUID := "not-a-uuid"
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: valid.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &badUUID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestSkillDistributionPluginValidation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "plugin-validation", "Valid version.")

	_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new("not-a-uuid"), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(uuid.NewString()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	deleted := createPlugin(t, ctx, ti, ti.projectID, "deleted-plugin")
	deletePlugin(t, ctx, ti, deleted)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(deleted.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	_, otherProjectID := createProjectContext(t, ctx, ti, authz.ScopeSkillWrite)
	otherProjectPlugin := createPlugin(t, ctx, ti, otherProjectID, "other-project-plugin")
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(otherProjectPlugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestSkillDistributionProjectIsolationAndArchiveRevocation(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "isolated-distribution", "Project one.")
	pluginA := createPlugin(t, ctx, ti, ti.projectID, "isolated-plugin-a")
	pluginB := createPlugin(t, ctx, ti, ti.projectID, "isolated-plugin-b")
	assistant := createAssistant(t, ctx, ti, ti.projectID, "isolated-assistant")
	_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(pluginA.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(pluginB.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	assistantCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()), authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()))
	_, err = ti.service.Distribute(assistantCtx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)

	otherCtx, _ := createProjectContext(t, ctx, ti, authz.ScopeSkillWrite, authz.ScopePluginWrite)
	_, err = ti.service.Distribute(otherCtx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(pluginA.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeNotFound)
	otherList, err := ti.service.ListDistributions(otherCtx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, otherList.Distributions)
	err = ti.service.Undistribute(otherCtx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(pluginA.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeNotFound)

	// Archiving a skill revokes every active edge, one undistribute audit per edge.
	undistributeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.NoError(t, ti.service.Archive(ctx, &gen.ArchivePayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	undistributeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeBefore+3, undistributeAfter)
	archiveUndistribute, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	archiveUndistributeSnapshot, err := audittest.DecodeAuditData(archiveUndistribute.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, created.Version.ID, archiveUndistributeSnapshot["ResolvedVersionID"])
	listed, err := ti.repo.ListActiveSkillDistributions(ctx, repo.ListActiveSkillDistributionsParams{ProjectID: ti.projectID, CursorCreatedAt: pgtype.Timestamptz{}, CursorID: uuid.NullUUID{}, PageLimit: 50})
	require.NoError(t, err)
	require.Empty(t, listed)
	err = ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(pluginA.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeNotFound)

	withoutDistribution := createSkill(t, ctx, ti, "archive-without-distribution", "No distribution.")
	require.NoError(t, ti.service.Archive(ctx, &gen.ArchivePayload{ID: withoutDistribution.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	undistributeFinal, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeAfter, undistributeFinal)
}

func TestSkillDistributionAuditSnapshotsAndNoOpDeltas(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "audit-distribution", "Sensitive summary.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "audit-plugin")
	distributeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)
	updateBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUpdateDistribution)
	require.NoError(t, err)
	undistributeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)

	distribution, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	distributeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)
	require.Equal(t, distributeBefore+1, distributeAfter)
	createRecord, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)
	require.Nil(t, createRecord.BeforeSnapshot)
	createSnapshot, err := audittest.DecodeAuditData(createRecord.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, distribution.ID, createSnapshot["ID"])
	require.Equal(t, created.Skill.ID, createSnapshot["SkillID"])
	require.Equal(t, plugin.ID.String(), createSnapshot["PluginID"])
	require.Equal(t, distribution.ResolvedVersionID, createSnapshot["ResolvedVersionID"])
	require.NotContains(t, createSnapshot, "Summary")

	unchanged, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, distribution.UpdatedAt, unchanged.UpdatedAt)
	distributeNoOp, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)
	require.Equal(t, distributeAfter, distributeNoOp)

	pinned, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &created.Version.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	updateAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUpdateDistribution)
	require.NoError(t, err)
	require.Equal(t, updateBefore+1, updateAfter)
	updateRecord, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillUpdateDistribution)
	require.NoError(t, err)
	updateBeforeSnapshot, err := audittest.DecodeAuditData(updateRecord.BeforeSnapshot)
	require.NoError(t, err)
	updateAfterSnapshot, err := audittest.DecodeAuditData(updateRecord.AfterSnapshot)
	require.NoError(t, err)
	require.Nil(t, updateBeforeSnapshot["PinnedVersionID"])
	require.Equal(t, created.Version.ID, updateAfterSnapshot["PinnedVersionID"])
	require.Equal(t, distribution.ResolvedVersionID, updateBeforeSnapshot["ResolvedVersionID"])
	require.Equal(t, pinned.ResolvedVersionID, updateAfterSnapshot["ResolvedVersionID"])
	require.Equal(t, distribution.CreatedByUserID, pinned.CreatedByUserID)

	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	undistributeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeBefore+1, undistributeAfter)
	undistributeRecord, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	undistributeBeforeSnapshot, err := audittest.DecodeAuditData(undistributeRecord.BeforeSnapshot)
	require.NoError(t, err)
	undistributeAfterSnapshot, err := audittest.DecodeAuditData(undistributeRecord.AfterSnapshot)
	require.NoError(t, err)
	require.Nil(t, undistributeBeforeSnapshot["RevokedAt"])
	require.NotNil(t, undistributeAfterSnapshot["RevokedAt"])

	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	undistributeNoOp, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeAfter, undistributeNoOp)
}

func TestSkillDistributionReadScopeAndWriteMutations(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "distribution-rbac", "Valid.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "rbac-plugin")
	readCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()))
	_, err := ti.service.ListDistributions(readCtx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	_, err = ti.service.Distribute(readCtx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	err = ti.service.Undistribute(readCtx, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
}

func TestSkillDistributionListPaginates(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "paginated-distribution", "Valid.")
	for _, name := range []string{"page-plugin-a", "page-plugin-b", "page-plugin-c"} {
		plugin := createPlugin(t, ctx, ti, ti.projectID, name)
		_, err := ti.service.Distribute(ctx, &gen.DistributePayload{
			ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil,
			SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		require.NoError(t, err)
	}

	first, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: nil, Limit: 2, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, first.Distributions, 2)
	require.NotNil(t, first.NextCursor)

	second, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: first.NextCursor, Limit: 2, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, second.Distributions, 1)
	require.Nil(t, second.NextCursor)
	require.Equal(t, "page-plugin-c", second.Distributions[0].PluginName)
	require.NotEqual(t, first.Distributions[0].ID, second.Distributions[0].ID)
	require.NotEqual(t, first.Distributions[1].ID, second.Distributions[0].ID)

	invalid := "not-a-cursor"
	_, err = ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Cursor: &invalid, Limit: 2, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestSkillReportsLastLoadOverMCPWithoutDistribution(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "mcp-linked-skill", "Served over MCP without a plugin.")
	skillID, err := uuid.Parse(created.Skill.ID)
	require.NoError(t, err)
	versionID, err := uuid.Parse(created.Version.ID)
	require.NoError(t, err)

	seenAt := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	written, err := mcpskills.NewResolver(testenv.NewLogger(t), ti.conn).RecordRead(ctx, mcpskills.Read{
		Entry: mcpskills.Entry{
			SkillID: skillID, ProjectID: ti.projectID, ProjectSlug: *ti.authContext.ProjectSlug, VersionID: versionID,
			Name: created.Skill.Name, Content: created.Version.Content, RawSHA256: created.Version.RawSha256,
			Frontmatter: nil,
		},
		UserID: ti.authContext.UserID, SessionID: "mcp-session-linked", SeenAt: seenAt,
	})
	require.NoError(t, err)
	require.True(t, written)

	distributions, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, distributions.Distributions)

	want := seenAt.Format(time.RFC3339)
	listed, err := ti.service.List(ctx, &gen.ListPayload{Cursor: nil, Limit: 10, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, listed.Skills, 1)
	require.Equal(t, &want, listed.Skills[0].LastLoadedOverMcpAt)
	details, err := ti.service.Get(ctx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, &want, details.Skill.LastLoadedOverMcpAt)
}

func TestSkillDistributionReportsLastLoadOverMCP(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "mcp-loaded-skill", "Served over MCP.")
	require.True(t, created.Version.SpecValid)
	pluginA := createPlugin(t, ctx, ti, ti.projectID, "mcp-loaded-plugin-a")

	listPayload := func() *gen.ListDistributionsPayload {
		return &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Cursor: nil, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}
	}
	distributePayload := func(pluginID uuid.UUID) *gen.DistributePayload {
		return &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(pluginID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}
	}

	// The skill's own list and get report the same per-skill value.
	requireSkillLoad := func(want *string) {
		t.Helper()
		listedSkills, err := ti.service.List(ctx, &gen.ListPayload{Cursor: nil, Limit: 10, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		require.NoError(t, err)
		require.Len(t, listedSkills.Skills, 1)
		require.Equal(t, want, listedSkills.Skills[0].LastLoadedOverMcpAt)
		details, err := ti.service.Get(ctx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		require.NoError(t, err)
		require.Equal(t, want, details.Skill.LastLoadedOverMcpAt)
	}
	requireSkillLoad(nil)

	distribution, err := ti.service.Distribute(ctx, distributePayload(pluginA.ID))
	require.NoError(t, err)
	require.Nil(t, distribution.LastLoadedOverMcpAt, "a skill no agent loaded over MCP reports no load")

	listed, err := ti.service.ListDistributions(ctx, listPayload())
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.Nil(t, listed.Distributions[0].LastLoadedOverMcpAt)

	// A hook-reported activation reconciled to the skill by name is not an
	// MCP load and must not surface here.
	skillID, err := uuid.Parse(created.Skill.ID)
	require.NoError(t, err)
	versionID, err := uuid.Parse(created.Version.ID)
	require.NoError(t, err)
	insertSkillObservation(t, ti, created.Skill.Name, "claude-code", "project", "", time.Now().UTC())
	reconciled, err := skills.ReconcileSkillObservations(ctx, ti.conn, ti.projectID, 10)
	require.NoError(t, err)
	require.Equal(t, 1, reconciled.Processed)
	observations, err := hooksrepo.New(ti.conn).ListSkillObservations(ctx, ti.projectID)
	require.NoError(t, err)
	require.Len(t, observations, 1)
	require.Equal(t, skillID, observations[0].SkillID.UUID)

	listed, err = ti.service.ListDistributions(ctx, listPayload())
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.Nil(t, listed.Distributions[0].LastLoadedOverMcpAt, "hook-reported activations do not count as MCP loads")
	requireSkillLoad(nil)

	// Two hosted MCP reads in different sessions: the newest one is reported.
	resolver := mcpskills.NewResolver(testenv.NewLogger(t), ti.conn)
	entry := mcpskills.Entry{
		SkillID: skillID, ProjectID: ti.projectID, ProjectSlug: *ti.authContext.ProjectSlug, VersionID: versionID,
		Name: created.Skill.Name, Content: created.Version.Content, RawSHA256: created.Version.RawSha256,
		Frontmatter: nil,
	}
	earlier := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	latest := earlier.Add(2 * time.Hour)
	written, err := resolver.RecordRead(ctx, mcpskills.Read{Entry: entry, UserID: ti.authContext.UserID, SessionID: "mcp-session-a", SeenAt: latest})
	require.NoError(t, err)
	require.True(t, written)
	written, err = resolver.RecordRead(ctx, mcpskills.Read{Entry: entry, UserID: ti.authContext.UserID, SessionID: "mcp-session-b", SeenAt: earlier})
	require.NoError(t, err)
	require.True(t, written)

	want := latest.Format(time.RFC3339)
	listed, err = ti.service.ListDistributions(ctx, listPayload())
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.NotNil(t, listed.Distributions[0].LastLoadedOverMcpAt)
	require.Equal(t, want, *listed.Distributions[0].LastLoadedOverMcpAt)
	requireSkillLoad(&want)

	// The load belongs to the skill, so an unchanged re-distribution and a
	// fresh distribution to another plugin both report it.
	unchanged, err := ti.service.Distribute(ctx, distributePayload(pluginA.ID))
	require.NoError(t, err)
	require.Equal(t, distribution.ID, unchanged.ID)
	require.NotNil(t, unchanged.LastLoadedOverMcpAt)
	require.Equal(t, want, *unchanged.LastLoadedOverMcpAt)

	pluginB := createPlugin(t, ctx, ti, ti.projectID, "mcp-loaded-plugin-b")
	second, err := ti.service.Distribute(ctx, distributePayload(pluginB.ID))
	require.NoError(t, err)
	require.NotEqual(t, distribution.ID, second.ID)
	require.NotNil(t, second.LastLoadedOverMcpAt)
	require.Equal(t, want, *second.LastLoadedOverMcpAt)

	listed, err = ti.service.ListDistributions(ctx, listPayload())
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 2)
	for _, row := range listed.Distributions {
		require.NotNil(t, row.LastLoadedOverMcpAt)
		require.Equal(t, want, *row.LastLoadedOverMcpAt)
	}
}

func TestAssistantSkillDistributionLifecycle(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	ctx = authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()),
		authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()),
	)
	created := createSkill(t, authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String())), ti, "assistant-skill", "First version.")
	assistant := createAssistant(t, ctx, ti, ti.projectID, "Assistant target")
	distributeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)

	distribution, err := ti.service.Distribute(ctx, &gen.DistributePayload{
		ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), PinnedVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, "assistant", distribution.Channel)
	require.Equal(t, assistant.ID.String(), *distribution.AssistantID)
	require.Equal(t, assistant.Name, *distribution.AssistantName)
	require.Nil(t, distribution.PluginID)
	require.Nil(t, distribution.PluginName)
	require.Equal(t, created.Version.ID, distribution.ResolvedVersionID)
	distributeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)
	require.Equal(t, distributeBefore+1, distributeAfter)
	auditEntry, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillDistribute)
	require.NoError(t, err)
	auditSnapshot, err := audittest.DecodeAuditData(auditEntry.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, assistant.ID.String(), auditSnapshot["AssistantID"])
	require.Nil(t, auditSnapshot["PluginID"])

	unchanged, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, distribution.ID, unchanged.ID)
	require.Equal(t, distribution.UpdatedAt, unchanged.UpdatedAt)

	details, err := ti.service.Get(ctx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.EqualValues(t, 1, details.AssistantCount)

	listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Empty(t, listed.Distributions)

	writeCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String()))
	second, err := recordNextVersion(writeCtx, ti.service, &nextVersionPayload{ID: created.Skill.ID, Content: skillManifest("assistant-skill", "Second version.", "second"), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	tracked, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, second.Version.ID, tracked.ResolvedVersionID)

	pinned, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), PinnedVersionID: &created.Version.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, created.Version.ID, pinned.ResolvedVersionID)
	require.Equal(t, created.Version.ID, *pinned.PinnedVersionID)

	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	details, err = ti.service.Get(ctx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Zero(t, details.AssistantCount)

	recreated, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotEqual(t, distribution.ID, recreated.ID)
	deleteAssistant(t, ctx, ti, ti.projectID, assistant.ID)
	details, err = ti.service.Get(ctx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Zero(t, details.AssistantCount)
}

func TestAssistantSkillDistributionTargetValidationAndRBAC(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "assistant-target-validation", "Valid.")
	assistant := createAssistant(t, ctx, ti, ti.projectID, "Validation target")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "validation-plugin")

	_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new("bad"), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	readOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()))
	_, err = ti.service.Distribute(readOnly, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	projectOnly := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()))
	_, err = ti.service.Distribute(projectOnly, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	both := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()), authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()))
	_, err = ti.service.Distribute(both, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)

	deleted := createAssistant(t, ctx, ti, ti.projectID, "Deleted target")
	deleteAssistant(t, ctx, ti, ti.projectID, deleted.ID)
	_, err = ti.service.Distribute(both, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(deleted.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, otherProjectID := createProjectContext(t, ctx, ti, authz.ScopeProjectWrite, authz.ScopeSkillRead)
	foreign := createAssistant(t, ctx, ti, otherProjectID, "Foreign target")
	_, err = ti.service.Distribute(both, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(foreign.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	// Plugin distribution uses its own write grant, separate from assistant access.
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
}

// A skill distributed to a plugin changes that plugin's package contents, so
// the distribution must enqueue a republish for its project rather than wait
// for the hourly rollout sweep. Assistant-channel distributions publish
// nothing and must stay silent.
func TestSkillDistributionSignalsPluginRepublish(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "republished-skill", "First valid version.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "republish-plugin")

	_, err := ti.service.Distribute(ctx, &gen.DistributePayload{
		ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, []uuid.UUID{ti.projectID}, ti.publisher.recorded())

	// Re-distributing with a pin rewrites the distribution, so the package
	// content moves and the republish must fire again.
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{
		ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &created.Version.ID,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, ti.publisher.recorded(), 2)

	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{
		ID: created.Skill.ID, PluginID: new(plugin.ID.String()),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	}))
	require.Len(t, ti.publisher.recorded(), 3)

	assistantCtx := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()),
		authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()),
	)
	assistant := createAssistant(t, assistantCtx, ti, ti.projectID, "Assistant target")
	_, err = ti.service.Distribute(assistantCtx, &gen.DistributePayload{
		ID: created.Skill.ID, AssistantID: new(assistant.ID.String()), PinnedVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Len(t, ti.publisher.recorded(), 3, "an assistant distribution publishes no package")
}

func TestSupportSkillDistributionDoesNotPublishMarketplace(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "local-skill", "Version one.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "package")
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	supportAuth := *ac
	supportAuth.IsAdmin = true
	supportAuth.SupportOrganizationID = ac.ActiveOrganizationID
	support := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
	require.True(t, contextvalues.IsSupportSession(support))
	distribute := &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())}
	undistribute := &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())}
	_, err := ti.service.Distribute(support, distribute)
	require.NoError(t, err)
	require.NoError(t, ti.service.Undistribute(support, undistribute))
	_, err = ti.service.Distribute(support, distribute)
	require.NoError(t, err)
	require.Empty(t, ti.publisher.recorded(), "disconnected support writes never signal a publish")

	_, err = pluginsrepo.New(ti.conn).UpsertGitHubConnection(ctx, pluginsrepo.UpsertGitHubConnectionParams{
		ProjectID: ti.projectID, OrganizationID: conv.ToPGText(ac.ActiveOrganizationID),
		InstallationID: 1, RepoOwner: "owner", RepoName: "package",
	})
	require.NoError(t, err)
	var refusal *oops.ShareableError
	err = ti.service.Undistribute(support, undistribute)
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	distribute.PinnedVersionID = &created.Version.ID
	_, err = ti.service.Distribute(support, distribute)
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	_, err = recordNextVersion(support, ti.service, &nextVersionPayload{ID: created.Skill.ID, Content: skillManifest("local-skill", "Version two.", "Version two.")})
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, oops.CodeForbidden, refusal.Code)
	local := createSkill(t, ctx, ti, "undistributed-skill", "Version one.")
	_, err = recordNextVersion(support, ti.service, &nextVersionPayload{ID: local.Skill.ID, Content: skillManifest("undistributed-skill", "Version two.", "Version two.")})
	require.NoError(t, err, "an undistributed skill can still be edited")
	require.Empty(t, ti.publisher.recorded())
}

func TestSkillDistributionScopedWrite(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "scoped-distribution", "Scoped distribution.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "scoped-target")
	scoped := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeSkillWrite, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindSkill,
		authz.SelectorKeyResourceID:   created.Skill.ID,
	}))
	_, err := ti.service.Distribute(scoped, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
	requireOopsCode(t, err, oops.CodeForbidden)
	requireOopsCode(t, ti.service.Undistribute(scoped, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())}), oops.CodeForbidden)
}

func TestSkillScopedReads(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "scoped-reads", "Scoped reads.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "scoped-reads-target")
	distribution, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
	require.NoError(t, err)
	scoped := authztest.WithExactGrants(t, ctx, authz.NewGrantWithSelector(authz.ScopeSkillRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindSkill,
		authz.SelectorKeyResourceID:   created.Skill.ID,
	}))
	got, err := ti.service.Get(scoped, &gen.GetPayload{ID: created.Skill.ID})
	require.NoError(t, err)
	require.Equal(t, created.Skill.ID, got.Skill.ID)
	listed, err := ti.service.ListDistributions(scoped, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.Equal(t, distribution.ID, listed.Distributions[0].ID)
	_, err = ti.service.ListDistributions(scoped, &gen.ListDistributionsPayload{Limit: 50})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.ListDistributions(scoped, &gen.ListDistributionsPayload{PluginID: new(plugin.ID.String()), Limit: 50})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.List(scoped, &gen.ListPayload{Limit: 50})
	requireOopsCode(t, err, oops.CodeForbidden)
}

//nolint:paralleltest,tparallel // Subtests mutate the same distribution edge and verify its state.
func TestSkillDistributionScopedAuthorizationBoundaries(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "scoped-boundaries", "Scoped boundaries.")
	other := createSkill(t, ctx, ti, "other-scoped-skill", "Other skill.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "scoped-boundary-target")
	grant := func(scope authz.Scope, resourceID string) authz.Grant {
		return authz.NewGrantWithSelector(scope, authz.Selector{
			authz.SelectorKeyResourceKind: authz.ResourceKindSkill,
			authz.SelectorKeyResourceID:   resourceID,
		})
	}
	for _, tc := range []struct {
		name        string
		grants      []authz.Grant
		read, write bool
	}{
		{name: "skill write alone", grants: []authz.Grant{authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String())}, read: true},
		{name: "plugin write alone", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String())}},
		{name: "plugin write and skill read", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String()), grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true, write: true},
		{name: "other project plugin write", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, uuid.NewString()), grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true},
		{name: "admin and skill read", grants: []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, ti.authContext.ActiveOrganizationID), grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true, write: true},
		{name: "plugin blocked overrides admin", grants: []authz.Grant{authz.NewGrant(authz.ScopeOrgAdmin, ti.authContext.ActiveOrganizationID), authz.NewGrant(authz.ScopePluginBlockedWrite, ti.projectID.String()), grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true},
		{name: "plugin blocked overrides plugin write", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String()), authz.NewGrant(authz.ScopePluginBlockedWrite, ti.projectID.String()), grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true},
		{name: "admin blocked overrides plugin write", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String()), authz.NewGrant(authz.ScopeOrgBlockedAdmin, ti.authContext.ActiveOrganizationID), grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true},
		{name: "skill read blocked", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String()), authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()), grant(authz.ScopeSkillBlockedRead, created.Skill.ID)}},
		{name: "skill write blocked does not block distribution", grants: []authz.Grant{authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String()), grant(authz.ScopeSkillRead, created.Skill.ID), grant(authz.ScopeSkillBlockedWrite, created.Skill.ID)}, read: true, write: true},
		{name: "project read only", grants: []authz.Grant{authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String())}, read: true},
		{name: "resource read only", grants: []authz.Grant{grant(authz.ScopeSkillRead, created.Skill.ID)}, read: true},
		{name: "other skill", grants: []authz.Grant{grant(authz.ScopeSkillWrite, other.Skill.ID)}},
		{name: "other skill write with project read", grants: []authz.Grant{authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()), grant(authz.ScopeSkillWrite, other.Skill.ID)}, read: true},
		{name: "other project", grants: []authz.Grant{authz.NewGrant(authz.ScopeSkillWrite, uuid.NewString())}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, grant := range tc.grants {
				require.NoError(t, authz.ValidateSelector(grant.Scope, grant.Selector))
			}
			scoped := authztest.WithExactGrants(t, ctx, tc.grants...)
			_, err := ti.service.Get(scoped, &gen.GetPayload{ID: created.Skill.ID})
			if tc.read {
				require.NoError(t, err)
			} else {
				requireOopsCode(t, err, oops.CodeForbidden)
			}
			_, err = ti.service.ListDistributions(scoped, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Limit: 50})
			if tc.read {
				require.NoError(t, err)
			} else {
				requireOopsCode(t, err, oops.CodeForbidden)
			}
			// Keep an active edge so denied removal is also checked against real data.
			_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
			require.NoError(t, err)
			_, err = ti.service.Distribute(scoped, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
			if tc.write {
				require.NoError(t, err)
			} else {
				requireOopsCode(t, err, oops.CodeForbidden)
			}
			err = ti.service.Undistribute(scoped, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
			if tc.write {
				require.NoError(t, err)
			} else {
				requireOopsCode(t, err, oops.CodeForbidden)
				listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Limit: 50})
				require.NoError(t, err)
				require.Len(t, listed.Distributions, 1)
			}
		})
	}
}

//nolint:paralleltest,tparallel // Subtests mutate the same distribution edge and verify its state.
func TestAssistantDistributionPreservesProjectWriteAndSkillRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String()), authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()))
	created := createSkill(t, ctx, ti, "assistant-scoped-boundaries", "Assistant scoped boundaries.")
	assistant := createAssistant(t, ctx, ti, ti.projectID, "Scoped assistant target")
	skillRead := authz.NewGrantWithSelector(authz.ScopeSkillRead, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindSkill,
		authz.SelectorKeyResourceID:   created.Skill.ID,
	})
	skillWrite := skillRead
	skillWrite.Scope = authz.ScopeSkillWrite
	for _, tc := range []struct {
		name    string
		grants  []authz.Grant
		allowed bool
	}{
		{name: "scoped read and project write", grants: []authz.Grant{skillRead, authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())}, allowed: true},
		{name: "scoped skill write only", grants: []authz.Grant{skillWrite}},
		{name: "project write only", grants: []authz.Grant{authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String())}},
		{name: "other project write", grants: []authz.Grant{skillRead, authz.NewGrant(authz.ScopeProjectWrite, uuid.NewString())}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, grant := range tc.grants {
				require.NoError(t, authz.ValidateSelector(grant.Scope, grant.Selector))
			}
			scoped := authztest.WithExactGrants(t, ctx, tc.grants...)
			_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String())})
			require.NoError(t, err)
			_, err = ti.service.Distribute(scoped, &gen.DistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String())})
			if tc.allowed {
				require.NoError(t, err)
			} else {
				requireOopsCode(t, err, oops.CodeForbidden)
			}
			err = ti.service.Undistribute(scoped, &gen.UndistributePayload{ID: created.Skill.ID, AssistantID: new(assistant.ID.String())})
			if tc.allowed {
				require.NoError(t, err)
			} else {
				requireOopsCode(t, err, oops.CodeForbidden)
			}
		})
	}
}

//nolint:paralleltest,tparallel // The parent verifies the shared distribution after all denied operations.
func TestSkillScopedAccessRejectsMismatchedOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "org-isolated-skill", "Organization isolation.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "org-isolated-target")
	_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
	require.NoError(t, err)

	authContext := *ti.authContext
	authContext.ActiveOrganizationID = "other-skills-org-" + uuid.NewString()
	mismatched := contextvalues.SetAuthContext(ctx, &authContext)
	mismatched = authztest.WithExactGrants(t, mismatched, authz.NewGrant(authz.ScopeSkillWrite, created.Skill.ID))
	// Enable skills explicitly so feature gating cannot substitute for ownership.
	ti.features.UpdateFeatureCache(mismatched, authContext.ActiveOrganizationID, productfeatures.FeatureSkills, true)

	t.Run("get", func(t *testing.T) {
		_, err := ti.service.Get(mismatched, &gen.GetPayload{ID: created.Skill.ID})
		requireOopsCode(t, err, oops.CodeForbidden)
	})
	t.Run("list distributions", func(t *testing.T) {
		_, err := ti.service.ListDistributions(mismatched, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Limit: 50})
		requireOopsCode(t, err, oops.CodeForbidden)
	})
	t.Run("distribute", func(t *testing.T) {
		_, err := ti.service.Distribute(mismatched, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
		requireOopsCode(t, err, oops.CodeForbidden)
	})
	t.Run("undistribute", func(t *testing.T) {
		err := ti.service.Undistribute(mismatched, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
		requireOopsCode(t, err, oops.CodeForbidden)
	})
	listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Limit: 50})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
}

//nolint:paralleltest,tparallel // Subtests mutate the same distribution edge and verify its state.
func TestSkillScopedExclusionsOverrideProjectAllow(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "excluded-skill", "Explicit exclusions.")
	plugin := createPlugin(t, ctx, ti, ti.projectID, "excluded-target")
	for _, blocked := range []authz.Scope{authz.ScopeSkillBlockedRead, authz.ScopeSkillBlockedWrite} {
		t.Run(string(blocked), func(t *testing.T) {
			_, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
			require.NoError(t, err)
			scoped := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String()), authz.NewGrant(blocked, created.Skill.ID))
			_, err = ti.service.Get(scoped, &gen.GetPayload{ID: created.Skill.ID})
			if blocked == authz.ScopeSkillBlockedRead {
				requireOopsCode(t, err, oops.CodeForbidden)
			} else {
				require.NoError(t, err)
			}
			_, err = ti.service.ListDistributions(scoped, &gen.ListDistributionsPayload{SkillID: &created.Skill.ID, Limit: 50})
			if blocked == authz.ScopeSkillBlockedRead {
				requireOopsCode(t, err, oops.CodeForbidden)
			} else {
				require.NoError(t, err)
			}
			_, err = ti.service.Distribute(scoped, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
			requireOopsCode(t, err, oops.CodeForbidden)
			err = ti.service.Undistribute(scoped, &gen.UndistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String())})
			requireOopsCode(t, err, oops.CodeForbidden)
		})
	}
}

func TestSkillScopedGrantCannotCrossProjectLookup(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	local := createSkill(t, ctx, ti, "local-scoped-skill", "Local skill.")
	otherCtx, otherProjectID := createProjectContext(t, ctx, ti, authz.ScopeSkillWrite, authz.ScopePluginWrite)
	foreign := createSkill(t, otherCtx, ti, "foreign-scoped-skill", "Foreign skill.")
	foreignPlugin := createPlugin(t, otherCtx, ti, otherProjectID, "foreign-scoped-target")
	_, err := ti.service.Distribute(otherCtx, &gen.DistributePayload{ID: foreign.Skill.ID, PluginID: new(foreignPlugin.ID.String())})
	require.NoError(t, err)
	plugin := createPlugin(t, ctx, ti, ti.projectID, "local-scoped-target")
	// Even a valid exact grant to a foreign skill cannot bypass the project lookup.
	scoped := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeSkillRead, local.Skill.ID),
		authz.NewGrant(authz.ScopePluginWrite, ti.projectID.String()),
		authz.NewGrant(authz.ScopeSkillRead, foreign.Skill.ID),
	)
	_, err = ti.service.Get(scoped, &gen.GetPayload{ID: local.Skill.ID})
	require.NoError(t, err)
	_, err = ti.service.Get(scoped, &gen.GetPayload{ID: foreign.Skill.ID})
	requireOopsCode(t, err, oops.CodeNotFound)
	listed, err := ti.service.ListDistributions(scoped, &gen.ListDistributionsPayload{SkillID: &foreign.Skill.ID, Limit: 50})
	require.NoError(t, err)
	require.Empty(t, listed.Distributions, "project filter must hide existing foreign distributions")
	_, err = ti.service.Distribute(scoped, &gen.DistributePayload{ID: foreign.Skill.ID, PluginID: new(plugin.ID.String())})
	requireOopsCode(t, err, oops.CodeNotFound)
	err = ti.service.Undistribute(scoped, &gen.UndistributePayload{ID: foreign.Skill.ID, PluginID: new(plugin.ID.String())})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestSkillWithAuthoredVersionDoesNotDistributeCapturedVersion(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	plugin := createPlugin(t, ctx, ti, ti.projectID, "authored-only-plugin")
	invalidAuthored := "---\nname: authored-invalid\ndescription: Authored summary.\ncompatibility: \"\"\n---\n\n# Authored body\n"
	created, err := ti.service.Create(ctx, &gen.CreatePayload{
		Content: invalidAuthored, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.False(t, created.Version.SpecValid)

	captured, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("authored-invalid", "Captured summary.", "# Captured body"))
	require.NoError(t, err)
	require.True(t, captured.CreatedVersion)
	capturedVersion, err := ti.repo.GetProjectSkillVersion(ctx, repo.GetProjectSkillVersionParams{
		ProjectID: ti.projectID, SkillVersionID: captured.SkillVersionID,
	})
	require.NoError(t, err)
	require.True(t, capturedVersion.SpecValid)

	_, err = ti.repo.GetLatestValidSkillVersion(ctx, repo.GetLatestValidSkillVersionParams{
		ProjectID: ti.projectID, SkillID: uuid.MustParse(created.Skill.ID),
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	got, err := ti.service.Get(ctx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.False(t, got.Skill.HasValidVersion)
	require.Equal(t, created.Version.ID, got.LatestVersion.ID)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	// An explicit pin is the owner's choice and resolves to the pinned version.
	pinnedID := captured.SkillVersionID.String()
	pinned, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: created.Skill.ID, PluginID: new(plugin.ID.String()), PinnedVersionID: &pinnedID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, pinnedID, pinned.ResolvedVersionID)

	// A spec-valid authored version is distributable.
	authored, err := recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: created.Skill.ID, Content: skillManifest("authored-invalid", "Authored fix.", "# Authored fix"),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.True(t, authored.Version.SpecValid)
	latest, err := ti.repo.GetLatestValidSkillVersion(ctx, repo.GetLatestValidSkillVersionParams{
		ProjectID: ti.projectID, SkillID: uuid.MustParse(created.Skill.ID),
	})
	require.NoError(t, err)
	require.Equal(t, authored.Version.ID, latest.String())
	require.True(t, authored.Skill.HasValidVersion)

	// A skill with only captured versions distributes its newest captured version.
	capturedOnly, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("captured-only", "Captured only.", "# Captured only"))
	require.NoError(t, err)
	capturedOnlyLatest, err := ti.repo.GetLatestValidSkillVersion(ctx, repo.GetLatestValidSkillVersionParams{
		ProjectID: ti.projectID, SkillID: capturedOnly.SkillID,
	})
	require.NoError(t, err)
	require.Equal(t, capturedOnly.SkillVersionID, capturedOnlyLatest)
}

// pluginSkillVersions maps each plugin carrying skillID to the version its
// package serves, as plugin generation resolves it.
func pluginSkillVersions(t *testing.T, ctx context.Context, ti *testInstance, skillName string) map[uuid.UUID]uuid.UUID {
	t.Helper()
	rows, err := pluginsrepo.New(ti.conn).ListPluginSkillsForProject(ctx, pluginsrepo.ListPluginSkillsForProjectParams{ProjectID: ti.projectID, PluginIds: nil})
	require.NoError(t, err)
	served := map[uuid.UUID]uuid.UUID{}
	for _, row := range rows {
		if row.SkillName == skillName {
			served[row.PluginID] = row.SkillVersionID
		}
	}
	return served
}

func TestDistributionWithoutServableVersionStaysManageable(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	assistantCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillRead, ti.projectID.String()), authz.NewGrant(authz.ScopeProjectWrite, ti.projectID.String()))
	captured, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("unservable-skill", "Captured summary.", "# Captured body"))
	require.NoError(t, err)
	skillID := captured.SkillID.String()
	trackingA := createPlugin(t, ctx, ti, ti.projectID, "unservable-tracking-a")
	trackingB := createPlugin(t, ctx, ti, ti.projectID, "unservable-tracking-b")
	pinnedPlugin := createPlugin(t, ctx, ti, ti.projectID, "unservable-pinned")
	assistant := createAssistant(t, ctx, ti, ti.projectID, "unservable-assistant")
	for _, plugin := range []pluginsrepo.Plugin{trackingA, trackingB} {
		_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: skillID, PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		require.NoError(t, err)
	}
	pinnedID := captured.SkillVersionID.String()
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: skillID, PluginID: new(pinnedPlugin.ID.String()), PinnedVersionID: &pinnedID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	_, err = ti.service.Distribute(assistantCtx, &gen.DistributePayload{ID: skillID, AssistantID: new(assistant.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, map[uuid.UUID]uuid.UUID{
		trackingA.ID: captured.SkillVersionID, trackingB.ID: captured.SkillVersionID, pinnedPlugin.ID: captured.SkillVersionID,
	}, pluginSkillVersions(t, ctx, ti, "unservable-skill"))

	// An authored version that is not spec-valid leaves the unpinned
	// distributions with nothing to serve; the pin still serves its version.
	authored, err := recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: skillID, Content: "---\nname: unservable-skill\ndescription: Authored summary.\ncompatibility: \"\"\n---\n\n# Authored body\n",
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.False(t, authored.Version.SpecValid)
	require.False(t, authored.Skill.HasValidVersion)
	require.Equal(t, map[uuid.UUID]uuid.UUID{pinnedPlugin.ID: captured.SkillVersionID}, pluginSkillVersions(t, ctx, ti, "unservable-skill"))
	// The assistant attachment stays visible to management with no resolved
	// version, and its attached-skill content no longer loads.
	assistantSkills, err := assistantsrepo.New(ti.conn).LoadAssistantSkills(ctx, assistantsrepo.LoadAssistantSkillsParams{AssistantIds: []uuid.UUID{assistant.ID}, ProjectID: ti.projectID})
	require.NoError(t, err)
	require.Len(t, assistantSkills, 1)
	require.Equal(t, uuid.Nil, assistantSkills[0].ResolvedVersionID)
	_, err = assistantsrepo.New(ti.conn).LoadAttachedAssistantSkill(ctx, assistantsrepo.LoadAttachedAssistantSkillParams{AssistantID: conv.ToNullUUID(assistant.ID), ProjectID: ti.projectID, Name: "unservable-skill"})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: skillID, PluginID: new(trackingA.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)

	listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{SkillID: &skillID, Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 3)
	resolvedByPlugin := map[string]*string{}
	for _, distribution := range listed.Distributions {
		resolvedByPlugin[distribution.PluginID] = distribution.ResolvedVersionID
	}
	require.Nil(t, resolvedByPlugin[trackingA.ID.String()])
	require.Nil(t, resolvedByPlugin[trackingB.ID.String()])
	require.Equal(t, &pinnedID, resolvedByPlugin[pinnedPlugin.ID.String()])

	// Undistribute revokes the unresolved distribution and records it.
	undistributeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.NoError(t, ti.service.Undistribute(ctx, &gen.UndistributePayload{ID: skillID, PluginID: new(trackingA.ID.String()), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	undistributeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeBefore+1, undistributeAfter)
	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	beforeSnapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	require.Nil(t, beforeSnapshot["ResolvedVersionID"])
	require.Nil(t, beforeSnapshot["RevokedAt"])
	afterSnapshot, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.NotNil(t, afterSnapshot["RevokedAt"])

	// Deleting the assistant revokes its unresolved distribution too.
	revokedByAssistant, err := assistantsrepo.New(ti.conn).RevokeSkillDistributionsByAssistant(ctx, assistantsrepo.RevokeSkillDistributionsByAssistantParams{
		ProjectID: ti.projectID, AssistantID: uuid.NullUUID{UUID: assistant.ID, Valid: true},
	})
	require.NoError(t, err)
	require.Len(t, revokedByAssistant, 1)
	require.Equal(t, uuid.Nil, revokedByAssistant[0].ResolvedVersionID)

	// Archive revokes the remaining unresolved and pinned distributions.
	require.NoError(t, ti.service.Archive(ctx, &gen.ArchivePayload{ID: skillID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil}))
	undistributeFinal, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeAfter+2, undistributeFinal)
	remaining, err := ti.repo.ListActiveSkillDistributions(ctx, repo.ListActiveSkillDistributionsParams{ProjectID: ti.projectID, SkillID: conv.ToNullUUID(captured.SkillID), CursorCreatedAt: pgtype.Timestamptz{}, CursorID: uuid.NullUUID{}, PageLimit: 50})
	require.NoError(t, err)
	require.Empty(t, remaining)
}

func TestPluginRevocationReturnsDistributionWithoutServableVersion(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	captured, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("unservable-plugin-skill", "Captured.", "# Captured"))
	require.NoError(t, err)
	plugin := createPlugin(t, ctx, ti, ti.projectID, "unservable-revoked-plugin")
	_, err = ti.service.Distribute(ctx, &gen.DistributePayload{ID: captured.SkillID.String(), PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	_, err = recordNextVersion(ctx, ti.service, &nextVersionPayload{
		ID: captured.SkillID.String(), Content: "---\nname: unservable-plugin-skill\ndescription: Authored.\ncompatibility: \"\"\n---\n\n# Authored\n",
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)

	revoked, err := pluginsrepo.New(ti.conn).RevokeSkillDistributionsByPlugin(ctx, pluginsrepo.RevokeSkillDistributionsByPluginParams{
		ProjectID: ti.projectID, PluginID: uuid.NullUUID{UUID: plugin.ID, Valid: true},
	})
	require.NoError(t, err)
	require.Len(t, revoked, 1)
	require.Equal(t, uuid.Nil, revoked[0].ResolvedVersionID)
}

func TestCaptureOnlySkillKeepsServingCapturedVersion(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	first, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("capture-only-served", "First.", "# First"))
	require.NoError(t, err)
	plugin := createPlugin(t, ctx, ti, ti.projectID, "capture-only-served-plugin")
	distribution, err := ti.service.Distribute(ctx, &gen.DistributePayload{ID: first.SkillID.String(), PluginID: new(plugin.ID.String()), PinnedVersionID: nil, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, first.SkillVersionID.String(), distribution.ResolvedVersionID)
	require.Equal(t, map[uuid.UUID]uuid.UUID{plugin.ID: first.SkillVersionID}, pluginSkillVersions(t, ctx, ti, "capture-only-served"))

	second, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, capturedManifest("capture-only-served", "Second.", "# Second"))
	require.NoError(t, err)
	require.True(t, second.CreatedVersion)
	require.Equal(t, map[uuid.UUID]uuid.UUID{plugin.ID: second.SkillVersionID}, pluginSkillVersions(t, ctx, ti, "capture-only-served"))
	listed, err := ti.service.ListDistributions(ctx, &gen.ListDistributionsPayload{PluginID: new(plugin.ID.String()), Limit: 50, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Len(t, listed.Distributions, 1)
	require.Equal(t, new(second.SkillVersionID.String()), listed.Distributions[0].ResolvedVersionID)
	got, err := ti.service.Get(ctx, &gen.GetPayload{ID: first.SkillID.String(), SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.True(t, got.Skill.HasValidVersion)
}
