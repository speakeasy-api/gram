package plugins_test

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/plugins"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	skillsrepo "github.com/speakeasy-api/gram/server/internal/skills/repo"
)

func TestPluginsService_DeletePluginRevokesSkillDistributions(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID

	doomed, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Doomed Plugin"})
	require.NoError(t, err)
	kept, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Kept Plugin"})
	require.NoError(t, err)

	skills := skillsrepo.New(ti.conn)
	skill, err := skills.CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID:   projectID,
		Name:        "revoked-on-plugin-delete",
		DisplayName: "revoked-on-plugin-delete",
		Summary:     pgtype.Text{},
	})
	require.NoError(t, err)
	version, err := skills.CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
		Content:          "---\nname: revoked-on-plugin-delete\ndescription: d\n---\n\nbody\n",
		CanonicalSha256:  uuid.NewString(),
		RawSha256:        uuid.NewString(),
		Description:      pgtype.Text{},
		Metadata:         []byte(`{}`),
		SpecValid:        true,
		ValidationErrors: []byte(`[]`),
		CreatedByUserID:  authCtx.UserID,
		ProjectID:        projectID,
		SkillID:          skill.ID,
	})
	require.NoError(t, err)
	for _, plugin := range []string{doomed.ID, kept.ID} {
		_, err = skills.CreateSkillDistribution(ctx, skillsrepo.CreateSkillDistributionParams{
			PluginID:        uuid.NullUUID{UUID: uuid.MustParse(plugin), Valid: true},
			AssistantID:     uuid.NullUUID{},
			PinnedVersionID: uuid.NullUUID{},
			Channel:         "plugin",
			CreatedByUserID: authCtx.UserID,
			ProjectID:       projectID,
			SkillID:         skill.ID,
		})
		require.NoError(t, err)
	}

	undistributeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.NoError(t, ti.service.DeletePlugin(ctx, &gen.DeletePluginPayload{ID: doomed.ID}))

	active, err := skills.ListActiveSkillDistributions(ctx, skillsrepo.ListActiveSkillDistributionsParams{ProjectID: projectID, CursorCreatedAt: pgtype.Timestamptz{}, CursorID: uuid.NullUUID{}, PageLimit: 50})
	require.NoError(t, err)
	require.Len(t, active, 1)
	require.Equal(t, uuid.MustParse(kept.ID), active[0].SkillDistribution.PluginID.UUID)

	undistributeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	require.Equal(t, undistributeBefore+1, undistributeAfter)
	auditRecord, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionSkillUndistribute)
	require.NoError(t, err)
	auditSnapshot, err := audittest.DecodeAuditData(auditRecord.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, version.ID.String(), auditSnapshot["ResolvedVersionID"])
}

func TestListPluginSkillsForProjectResolvesContent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Skill Carrier"})
	require.NoError(t, err)
	pluginID := uuid.MustParse(plugin.ID)

	skills := skillsrepo.New(ti.conn)
	makeSkill := func(name string) skillsrepo.Skill {
		skill, err := skills.CreateSkill(ctx, skillsrepo.CreateSkillParams{
			ProjectID:   projectID,
			Name:        name,
			DisplayName: name,
			Summary:     pgtype.Text{},
		})
		require.NoError(t, err)
		return skill
	}
	makeVersion := func(skillID uuid.UUID, content string, valid bool) skillsrepo.SkillVersion {
		version, err := skills.CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
			Content:          content,
			CanonicalSha256:  uuid.NewString(),
			RawSha256:        uuid.NewString(),
			Description:      pgtype.Text{},
			Metadata:         []byte(`{}`),
			SpecValid:        valid,
			ValidationErrors: []byte(`[]`),
			CreatedByUserID:  authCtx.UserID,
			ProjectID:        projectID,
			SkillID:          skillID,
		})
		require.NoError(t, err)
		return version
	}
	distribute := func(skillID uuid.UUID, pinned uuid.NullUUID) {
		_, err := skills.CreateSkillDistribution(ctx, skillsrepo.CreateSkillDistributionParams{
			PluginID:        uuid.NullUUID{UUID: pluginID, Valid: true},
			AssistantID:     uuid.NullUUID{},
			PinnedVersionID: pinned,
			Channel:         "plugin",
			CreatedByUserID: authCtx.UserID,
			ProjectID:       projectID,
			SkillID:         skillID,
		})
		require.NoError(t, err)
	}

	// Latest-tracking distribution resolves to the newest valid version.
	tracked := makeSkill("tracked")
	makeVersion(tracked.ID, "tracked-v1", true)
	makeVersion(tracked.ID, "tracked-v2", true)
	distribute(tracked.ID, uuid.NullUUID{})

	// Pinned distribution stays on its pinned version despite newer ones.
	pinned := makeSkill("pinned")
	pinnedVersion := makeVersion(pinned.ID, "pinned-v1", true)
	makeVersion(pinned.ID, "pinned-v2", true)
	distribute(pinned.ID, uuid.NullUUID{UUID: pinnedVersion.ID, Valid: true})

	// A skill with no valid version resolves to nothing and is dropped.
	invalidOnly := makeSkill("invalid-only")
	makeVersion(invalidOnly.ID, "broken", false)
	distribute(invalidOnly.ID, uuid.NullUUID{})

	// Revoked distributions are excluded.
	revoked := makeSkill("revoked")
	makeVersion(revoked.ID, "revoked-v1", true)
	distribute(revoked.ID, uuid.NullUUID{})
	_, err = skills.RevokeActiveSkillDistribution(ctx, skillsrepo.RevokeActiveSkillDistributionParams{
		ProjectID:   projectID,
		SkillID:     revoked.ID,
		PluginID:    uuid.NullUUID{UUID: pluginID, Valid: true},
		AssistantID: uuid.NullUUID{},
		Channel:     "plugin",
	})
	require.NoError(t, err)

	rows, err := pluginsrepo.New(ti.conn).ListPluginSkillsForProject(ctx, pluginsrepo.ListPluginSkillsForProjectParams{ProjectID: projectID, PluginIds: nil})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	require.Equal(t, "pinned", rows[0].SkillName)
	require.Equal(t, "pinned-v1", rows[0].SkillContent)
	require.Equal(t, "tracked", rows[1].SkillName)
	require.Equal(t, "tracked-v2", rows[1].SkillContent)
	require.Equal(t, pluginID, rows[0].PluginID)
	require.Equal(t, plugin.Slug, rows[0].PluginSlug)

	listed, err := ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	var skillCount *int64
	for _, listedPlugin := range listed.Plugins {
		if listedPlugin.ID == plugin.ID {
			skillCount = listedPlugin.SkillCount
			break
		}
	}
	require.NotNil(t, skillCount)
	require.EqualValues(t, 2, *skillCount)

	// GetPlugin also returns the correct skill count (AGE-3333)
	gotPlugin, err := ti.service.GetPlugin(ctx, &gen.GetPluginPayload{ID: plugin.ID})
	require.NoError(t, err)
	require.NotNil(t, gotPlugin.SkillCount)
	require.EqualValues(t, 2, *gotPlugin.SkillCount)
}

func TestDownloadPluginPackageCarriesSkillSupportingFiles(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestPluginsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectID := *authCtx.ProjectID

	plugin, err := ti.service.CreatePlugin(ctx, &gen.CreatePluginPayload{Name: "Directory Carrier"})
	require.NoError(t, err)
	pluginID := uuid.MustParse(plugin.ID)

	skills := skillsrepo.New(ti.conn)
	skill, err := skills.CreateSkill(ctx, skillsrepo.CreateSkillParams{
		ProjectID: projectID, Name: "pdf-tools", DisplayName: "PDF tools", Summary: pgtype.Text{},
	})
	require.NoError(t, err)
	manifest := "---\nname: pdf-tools\ndescription: Work with PDFs.\n---\n\nRun scripts/extract.py.\n"
	version, err := skills.CreateSkillVersion(ctx, skillsrepo.CreateSkillVersionParams{
		Content: manifest, CanonicalSha256: uuid.NewString(), RawSha256: uuid.NewString(), Description: pgtype.Text{},
		Metadata: []byte(`{}`), SpecValid: true, ValidationErrors: []byte(`[]`), CreatedByUserID: authCtx.UserID,
		ProjectID: projectID, SkillID: skill.ID,
	})
	require.NoError(t, err)
	supporting := map[string][]byte{
		"scripts/extract.py":        []byte("print('extract')\n"),
		"references/REFERENCE.md":   []byte("# Reference\n"),
		"assets/logo.png":           {0x89, 'P', 'N', 'G'},
		"references/speakeasy.json": []byte("{}"),
	}
	for filePath, content := range supporting {
		require.NoError(t, skills.CreateSkillVersionFile(ctx, skillsrepo.CreateSkillVersionFileParams{
			Path: filePath, Content: content, Sha256: "unused", SizeBytes: int64(len(content)), ContentType: "application/octet-stream",
			ProjectID: projectID, SkillID: skill.ID, SkillVersionID: version.ID,
		}))
	}
	_, err = skills.CreateSkillDistribution(ctx, skillsrepo.CreateSkillDistributionParams{
		PluginID: uuid.NullUUID{UUID: pluginID, Valid: true}, AssistantID: uuid.NullUUID{}, PinnedVersionID: uuid.NullUUID{},
		Channel: "plugin", CreatedByUserID: authCtx.UserID, ProjectID: projectID, SkillID: skill.ID,
	})
	require.NoError(t, err)

	_, body, err := ti.service.DownloadPluginPackage(ctx, &gen.DownloadPluginPackagePayload{PluginID: plugin.ID, Platform: "claude"})
	require.NoError(t, err)
	archive, err := io.ReadAll(body)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	require.NoError(t, err)

	files := make(map[string][]byte, len(zr.File))
	modes := make(map[string]os.FileMode, len(zr.File))
	for _, file := range zr.File {
		entry, err := file.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(entry)
		require.NoError(t, err)
		require.NoError(t, entry.Close())
		files[file.Name] = content
		modes[file.Name] = file.Mode().Perm()
	}

	require.Equal(t, []byte(manifest), files["skills/pdf-tools/SKILL.md"])
	for filePath, content := range supporting {
		require.Equal(t, content, files["skills/pdf-tools/"+filePath], "supporting file %s ships next to SKILL.md", filePath)
	}
	require.Equal(t, os.FileMode(0o755), modes["skills/pdf-tools/scripts/extract.py"], "skill scripts stay executable after unzip")
	require.Equal(t, os.FileMode(0o644), modes["skills/pdf-tools/references/REFERENCE.md"])
	require.Equal(t, os.FileMode(0o644), modes["skills/pdf-tools/references/speakeasy.json"], "a skill asset named speakeasy.json is not the owner-only credential file")

	// Inventory reads resolve skills without their file bodies; package
	// builds load them.
	_, err = ti.service.ListPlugins(ctx, &gen.ListPluginsPayload{})
	require.NoError(t, err)
	display, err := ti.service.SkillFilePathsForTest(ctx, projectID, true)
	require.NoError(t, err)
	require.Empty(t, display["pdf-tools"], "display reads do not load supporting files")
	build, err := ti.service.SkillFilePathsForTest(ctx, projectID, false)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"scripts/extract.py", "references/REFERENCE.md", "assets/logo.png", "references/speakeasy.json"}, build["pdf-tools"])
}
