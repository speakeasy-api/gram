package skills_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	hooksrepo "github.com/speakeasy-api/gram/server/internal/hooks/repo"
	"github.com/speakeasy-api/gram/server/internal/skills"
	"github.com/speakeasy-api/gram/server/internal/skills/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func requireObservationsUnassigned(t *testing.T, ctx context.Context, ti *testInstance) {
	t.Helper()

	_, err := skills.ReconcileSkillObservations(ctx, ti.conn, ti.projectID, 10)
	require.NoError(t, err)
	observations, err := hooksrepo.New(ti.conn).ListSkillObservations(ctx, ti.projectID)
	require.NoError(t, err)
	require.NotEmpty(t, observations)
	for _, observation := range observations {
		require.False(t, observation.SkillVersionID.Valid, "an ambiguous capture assigns no version")
	}
}

// A fileless version and a files-only edit share one SKILL.md, so the first
// capture of those bytes cannot tell them apart and assigns neither.
func TestCaptureSharedByFilelessAndMultiFileVersionsStaysUnassigned(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest := skillManifest("fileless-and-tree", "Capture.", "# V1")
	v1 := createSkillWithFiles(t, ctx, ti, manifest, nil)
	require.Empty(t, v1.Version.Files)
	addVersion(t, ctx, ti, v1.Skill.ID, manifest, []*types.SkillFileInput{fileInput("references/a.md", "a")})
	insertSkillObservation(t, ti, "fileless-and-tree", "", "project", sha256Hex(manifest), time.Now())

	_, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, manifest)
	require.ErrorIs(t, err, skills.ErrCaptureHashConflict)
	requireObservationsUnassigned(t, ctx, ti)
}

// An alias recorded for a CRLF capture of an LF tree still becomes ambiguous
// when a later LF tree changes only the supporting files.
func TestCaptureLineEndingAliasBecomesAmbiguousAfterAFilesOnlyEdit(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest := skillManifest("crlf-alias-recheck", "Capture.", "# V1")
	crlf := strings.ReplaceAll(manifest, "\n", "\r\n")
	v1 := createSkillWithFiles(t, ctx, ti, manifest, []*types.SkillFileInput{fileInput("references/a.md", "a")})
	captured, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, crlf)
	require.NoError(t, err)
	require.Equal(t, v1.Version.ID, captured.SkillVersionID.String())

	addVersion(t, ctx, ti, v1.Skill.ID, manifest, []*types.SkillFileInput{fileInput("references/b.md", "b")})
	insertSkillObservation(t, ti, "crlf-alias-recheck", "", "project", sha256Hex(crlf), time.Now())

	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, crlf)
	require.ErrorIs(t, err, skills.ErrCaptureHashConflict)
	requireObservationsUnassigned(t, ctx, ti)
}

// A files-only version that commits while a capture waits for the skill's row
// lock makes the alias ambiguous, and the capture rechecks it under the lock.
func TestCaptureRechecksAliasAfterWaitingForTheSkillLock(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest := skillManifest("alias-lock-recheck", "Capture.", "# V1")
	v1 := createSkillWithFiles(t, ctx, ti, manifest, []*types.SkillFileInput{fileInput("references/a.md", "a")})
	_, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, manifest)
	require.NoError(t, err)
	insertSkillObservation(t, ti, "alias-lock-recheck", "", "project", sha256Hex(manifest), time.Now())

	writer, err := ti.conn.Begin(ctx) //nolint:glint // notestingrawsql: the writer holds the skill row lock open while the capture waits on it.
	require.NoError(t, err)
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	writerQueries := repo.New(writer)
	skillID := uuid.MustParse(v1.Skill.ID)
	_, err = writerQueries.GetSkillForUpdate(ctx, repo.GetSkillForUpdateParams{ProjectID: ti.projectID, ID: skillID})
	require.NoError(t, err)
	// A second tree with the same SKILL.md bytes; only its digest differs.
	_, err = writerQueries.CreateSkillVersion(ctx, repo.CreateSkillVersionParams{
		Content: manifest, CanonicalSha256: sha256Hex("tree-b"), RawSha256: sha256Hex(manifest),
		Description: pgtype.Text{String: "Capture.", Valid: true}, Metadata: []byte("{}"), SpecValid: true,
		ValidationErrors: []byte("[]"), CreatedByUserID: "test", ProjectID: ti.projectID, SkillID: skillID,
	})
	require.NoError(t, err)

	captureErr := make(chan error, 1)
	go func() {
		_, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, manifest)
		captureErr <- err
	}()
	testenv.WaitForQueryBlockedBy(t, ctx, ti.conn, testenv.BackendPID(writer), "%GetSkillForUpdate :one%")
	require.NoError(t, writer.Commit(ctx))

	require.ErrorIs(t, <-captureErr, skills.ErrCaptureHashConflict)
	requireObservationsUnassigned(t, ctx, ti)
}

// Once a second tree shares a SKILL.md that an earlier capture aliased to the
// first tree, the alias no longer identifies one version: later captures and
// observation reconciliation leave those bytes unassigned.
func TestCaptureAliasBecomesAmbiguousAfterAFilesOnlyEdit(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest := skillManifest("alias-recheck", "Capture.", "# V1")
	v1 := createSkillWithFiles(t, ctx, ti, manifest, []*types.SkillFileInput{fileInput("references/a.md", "a")})
	captured, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, manifest)
	require.NoError(t, err)
	require.Equal(t, v1.Version.ID, captured.SkillVersionID.String())

	addVersion(t, ctx, ti, v1.Skill.ID, manifest, []*types.SkillFileInput{fileInput("references/b.md", "b")})
	insertSkillObservation(t, ti, "alias-recheck", "", "project", sha256Hex(manifest), time.Now())

	_, err = skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, manifest)
	require.ErrorIs(t, err, skills.ErrCaptureHashConflict)

	_, err = skills.ReconcileSkillObservations(ctx, ti.conn, ti.projectID, 10)
	require.NoError(t, err)
	observations, err := hooksrepo.New(ti.conn).ListSkillObservations(ctx, ti.projectID)
	require.NoError(t, err)
	require.Len(t, observations, 1)
	require.False(t, observations[0].SkillVersionID.Valid, "an ambiguous alias assigns no version")
}

// A capture whose SKILL.md differs from a stored tree's only in line endings
// reuses that tree rather than making a fileless version current.
func TestCaptureWithOtherLineEndingsKeepsSupportingFiles(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest := skillManifest("crlf-capture", "Capture.", "# V1")
	original := createSkillWithFiles(t, ctx, ti, manifest, []*types.SkillFileInput{fileInput("references/a.md", "a")})

	captured, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, strings.ReplaceAll(manifest, "\n", "\r\n"))
	require.NoError(t, err)
	require.False(t, captured.CreatedVersion)
	require.Equal(t, original.Version.ID, captured.SkillVersionID.String())

	current, err := ti.service.Get(ctx, &gen.GetPayload{ID: original.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.Equal(t, original.Version.ID, current.LatestVersion.ID)
	require.Equal(t, filePaths(original.Version.Files), filePaths(current.LatestVersion.Files))
}

// Two trees with canonically equal manifests leave a CRLF capture unassigned.
func TestCaptureWithOtherLineEndingsAndTwoTreesStaysUnassigned(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	manifest := skillManifest("crlf-capture-two", "Capture.", "# V1")
	first := createSkillWithFiles(t, ctx, ti, manifest, []*types.SkillFileInput{fileInput("references/a.md", "a")})
	addVersion(t, ctx, ti, first.Skill.ID, manifest, []*types.SkillFileInput{fileInput("references/b.md", "b")})

	_, err := skills.CaptureSkillContent(ctx, ti.conn, ti.projectID, strings.ReplaceAll(manifest, "\n", "\r\n"))
	require.ErrorIs(t, err, skills.ErrCaptureHashConflict)
}
