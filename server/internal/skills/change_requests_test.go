package skills_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/skills"
)

func proposeChange(t *testing.T, ctx context.Context, ti *testInstance, skillID, title, content string, files []*types.SkillFileInput) *types.SkillChangeRequest {
	t.Helper()

	changeRequest, err := ti.service.CreateChangeRequest(ctx, &gen.CreateChangeRequestPayload{
		ID: skillID, Title: title, Description: nil, Content: content, Files: files, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	return changeRequest
}

// openRevision returns the latest revision of an open change request, the one
// a reviewer looking at it now would act on.
func openRevision(t *testing.T, ctx context.Context, ti *testInstance, skillID, changeRequestID string) int64 {
	t.Helper()

	for _, changeRequest := range listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen) {
		if changeRequest.ID == changeRequestID {
			return changeRequest.Revision
		}
	}
	// Not open: any revision reaches the handler, which refuses the merge.
	return 1
}

func mergeChange(t *testing.T, ctx context.Context, ti *testInstance, skillID, changeRequestID string) *gen.MergeSkillChangeRequestResult {
	t.Helper()

	result, err := ti.service.MergeChangeRequest(ctx, &gen.MergeChangeRequestPayload{
		ID: skillID, ChangeRequestID: changeRequestID, Revision: openRevision(t, ctx, ti, skillID, changeRequestID),
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	return result
}

func requireMergeRefused(t *testing.T, ctx context.Context, ti *testInstance, skillID, changeRequestID string, code oops.Code) {
	t.Helper()

	_, err := ti.service.MergeChangeRequest(ctx, &gen.MergeChangeRequestPayload{
		ID: skillID, ChangeRequestID: changeRequestID, Revision: 1,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, code)
}

func listChanges(t *testing.T, ctx context.Context, ti *testInstance, skillID, status string) []*types.SkillChangeRequest {
	t.Helper()

	result, err := ti.service.ListChangeRequests(ctx, &gen.ListChangeRequestsPayload{
		ID: skillID, Status: status, Cursor: nil, Limit: 20,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	return result.ChangeRequests
}

func currentVersion(t *testing.T, ctx context.Context, ti *testInstance, skillID string) *types.SkillVersion {
	t.Helper()

	result, err := ti.service.Get(ctx, &gen.GetPayload{ID: skillID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)
	require.NotNil(t, result.LatestVersion)
	return result.LatestVersion
}

func TestChangeRequestLeavesSkillUnchangedUntilMerged(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "cr-skill", "Original.")
	skillID := created.Skill.ID

	openBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillChangeRequestOpen)
	require.NoError(t, err)
	mergeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillChangeRequestMerge)
	require.NoError(t, err)

	proposed := skillManifest("cr-skill", "Proposed.", "# cr-skill\n\nNew step.")
	changeRequest := proposeChange(t, ctx, ti, skillID, "  Add a step  ", proposed, nil)
	require.Equal(t, "Add a step", changeRequest.Title)
	require.Equal(t, skills.ChangeRequestOpen, changeRequest.Status)
	require.Equal(t, created.Version.ID, changeRequest.BaseVersionID)
	require.False(t, changeRequest.OutOfDate)
	require.Equal(t, proposed, changeRequest.Content)

	// Proposing changes nothing a reader or a distribution sees.
	require.Equal(t, created.Version.ID, currentVersion(t, ctx, ti, skillID).ID)
	open := listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen)
	require.Len(t, open, 1)
	require.Equal(t, changeRequest.ID, open[0].ID)

	openAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillChangeRequestOpen)
	require.NoError(t, err)
	require.Equal(t, openBefore+1, openAfter)

	// The author may merge their own change request.
	merged := mergeChange(t, ctx, ti, skillID, changeRequest.ID)
	require.Equal(t, skills.ChangeRequestMerged, merged.ChangeRequest.Status)
	require.NotNil(t, merged.ChangeRequest.MergedVersionID)
	require.Equal(t, merged.Version.ID, *merged.ChangeRequest.MergedVersionID)
	require.Equal(t, proposed, merged.Version.Content)
	require.Equal(t, merged.Version.ID, currentVersion(t, ctx, ti, skillID).ID)
	require.Empty(t, listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen))
	require.Len(t, listChanges(t, ctx, ti, skillID, skills.ChangeRequestMerged), 1)

	mergeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillChangeRequestMerge)
	require.NoError(t, err)
	require.Equal(t, mergeBefore+1, mergeAfter)

	requireMergeRefused(t, ctx, ti, skillID, changeRequest.ID, oops.CodeConflict)
}

func TestChangeRequestsStayOpenInParallelAndGoOutOfDate(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "parallel-skill", "Original.")
	skillID := created.Skill.ID

	first := proposeChange(t, ctx, ti, skillID, "First", skillManifest("parallel-skill", "First.", "# first"), nil)
	secondContent := skillManifest("parallel-skill", "Second.", "# second")
	second := proposeChange(t, ctx, ti, skillID, "Second", secondContent, nil)
	require.Len(t, listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen), 2)

	merged := mergeChange(t, ctx, ti, skillID, first.ID)

	// The second proposal was written against the version the first replaced.
	open := listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen)
	require.Len(t, open, 1)
	require.Equal(t, second.ID, open[0].ID)
	require.True(t, open[0].OutOfDate)
	requireMergeRefused(t, ctx, ti, skillID, second.ID, oops.CodeConflict)
	require.Equal(t, merged.Version.ID, currentVersion(t, ctx, ti, skillID).ID)

	// Updating it as written against the current version makes it mergeable.
	updated, err := ti.service.UpdateChangeRequest(ctx, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: second.ID, Title: "Second, redone", Description: nil, Content: secondContent, Files: nil,
		Revision: second.Revision, BaseVersionID: &merged.Version.ID,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.False(t, updated.OutOfDate)
	require.Equal(t, merged.Version.ID, updated.BaseVersionID)
	require.Equal(t, "Second, redone", updated.Title)

	mergedSecond := mergeChange(t, ctx, ti, skillID, second.ID)
	require.Equal(t, secondContent, currentVersion(t, ctx, ti, skillID).Content)
	require.Equal(t, mergedSecond.Version.ID, currentVersion(t, ctx, ti, skillID).ID)
}

func TestChangeRequestCarriesFilesAndMergedScriptsAreServed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createScriptSkill(t, ctx, ti, "files-skill", "#!/bin/sh\necho one\n")
	skillID := created.Skill.ID

	// Omitted files carry the current version's files forward.
	manifestOnly := proposeChange(t, ctx, ti, skillID, "Reword", skillManifest("files-skill", "Runs a script, reworded.", "Run scripts/run.sh."), nil)
	require.Len(t, manifestOnly.Files, 2)

	changedScript := "#!/bin/sh\necho two\n"
	withScript := proposeChange(t, ctx, ti, skillID, "Change the script", skillManifest("files-skill", "Runs a script.", "Run scripts/run.sh."), []*types.SkillFileInput{
		scriptFile("scripts/run.sh", changedScript),
		scriptFile("references/NEW.md", "# New\n"),
	})
	require.Len(t, withScript.Files, 2)

	file, err := ti.service.GetChangeRequestFile(ctx, &gen.GetChangeRequestFilePayload{
		SkillID: skillID, ChangeRequestID: withScript.ID, Path: "scripts/run.sh",
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, changedScript, string(file.Content))

	merged := mergeChange(t, ctx, ti, skillID, withScript.ID)
	paths := make([]string, len(merged.Version.Files))
	for i, f := range merged.Version.Files {
		paths[i] = f.Path
	}
	require.ElementsMatch(t, []string{"scripts/run.sh", "references/NEW.md"}, paths)
	// The merge is the review: the version with the changed script is served.
	require.Equal(t, merged.Version.ID, currentVersion(t, ctx, ti, skillID).ID)
	require.Empty(t, merged.ChangeRequest.Files)

	// The merged change request keeps no files of its own.
	_, err = ti.service.GetChangeRequestFile(ctx, &gen.GetChangeRequestFilePayload{
		SkillID: skillID, ChangeRequestID: withScript.ID, Path: "scripts/run.sh",
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestChangeRequestRefusals(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "refuse-skill", "Original.")
	skillID := created.Skill.ID
	requireCreateRefused := func(ctx context.Context, title, content string, code oops.Code) {
		t.Helper()
		_, err := ti.service.CreateChangeRequest(ctx, &gen.CreateChangeRequestPayload{
			ID: skillID, Title: title, Description: nil, Content: content, Files: nil, BaseVersionID: nil,
			SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
		})
		requireOopsCode(t, err, code)
	}

	requireCreateRefused(ctx, "Same", created.Version.Content, oops.CodeBadRequest)
	requireCreateRefused(ctx, "Rename", skillManifest("other-name", "Changed.", "# x"), oops.CodeInvalid)
	requireCreateRefused(ctx, "   ", skillManifest("refuse-skill", "Changed.", "# x"), oops.CodeBadRequest)

	readOnly := reviewerContext(t, ctx, ti, authz.ScopeSkillRead)
	requireCreateRefused(readOnly, "No write", skillManifest("refuse-skill", "Changed.", "# x"), oops.CodeForbidden)

	changeRequest := proposeChange(t, ctx, ti, skillID, "Close me", skillManifest("refuse-skill", "Changed.", "# x"), nil)
	requireMergeRefused(t, readOnly, ti, skillID, changeRequest.ID, oops.CodeForbidden)
	// A reader still sees what is proposed.
	require.Len(t, listChanges(t, readOnly, ti, skillID, skills.ChangeRequestOpen), 1)

	closeBefore, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillChangeRequestClose)
	require.NoError(t, err)
	closed, err := ti.service.CloseChangeRequest(ctx, &gen.CloseChangeRequestPayload{
		ID: skillID, ChangeRequestID: changeRequest.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, skills.ChangeRequestClosed, closed.Status)
	require.False(t, closed.OutOfDate)
	closeAfter, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillChangeRequestClose)
	require.NoError(t, err)
	require.Equal(t, closeBefore+1, closeAfter)

	requireMergeRefused(t, ctx, ti, skillID, changeRequest.ID, oops.CodeConflict)
	require.Equal(t, created.Version.ID, currentVersion(t, ctx, ti, skillID).ID)
}

func TestChangeRequestWritesRefuseAWriterExcludedFromTheSkill(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "excluded-draft", "Original.")
	skillID := created.Skill.ID
	draftContent := skillManifest("excluded-draft", "Draft.", "# draft")
	draft := proposeChange(t, ctx, ti, skillID, "Draft", draftContent, nil)

	// Write access to the project's skills does not outweigh an exclusion on
	// this one: every handler below would return the draft it acted on.
	excluded := authztest.WithExactGrants(t, ctx,
		authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String()),
		authz.NewGrant(authz.ScopeSkillBlockedRead, skillID),
	)
	_, err := ti.service.CreateChangeRequest(excluded, &gen.CreateChangeRequestPayload{
		ID: skillID, Title: "Other", Description: nil, Content: skillManifest("excluded-draft", "Other.", "# other"), Files: nil, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.UpdateChangeRequest(excluded, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, Title: "Retitled", Description: nil, Content: draftContent, Files: nil,
		Revision: draft.Revision, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.MergeChangeRequest(excluded, &gen.MergeChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, Revision: draft.Revision,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.CloseChangeRequest(excluded, &gen.CloseChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeForbidden)

	// Nothing changed.
	open := listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen)
	require.Len(t, open, 1)
	require.Equal(t, draft.ID, open[0].ID)
	require.Equal(t, "Draft", open[0].Title)
	require.Equal(t, draft.Revision, open[0].Revision)
	require.Equal(t, created.Version.ID, currentVersion(t, ctx, ti, skillID).ID)

	// The same writer without the exclusion gets through.
	writer := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeSkillWrite, ti.projectID.String()))
	_, err = ti.service.CloseChangeRequest(writer, &gen.CloseChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
}

func TestChangeRequestEditsAndMergesActOnTheRevisionTheirAuthorSaw(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "revision-skill", "Original.")
	skillID := created.Skill.ID
	contentA := skillManifest("revision-skill", "A.", "# a")
	contentB := skillManifest("revision-skill", "B.", "# b")
	a := proposeChange(t, ctx, ti, skillID, "Edit", contentA, nil)
	require.Equal(t, int64(1), a.Revision)

	// Another writer saves B over the draft a reviewer opened as A.
	b, err := ti.service.UpdateChangeRequest(ctx, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: a.ID, Title: "Edit", Description: nil, Content: contentB, Files: nil,
		Revision: a.Revision, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), b.Revision)
	// The audit log names the revision the update produced.
	updateRecord, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionSkillChangeRequestUpdate, skillID)
	require.NoError(t, err)
	updateMetadata, err := audittest.DecodeAuditData(updateRecord.Metadata)
	require.NoError(t, err)
	require.InDelta(t, 2, updateMetadata["revision"], 0)

	// Neither the reviewer's merge nor a stale editor's save lands on B.
	_, err = ti.service.MergeChangeRequest(ctx, &gen.MergeChangeRequestPayload{
		ID: skillID, ChangeRequestID: a.ID, Revision: a.Revision,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = ti.service.UpdateChangeRequest(ctx, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: a.ID, Title: "Edit", Description: nil, Content: contentA, Files: nil,
		Revision: a.Revision, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)
	open := listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen)
	require.Len(t, open, 1)
	require.Equal(t, b.Revision, open[0].Revision)
	require.Equal(t, contentB, open[0].Content)
	require.Equal(t, created.Version.ID, currentVersion(t, ctx, ti, skillID).ID)

	// Merging the revision on screen works.
	merged, err := ti.service.MergeChangeRequest(ctx, &gen.MergeChangeRequestPayload{
		ID: skillID, ChangeRequestID: a.ID, Revision: b.Revision,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, contentB, merged.Version.Content)
}

func TestChangeRequestEditKeepsItsBaseUnlessMarkedCurrent(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "base-skill", "Original.")
	skillID := created.Skill.ID
	v1 := created.Version.ID
	draftContent := skillManifest("base-skill", "Draft.", "# draft")
	draft := proposeChange(t, ctx, ti, skillID, "Draft", draftContent, nil)
	other := proposeChange(t, ctx, ti, skillID, "Other", skillManifest("base-skill", "Other.", "# other"), nil)
	v2 := mergeChange(t, ctx, ti, skillID, other.ID).Version.ID

	// Retitling the stale draft keeps it written against v1, so its merge
	// cannot undo v2.
	retitled, err := ti.service.UpdateChangeRequest(ctx, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, Title: "New title", Description: nil, Content: draftContent, Files: nil,
		Revision: draft.Revision, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, v1, retitled.BaseVersionID)
	require.True(t, retitled.OutOfDate)
	_, err = ti.service.MergeChangeRequest(ctx, &gen.MergeChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, Revision: retitled.Revision,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)

	// It can only be marked as written against the current version.
	_, err = ti.service.UpdateChangeRequest(ctx, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, Title: "New title", Description: nil, Content: draftContent, Files: nil,
		Revision: retitled.Revision, BaseVersionID: &v1,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)

	rebased, err := ti.service.UpdateChangeRequest(ctx, &gen.UpdateChangeRequestPayload{
		ID: skillID, ChangeRequestID: draft.ID, Title: "New title", Description: nil, Content: draftContent, Files: nil,
		Revision: retitled.Revision, BaseVersionID: &v2,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, v2, rebased.BaseVersionID)
	require.False(t, rebased.OutOfDate)
	merged := mergeChange(t, ctx, ti, skillID, draft.ID)
	require.Equal(t, draftContent, merged.Version.Content)
}

func TestCreateChangeRequestRefusesADraftWrittenAgainstAnOlderVersion(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "stale-create", "Original.")
	skillID := created.Skill.ID
	v1 := created.Version.ID
	other := proposeChange(t, ctx, ti, skillID, "Other", skillManifest("stale-create", "Other.", "# other"), nil)
	v2 := mergeChange(t, ctx, ti, skillID, other.ID).Version.ID

	content := skillManifest("stale-create", "Started from v1.", "# draft")
	_, err := ti.service.CreateChangeRequest(ctx, &gen.CreateChangeRequestPayload{
		ID: skillID, Title: "Late", Description: nil, Content: content, Files: nil, BaseVersionID: &v1,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	requireOopsCode(t, err, oops.CodeConflict)
	require.Empty(t, listChanges(t, ctx, ti, skillID, skills.ChangeRequestOpen))

	proposed, err := ti.service.CreateChangeRequest(ctx, &gen.CreateChangeRequestPayload{
		ID: skillID, Title: "On time", Description: nil, Content: content, Files: nil, BaseVersionID: &v2,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	require.Equal(t, v2, proposed.BaseVersionID)
}
