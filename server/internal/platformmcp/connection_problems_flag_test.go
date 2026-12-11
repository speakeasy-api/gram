package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

// emailRecorder records the email the read's auth context carried.
type emailRecorder struct {
	*fakeConnectionHealth
	email *string
}

func (r *emailRecorder) ViewerScope(ctx context.Context) (gen.ConnectionViewerScope, error) {
	if authCtx, ok := contextvalues.GetAuthContext(ctx); ok && authCtx != nil {
		r.email = authCtx.Email
	}
	return r.fakeConnectionHealth.ViewerScope(ctx)
}

// requireRefusalMessage asserts a refusal's code and exact message.
func requireRefusalMessage(t *testing.T, err error, code, message string) {
	t.Helper()
	refusal, ok := errors.AsType[*ToolRefusalError](err)
	require.True(t, ok, "%v", err)
	require.Equal(t, code, refusal.Code)
	var payload operationBudgetResult
	require.NoError(t, json.Unmarshal([]byte(refusal.Payload), &payload))
	require.Equal(t, message, payload.Message)
}

func switchedOff() error {
	return oops.E(oops.CodeNotFound, mcpconnectionhealth.ErrSwitchedOff, "%s", oops.CodeNotFound.UserMessage())
}

func TestConnectionProblems_ReadAsThePersonTheCallIsFor(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_problems_flag_person")
	recorder := &emailRecorder{fakeConnectionHealth: f.health, email: nil}
	f.service.health = recorder
	f.health.list = &gen.ListProjectSuspectedProblemsResult{LoggingEnabled: true, ViewerScope: "all", Problems: nil, ProblemsTotal: 0}

	_, err := f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: ""})
	require.NoError(t, err)
	require.Nil(t, recorder.email, "a person with no stored profile is read as the organization")

	_, err = usersrepo.New(f.service.reader.db).UpsertUser(t.Context(), usersrepo.UpsertUserParams{ID: f.principal.UserID, Email: "member@example.com", DisplayName: "Member", PhotoUrl: pgtype.Text{}, Admin: false})
	require.NoError(t, err)
	_, err = f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: ""})
	require.NoError(t, err)
	require.NotNil(t, recorder.email)
	require.Equal(t, "member@example.com", *recorder.email)

	require.NoError(t, testrepo.New(f.service.reader.db).ForceSoftDeleteUser(t.Context(), f.principal.UserID))
	recorder.email = nil
	_, err = f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: ""})
	require.NoError(t, err)
	require.Nil(t, recorder.email, "a deleted user is read as the organization")
}

func TestConnectionProblems_SwitchedOffIsNotNotFound(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_problems_switched_off")
	f.health.err = switchedOff()

	_, err := f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: ""})
	requireRefusalMessage(t, err, unavailableCode, connectionHealthNotEnabled)
	_, err = f.service.ExplainConnectionProblem(f.ctx, f.principal, ExplainConnectionProblemInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ProblemID: "x", SignInID: ""})
	requireRefusalMessage(t, err, unavailableCode, connectionHealthNotEnabled)
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: uuid.NewString(), PersonReference: "", AttemptReference: ""})
	requireRefusalMessage(t, err, unavailableCode, connectionHealthNotEnabled)

	f.health.err = oops.E(oops.CodeNotFound, mcpconnectionhealth.ErrRolloutUnknown, "%s", oops.CodeNotFound.UserMessage())
	_, err = f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: ""})
	requireRefusalMessage(t, err, "try_again", connectionRolloutUnknown)

	f.health.err = nil
	f.health.signInErr = switchedOff()
	_, err = f.service.ExplainConnectionProblem(f.ctx, f.principal, ExplainConnectionProblemInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ProblemID: "x", SignInID: uuid.NewString()})
	requireRefusalMessage(t, err, unavailableCode, connectionHealthNotEnabled)
}

func TestConnectionProblems_NotFoundIsNotSwitchedOff(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_problems_not_found")
	f.health.err = oops.C(oops.CodeNotFound)

	_, err := f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: uuid.NewString()})
	requireRefusalMessage(t, err, "not_found", connectionNotFound)
	_, err = f.service.ExplainMCPConnection(f.ctx, f.principal, ExplainMCPConnectionInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ServerID: uuid.NewString(), PersonReference: "", AttemptReference: ""})
	requireRefusalMessage(t, err, "not_found", connectionNotFound)

	f.health.err = nil
	f.health.problem = &gen.GetSuspectedProblemResult{LoggingEnabled: true, ViewerScope: "all", Found: false, Problem: nil}
	got, err := f.service.ExplainConnectionProblem(f.ctx, f.principal, ExplainConnectionProblemInput{ProjectID: f.project.ID.String(), ProjectSlug: "", ProblemID: "gone", SignInID: ""})
	require.NoError(t, err)
	require.False(t, got.Found)
	require.Equal(t, problemNotFound, got.Message)
}

// The flag sees the person through the real external context and acting-surface
// marking, as the Platform MCP and the project assistant's delegated turns build them.
func TestConnectionProblems_FlagAnswersForThePersonThroughTheRealContext(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_connection_problems_flag_real_context")
	require.NoError(t, err)
	principal, project := seedRegistrationLifecycle(t, ctx, conn)
	require.NoError(t, authz.SeedSystemRoleGrants(ctx, conn, principal.OrganizationID))
	seedPlatformMCPAuthorizationMember(t, ctx, conn, principal.OrganizationID, principal.UserID, authz.SystemRoleAdmin)
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)
	redisClient, err := platformMCPInfra.NewRedisClient(t, 0)
	require.NoError(t, err)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billing.NewStubClient(logger, tracerProvider))
	engine := authz.NewEngine(logger, conn, func(context.Context, string) (bool, error) { return false, nil }, workos.NewStubClient())
	authorizer := NewLiveOrgAdminAuthorizer(conn, engine)
	email := principal.UserID + "@example.test"

	for name, tc := range map[string]struct {
		flagFor string
		want    error
	}{
		"person on, organization off": {flagFor: email, want: nil},
		"organization on":             {flagFor: principal.OrganizationID, want: nil},
		"off for both":                {flagFor: "someone-else@example.test", want: mcpconnectionhealth.ErrSwitchedOff},
		"not defined":                 {flagFor: "", want: mcpconnectionhealth.ErrSwitchedOff},
	} {
		for _, surface := range []ActingSurface{SurfacePlatformMCP, SurfaceProjectAssistant} {
			flags := &feature.InMemory{}
			if tc.flagFor != "" {
				flags.SetFlag(feature.FlagMCPConnectionHealth, tc.flagFor, true)
				flags.SetFlag(feature.FlagMCPConnectionHealth, feature.AnyDistinctID, false)
			}
			health := mcpconnectionhealth.NewService(logger, tracerProvider, conn, nil, sessionManager, engine, flags, func(context.Context, string) (bool, error) { return true, nil }, nil)
			service := NewPostgresReader(logger, conn).WithAuthorization(engine).WithConnectionHealth(health, allowBudget(), "connection-problems-test-key").connectionHealth
			require.NotNil(t, service)

			acting := principal
			acting.Surface = surface
			turn := ctx
			if surface == SurfaceProjectAssistant {
				// A delegated turn authenticates with the assistant's agent credential acting for the person.
				agent := urn.NewPrincipal(urn.PrincipalTypeAgent, uuid.NewString())
				turn = contextvalues.WithPrincipalAPIKeyAuthorization(ctx, &contextvalues.AuthContext{ActiveOrganizationID: principal.OrganizationID, APIKeyID: "turn-key", ProjectID: &project.ID, ProjectSlug: &project.Slug}, agent, contextvalues.PrincipalCredential{AuthorizerUserID: principal.UserID})
				turn = contextvalues.SetAssistantPrincipal(turn, contextvalues.AssistantPrincipal{AssistantID: uuid.New()})
			}
			external, err := authorizer.PrepareExternalContext(turn, acting)
			require.NoError(t, err)
			if surface == SurfaceProjectAssistant {
				external = authz.WithPersonDelegatedAssistantTurn(authz.WithoutAdmittedPolicies(external))
			}
			scoped, _, err := service.resolve(ContextWithPrincipal(external, acting), acting, project.ID.String())
			require.NoError(t, err)
			_, err = health.ViewerScope(scoped)
			if tc.want == nil {
				require.NoError(t, err, "%s via %s", name, surface)
			} else {
				require.ErrorIs(t, err, tc.want, "%s via %s", name, surface)
			}
		}
	}
}

func TestConnectionProblems_EmailLookupFailureFallsBackToTheOrganization(t *testing.T) {
	t.Parallel()
	conn, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_connection_problems_email_failure")
	require.NoError(t, err)
	closed, err := pgxpool.New(t.Context(), conn.Config().ConnString())
	require.NoError(t, err)
	closed.Close()
	service := &ConnectionHealthService{health: nil, reader: NewPostgresReader(testenv.NewLogger(t), closed), references: nil, budget: allowBudget(), now: time.Now}
	ctx := contextvalues.SetAuthContext(t.Context(), &contextvalues.AuthContext{ActiveOrganizationID: "org", UserID: "user"})
	project := ResolvedProject{ID: uuid.New(), Name: "Project", Slug: "project"}

	scoped, err := service.projectContext(ctx, project)
	require.NoError(t, err, "a failed lookup does not fail the read")
	authCtx, ok := contextvalues.GetAuthContext(scoped)
	require.True(t, ok)
	require.Nil(t, authCtx.Email)
	require.Equal(t, project.ID, *authCtx.ProjectID)
}
