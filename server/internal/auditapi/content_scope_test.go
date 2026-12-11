package auditapi_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/auditlogs"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func seedAssistantToolCallWithParams(t *testing.T, ctx context.Context, ti *testInstance, orgID string, projectID uuid.UUID, toolName string) uuid.UUID {
	t.Helper()

	return insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID:     orgID,
		projectID:          uuid.NullUUID{UUID: projectID, Valid: true},
		actorID:            "user:assistant-owner",
		actorType:          "user",
		actorDisplayName:   new("Assistant Owner"),
		actorSlug:          nil,
		action:             string(audit.ActionAssistantToolCall),
		subjectID:          uuid.NewString(),
		subjectType:        "assistant",
		subjectDisplayName: new(toolName),
		subjectSlug:        new("analytics"),
		beforeSnapshot:     nil,
		afterSnapshot:      nil,
		metadata:           []byte(`{"tool_name":"` + toolName + `","toolset_slug":"analytics","params":{"query":"select 1"},"params_truncated":true}`),
	})
}

func memberContext(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	roleGrants := authz.SystemRoleGrants[authz.SystemRoleMember]
	grants := make([]authz.Grant, 0, len(roleGrants))
	for _, grant := range roleGrants {
		grants = append(grants, authz.NewGrant(authz.Scope(grant.Scope), authz.WildcardResource))
	}
	return authztest.WithExactGrants(t, ctx, grants...)
}

func producerAPIKeyContext(ctx context.Context, authCtx *contextvalues.AuthContext) context.Context {
	keyAuth := *authCtx
	keyAuth.SessionID = nil
	keyAuth.UserID = ""
	keyAuth.APIKeyID = uuid.NewString()
	keyAuth.APIKeyName = "producer-key"
	keyAuth.APIKeyScopes = []string{"producer"}

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyAuth)
}

func TestAuditService_List_AssistantToolCallOmitsLegacyParamsForAllCallers(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)
	authCtx := testAuthContext(t, ctx)

	projectA := *authCtx.ProjectID
	projectBRecord, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Project B",
		Slug:           "project-b",
		OrganizationID: authCtx.ActiveOrganizationID,
	})
	require.NoError(t, err)
	projectB := projectBRecord.ID

	rowA := seedAssistantToolCallWithParams(t, ctx, ti, authCtx.ActiveOrganizationID, projectA, "run_query_a")
	rowB := seedAssistantToolCallWithParams(t, ctx, ti, authCtx.ActiveOrganizationID, projectB, "run_query_b")

	listAssistantRows := func(callCtx context.Context) map[string]*gen.AuditLog {
		result, listErr := ti.service.List(callCtx, &gen.ListPayload{
			SubjectType: new("assistant"),
		})
		require.NoError(t, listErr)
		byID := make(map[string]*gen.AuditLog, len(result.Logs))
		for _, entry := range result.Logs {
			byID[entry.ID] = entry
		}
		return byID
	}

	assertParamsOmitted := func(t *testing.T, byID map[string]*gen.AuditLog) {
		t.Helper()
		require.Contains(t, byID, rowA.String())
		require.Contains(t, byID, rowB.String())
		for _, entry := range byID {
			require.NotContains(t, entry.Metadata, "params")
			require.NotContains(t, entry.Metadata, "params_truncated")
			require.NotEmpty(t, entry.Metadata["tool_name"])
			require.Equal(t, "analytics", entry.Metadata["toolset_slug"])
		}
	}

	t.Run("member omits params", func(t *testing.T) {
		t.Parallel()
		assertParamsOmitted(t, listAssistantRows(memberContext(t, ctx)))
	})

	t.Run("producer api key omits params", func(t *testing.T) {
		t.Parallel()
		assertParamsOmitted(t, listAssistantRows(producerAPIKeyContext(ctx, authCtx)))
	})

	t.Run("session with log read omits params", func(t *testing.T) {
		t.Parallel()

		logReadCtx := authztest.WithExactGrants(
			t,
			ctx,
			authz.NewGrant(authz.ScopeOrgRead, authz.WildcardResource),
			authz.NewGrant(authz.ScopeLogRead, projectA.String()),
		)
		assertParamsOmitted(t, listAssistantRows(logReadCtx))
	})

	t.Run("support session omits params for customer org", func(t *testing.T) {
		t.Parallel()

		supportAuth := *authCtx
		supportAuth.IsAdmin = true
		supportAuth.SupportOrganizationID = authCtx.ActiveOrganizationID
		supportCtx := contextvalues.WithValidatedSupportSession(ctx, &supportAuth)
		supportCtx = authztest.WithExactGrants(
			t,
			supportCtx,
			authz.NewGrant(authz.ScopeOrgRead, authz.WildcardResource),
			authz.NewGrant(authz.ScopeLogRead, authz.WildcardResource),
		)

		assertParamsOmitted(t, listAssistantRows(supportCtx))
	})
}

func TestAuditService_List_SupportSessionInDemoOrgOmitsLegacyParams(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)
	authCtx := testAuthContext(t, ctx)

	require.NoError(t, testrepo.New(ti.conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
		ID:                 constants.DemoOrganizationID,
		Name:               "Demo",
		Slug:               "demo-audit-content-scope",
		GramAccountType:    "enterprise",
		FreeTrialStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		FreeTrialEndsAt:    pgtype.Timestamptz{Time: time.Now().UTC().Add(24 * time.Hour), Valid: true},
	}))
	demoProject, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
		Name:           "Demo Project",
		Slug:           "demo-project",
		OrganizationID: constants.DemoOrganizationID,
	})
	require.NoError(t, err)

	rowID := seedAssistantToolCallWithParams(t, ctx, ti, constants.DemoOrganizationID, demoProject.ID, "demo_tool")

	demoAuth := *authCtx
	demoAuth.ActiveOrganizationID = constants.DemoOrganizationID
	demoAuth.ProjectID = &demoProject.ID
	demoAuth.IsAdmin = true
	demoAuth.SupportOrganizationID = constants.DemoOrganizationID
	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &demoAuth)
	supportCtx = authztest.WithExactGrants(
		t,
		supportCtx,
		authz.NewGrant(authz.ScopeOrgRead, authz.WildcardResource),
		authz.NewGrant(authz.ScopeLogRead, authz.WildcardResource),
	)

	result, err := ti.service.List(supportCtx, &gen.ListPayload{
		SubjectType: new("assistant"),
	})
	require.NoError(t, err)
	require.Len(t, result.Logs, 1)
	require.Equal(t, rowID.String(), result.Logs[0].ID)
	require.Equal(t, "demo_tool", result.Logs[0].Metadata["tool_name"])
	require.NotContains(t, result.Logs[0].Metadata, "params")
	require.NotContains(t, result.Logs[0].Metadata, "params_truncated")
}

func TestAuditService_List_HandlesLargeJSONNumbersInLegacyParams(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestAuditService(t)
	authCtx := testAuthContext(t, ctx)

	insertAuditLog(t, ctx, ti, auditLogSeed{
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
		actorID:        "user:assistant-owner",
		actorType:      "user",
		action:         string(audit.ActionAssistantToolCall),
		subjectID:      uuid.NewString(),
		subjectType:    "assistant",
		metadata:       []byte(`{"tool_name":"big_number_tool","params":{"value":1e400},"params_truncated":false}`),
	})

	memberRes, err := ti.service.List(memberContext(t, ctx), &gen.ListPayload{
		SubjectType: new("assistant"),
	})
	require.NoError(t, err)
	require.Len(t, memberRes.Logs, 1)
	require.Equal(t, "big_number_tool", memberRes.Logs[0].Metadata["tool_name"])
	require.NotContains(t, memberRes.Logs[0].Metadata, "params")
	require.NotContains(t, memberRes.Logs[0].Metadata, "params_truncated")
}
