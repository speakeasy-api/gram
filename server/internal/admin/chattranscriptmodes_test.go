package admin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
)

// fakeTranscriptKeys records the organizations that got a key.
type fakeTranscriptKeys struct {
	organizations []string
	err           error
}

func (f *fakeTranscriptKeys) EnsureUseCase(_ context.Context, organizationID string, _ orgencryption.UseCase, _ orgencryption.Actor) error {
	if f.err != nil {
		return f.err
	}
	f.organizations = append(f.organizations, organizationID)
	return nil
}

func newTranscriptModeAdmin(t *testing.T) (context.Context, *Service, *pgxpool.Pool, *fakeTranscriptKeys) {
	t.Helper()
	ctx, svc, db := newTestAdminService(t)
	seedOrg(t, ctx, db, orgFixture{id: "org_a", name: "Example A", slug: "example-a", whitelisted: true})
	seedOrg(t, ctx, db, orgFixture{id: "org_b", name: "Example B", slug: "example-b", whitelisted: true})
	keys := &fakeTranscriptKeys{organizations: nil, err: nil}
	svc.SetChatTranscriptKeys(keys)
	return withMemoryEvalOperator(ctx), svc, db, keys
}

func transcriptModeProject(t *testing.T, db *pgxpool.Pool, organizationID, slug string) string {
	t.Helper()
	project, err := projectsrepo.New(db).CreateProject(t.Context(), projectsrepo.CreateProjectParams{Name: slug, Slug: slug, OrganizationID: organizationID})
	require.NoError(t, err)
	return project.ID.String()
}

func transcriptModes(t *testing.T, ctx context.Context, svc *Service, organizationID string) map[string]*gen.AdminChatTranscriptProject {
	t.Helper()
	result, err := svc.ListChatTranscriptProjects(ctx, &gen.ListChatTranscriptProjectsPayload{OrganizationID: organizationID})
	require.NoError(t, err)
	projects := make(map[string]*gen.AdminChatTranscriptProject, len(result.Projects))
	for _, project := range result.Projects {
		projects[project.ID] = project
	}
	return projects
}

func TestSetChatTranscriptMode_MovesProjectsForward(t *testing.T) {
	t.Parallel()
	ctx, svc, db, keys := newTranscriptModeAdmin(t)
	first, second := transcriptModeProject(t, db, "org_a", "first"), transcriptModeProject(t, db, "org_a", "second")
	require.Equal(t, "plaintext", transcriptModes(t, ctx, svc, "org_a")[first].TranscriptMode)

	set := func(mode string, ids ...string) []*gen.AdminChatTranscriptModeChange {
		t.Helper()
		result, err := svc.SetChatTranscriptMode(ctx, &gen.SetChatTranscriptModePayload{OrganizationID: "org_a", ProjectIds: ids, TranscriptMode: mode})
		require.NoError(t, err)
		return result.Changes
	}
	before, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionProjectSetChatTranscriptMode)
	require.NoError(t, err)
	changes := set("shadow", first, second, first)
	require.Len(t, changes, 2)
	require.True(t, changes[0].Changed)
	require.True(t, changes[1].Changed)
	require.Equal(t, []string{"org_a"}, keys.organizations)
	shadow := transcriptModes(t, ctx, svc, "org_a")[first]
	require.Equal(t, "shadow", shadow.TranscriptMode)
	require.NotNil(t, shadow.ModeChangedAt)

	after, err := audittest.AuditLogCountByAction(ctx, db, audit.ActionProjectSetChatTranscriptMode)
	require.NoError(t, err)
	require.Equal(t, before+2, after)
	entry, err := audittest.LatestAuditLogByAction(ctx, db, audit.ActionProjectSetChatTranscriptMode)
	require.NoError(t, err)
	require.Equal(t, "oidc-subject-eval", entry.ActorID)
	require.JSONEq(t, `{"mode":"plaintext"}`, string(entry.BeforeSnapshot))
	require.JSONEq(t, `{"mode":"shadow"}`, string(entry.AfterSnapshot))

	again := set("shadow", first)
	require.False(t, again[0].Changed)
	require.Nil(t, again[0].Reason)

	// Encrypted mode is set outside this method, and no project moves back.
	_, err = fixturerepo.New(db).SetTranscriptMode(ctx, "encrypted", uuid.MustParse(first))
	require.NoError(t, err)
	back := set("shadow", first)
	require.False(t, back[0].Changed, "no project moves back")
	require.Equal(t, "encrypted", transcriptModes(t, ctx, svc, "org_a")[first].TranscriptMode)
}

func TestSetChatTranscriptMode_TreatsTwoSpellingsAsOneProject(t *testing.T) {
	t.Parallel()
	ctx, svc, db, _ := newTranscriptModeAdmin(t)
	id := transcriptModeProject(t, db, "org_a", "spelled")
	result, err := svc.SetChatTranscriptMode(ctx, &gen.SetChatTranscriptModePayload{OrganizationID: "org_a", ProjectIds: []string{id, strings.ToUpper(id)}, TranscriptMode: "shadow"})
	require.NoError(t, err)
	require.Len(t, result.Changes, 1)
	require.True(t, result.Changes[0].Changed)
}

func TestSetChatTranscriptMode_StaysInsideTheOrganization(t *testing.T) {
	t.Parallel()
	ctx, svc, db, keys := newTranscriptModeAdmin(t)
	own, other := transcriptModeProject(t, db, "org_a", "own"), transcriptModeProject(t, db, "org_b", "other")

	_, err := svc.SetChatTranscriptMode(ctx, &gen.SetChatTranscriptModePayload{OrganizationID: "org_a", ProjectIds: []string{own, other}, TranscriptMode: "shadow"})
	requireOopsCode(t, err, oops.CodeBadRequest)
	require.Empty(t, keys.organizations)
	require.NotContains(t, transcriptModes(t, ctx, svc, "org_a"), other)
	require.Equal(t, "plaintext", transcriptModes(t, ctx, svc, "org_a")[own].TranscriptMode)
	require.Equal(t, "plaintext", transcriptModes(t, ctx, svc, "org_b")[other].TranscriptMode)
}

func TestSetChatTranscriptMode_NeedsAnOperatorAndAKey(t *testing.T) {
	t.Parallel()
	ctx, svc, db, keys := newTranscriptModeAdmin(t)
	project := transcriptModeProject(t, db, "org_a", "project")
	payload := &gen.SetChatTranscriptModePayload{OrganizationID: "org_a", ProjectIds: []string{project}, TranscriptMode: "shadow"}

	_, err := svc.SetChatTranscriptMode(t.Context(), payload)
	requireOopsCode(t, err, oops.CodeUnauthorized)

	keys.err = errors.New("key service unavailable")
	_, err = svc.SetChatTranscriptMode(ctx, payload)
	requireOopsCode(t, err, oops.CodeUnexpected)

	svc.SetChatTranscriptKeys(nil)
	_, err = svc.SetChatTranscriptMode(ctx, payload)
	requireOopsCode(t, err, oops.CodeUnavailable)
	require.Equal(t, "plaintext", transcriptModes(t, ctx, svc, "org_a")[project].TranscriptMode)
}
