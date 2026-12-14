package organizations_test

import (
	"testing"

	"github.com/jackc/pgx/v5"

	gen "github.com/speakeasy-api/gram/server/gen/organizations"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/stretchr/testify/require"
)

func TestService_UpdateSetupTaskPromotesTodoAssignmentAndPreservesReassignmentStatus(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID, Email: nil},
	})
	require.NoError(t, err)
	require.Equal(t, "in_progress", result.Status)
	require.Equal(t, authCtx.UserID, *result.Assignee.UserID)

	awaitingSupport := "awaiting_support"
	_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "instrument-agents", Status: &awaitingSupport})
	require.NoError(t, err)
	require.NotNil(t, authCtx.Email)
	result, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: nil, Email: authCtx.Email},
	})
	require.NoError(t, err)
	require.Equal(t, "awaiting_support", result.Status)
	clearAssignee := true
	result, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "instrument-agents", ClearAssignee: &clearAssignee})
	require.NoError(t, err)
	require.Nil(t, result.Assignee)
	require.Equal(t, "awaiting_support", result.Status)
}

func TestService_UpdateSetupTaskValidatesTaskStatusAndMembership(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	invalidStatus := "queued"
	clearAssignee := true
	tests := []*gen.UpdateSetupTaskPayload{
		{TaskKey: "unknown-task", Status: conv.PtrEmpty("done")},
		{TaskKey: "instrument-agents", Status: &invalidStatus},
		{TaskKey: "instrument-agents"},
		{TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{}},
		{TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: conv.PtrEmpty("   ")}},
		{TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID, Email: conv.PtrEmpty("both@example.test")}},
		{TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID}, ClearAssignee: &clearAssignee},
		{TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: conv.PtrEmpty("user_outside_org")}},
		{TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{Email: conv.PtrEmpty("not-an-email")}},
	}
	for _, payload := range tests {
		result, err := ti.service.UpdateSetupTask(ctx, payload)
		require.Nil(t, result)
		var oopsErr *oops.ShareableError
		require.ErrorAs(t, err, &oopsErr)
		require.Equal(t, oops.CodeBadRequest, oopsErr.Code)
	}
}

func TestService_UpdateSetupTaskEnforcesFieldAuthorization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	_, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID, Email: nil},
	})
	require.NoError(t, err)

	readOnlyCtx := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, authCtx.ActiveOrganizationID))
	done := "done"
	result, err := ti.service.UpdateSetupTask(readOnlyCtx, &gen.UpdateSetupTaskPayload{TaskKey: "instrument-agents", Status: &done})
	require.NoError(t, err)
	require.Equal(t, "done", result.Status)

	otherEmail := "owner@example.test"
	_, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey: "configure-policies", Assignee: &gen.SetupTaskAssigneeInput{UserID: nil, Email: &otherEmail},
	})
	require.NoError(t, err)
	result, err = ti.service.UpdateSetupTask(readOnlyCtx, &gen.UpdateSetupTaskPayload{TaskKey: "configure-policies", Status: &done})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeForbidden)

	result, err = ti.service.UpdateSetupTask(readOnlyCtx, &gen.UpdateSetupTaskPayload{
		TaskKey: "distribute-servers", Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID, Email: nil},
	})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestService_UpdateSetupTaskRestrictsHideToPlatformAdmin(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	hidden := true
	result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "platform-mcp", Hidden: &hidden})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeForbidden)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	platformAuth := *authCtx
	platformAuth.IsAdmin = true
	result, err = ti.service.UpdateSetupTask(contextvalues.SetAuthContext(ctx, &platformAuth), &gen.UpdateSetupTaskPayload{TaskKey: "platform-mcp", Hidden: &hidden})
	require.NoError(t, err)
	require.True(t, result.Hidden)
}

// The own-task shortcut lets a member without org:admin move their own task,
// which checks no write scope, so it must still refuse the read-only demo
// organization.
func TestService_UpdateSetupTaskOwnTaskRefusedInDemoOrganization(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.Email)
	require.NoError(t, orgrepo.New(ti.conn).CreateOrganizationMetadata(ctx, orgrepo.CreateOrganizationMetadataParams{ID: constants.DemoOrganizationID, Name: "Demo organization", Slug: "demo-organization"}))
	demoAuth := *authCtx
	demoAuth.ActiveOrganizationID = constants.DemoOrganizationID
	demoCtx := contextvalues.SetAuthContext(ctx, &demoAuth)

	adminCtx := authztest.WithExactGrants(t, demoCtx, authz.NewGrant(authz.ScopeOrgAdmin, constants.DemoOrganizationID))
	_, err := ti.service.UpdateSetupTask(adminCtx, &gen.UpdateSetupTaskPayload{
		TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: nil, Email: authCtx.Email},
	})
	require.NoError(t, err)

	readOnlyCtx := authztest.WithExactGrants(t, demoCtx, authz.NewGrant(authz.ScopeOrgRead, constants.DemoOrganizationID))
	done := "done"
	result, err := ti.service.UpdateSetupTask(readOnlyCtx, &gen.UpdateSetupTaskPayload{TaskKey: "instrument-agents", Status: &done})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeForbidden)
}

func TestService_UpdateSetupTaskWritesBoundedAuditSnapshotsAtomically(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationSetupTaskUpdated)
	require.NoError(t, err)

	result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey: "instrument-agents", Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID, Email: nil},
	})
	require.NoError(t, err)
	require.Equal(t, "in_progress", result.Status)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationSetupTaskUpdated)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionOrganizationSetupTaskUpdated)
	require.NoError(t, err)
	require.Equal(t, authCtx.ActiveOrganizationID, record.SubjectID)
	require.Equal(t, "organization", record.SubjectType)
	metadata, err := audittest.DecodeAuditData(record.Metadata)
	require.NoError(t, err)
	require.Equal(t, "instrument-agents", metadata["task_key"])
	before, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	after, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, "todo", before["status"])
	require.Equal(t, "in_progress", after["status"])

	stored, err := orgrepo.New(ti.conn).GetOrganizationSetupTask(ctx, orgrepo.GetOrganizationSetupTaskParams{OrganizationID: authCtx.ActiveOrganizationID, TaskKey: "instrument-agents"})
	require.NoError(t, err)
	require.Equal(t, "in_progress", stored.Status)
}

func TestService_UpdateSetupTaskAuditFailureRollsBackTaskAndAudit(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestOrganizationsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationSetupTaskUpdated)
	require.NoError(t, err)
	require.NoError(t, audittest.RejectAction(ctx, ti.conn, audit.ActionOrganizationSetupTaskUpdated))

	result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey:  "instrument-agents",
		Assignee: &gen.SetupTaskAssigneeInput{UserID: &authCtx.UserID},
	})
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeUnexpected)

	_, err = orgrepo.New(ti.conn).GetOrganizationSetupTask(ctx, orgrepo.GetOrganizationSetupTaskParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		TaskKey:        "instrument-agents",
	})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionOrganizationSetupTaskUpdated)
	require.NoError(t, err)
	require.Equal(t, beforeCount, afterCount)
}

func TestService_UpdateSetupTaskFirstStatusWritePreservesHidden(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "litellm", Status: conv.PtrEmpty("done")})
	require.NoError(t, err)
	require.True(t, result.Hidden)
	require.Equal(t, "done", result.Status)
	listed, err := ti.service.ListSetupTasks(ctx, &gen.ListSetupTasksPayload{})
	require.NoError(t, err)
	require.Nil(t, setupTask(listed.Tasks, "litellm"))
}

func TestService_UpdateSetupTaskFirstAssignmentPreservesHidden(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{
		TaskKey: "litellm", Assignee: &gen.SetupTaskAssigneeInput{UserID: &ac.UserID, Email: nil},
	})
	require.NoError(t, err)
	require.True(t, result.Hidden)
	require.Equal(t, "in_progress", result.Status)
	staff := *ac
	staff.IsAdmin = true
	visible := false
	result, err = ti.service.UpdateSetupTask(contextvalues.SetAuthContext(ctx, &staff), &gen.UpdateSetupTaskPayload{TaskKey: "litellm", Hidden: &visible})
	require.NoError(t, err)
	require.False(t, result.Hidden)
	require.Equal(t, "in_progress", result.Status)
	require.Equal(t, ac.UserID, *result.Assignee.UserID)
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()
	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
}

func TestService_UpdateSetupTaskCaptureRequiresTranscriptEvidence(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestOrganizationsService(t)
	ac, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	payload := &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Status: conv.PtrEmpty("done")}
	result, err := ti.service.UpdateSetupTask(ctx, payload)
	require.Nil(t, result)
	requireOopsCode(t, err, oops.CodeBadRequest)
	_, err = orgrepo.New(ti.conn).GetOrganizationSetupTask(ctx, orgrepo.GetOrganizationSetupTaskParams{OrganizationID: ac.ActiveOrganizationID, TaskKey: payload.TaskKey})
	require.ErrorIs(t, err, pgx.ErrNoRows, "refused completion must not persist a done row")
	for _, status := range []string{"in_progress", "awaiting_support", "todo"} {
		result, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: payload.TaskKey, Status: &status})
		require.NoError(t, err)
		require.Equal(t, status, result.Status)
	}
	// A stored Claude transcript in this organization supplies the completion fact.
	err = orgrepo.New(ti.conn).InsertSetupTaskTranscriptFixture(ctx, ac.ActiveOrganizationID)
	require.NoError(t, err)
	result, err = ti.service.UpdateSetupTask(ctx, payload)
	require.NoError(t, err)
	require.True(t, result.CompletedByFact)
	require.Equal(t, "done", result.Status)
}

func TestService_UpdateSetupTaskRequiresEvidenceForHistoricalCaptureDone(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"claude-plugin-registration", "claude-org-instructions"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestOrganizationsService(t)
			ac, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			_, err := orgrepo.New(ti.conn).UpsertOrganizationSetupTask(ctx, orgrepo.UpsertOrganizationSetupTaskParams{
				OrganizationID: ac.ActiveOrganizationID, TaskKey: key, Status: "done",
			})
			require.NoError(t, err)
			result, err := ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Status: conv.PtrEmpty("done")})
			require.Nil(t, result)
			requireOopsCode(t, err, oops.CodeBadRequest)
			result, err = ti.service.UpdateSetupTask(ctx, &gen.UpdateSetupTaskPayload{TaskKey: "claude-org-instructions", Status: conv.PtrEmpty("in_progress")})
			require.NoError(t, err)
			require.Equal(t, "in_progress", result.Status)
		})
	}
}
