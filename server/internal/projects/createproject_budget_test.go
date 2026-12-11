package projects_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	projectsserver "github.com/speakeasy-api/gram/server/gen/http/projects/server"
	gen "github.com/speakeasy-api/gram/server/gen/projects"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/projects"
	"github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

func newBudgetedProjectsService(t *testing.T, ti *testInstance, budget projects.CreateBudget) *projects.Service {
	t.Helper()

	logger := testenv.NewLogger(t)
	engine := authz.NewEngine(logger, ti.conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	return projects.NewService(logger, testenv.NewTracerProvider(t), ti.conn, ti.sessionManager, engine, audit.NewLogger(), nil, false, budget)
}

func createProjectPayload(organizationID, name string) *gen.CreateProjectPayload {
	return &gen.CreateProjectPayload{ApikeyToken: nil, SessionToken: nil, OrganizationID: organizationID, Name: name}
}

// requireCreateProjectStatus asserts the service error's code and the HTTP
// status the generated createProject encoder writes for it.
func requireCreateProjectStatus(t *testing.T, err error, code oops.Code, status int) {
	t.Helper()

	var shareableErr *oops.ShareableError
	require.ErrorAs(t, err, &shareableErr)
	require.Equal(t, code, shareableErr.Code)

	response := httptest.NewRecorder()
	encode := projectsserver.EncodeCreateProjectError(goahttp.ResponseEncoder, nil)
	require.NoError(t, encode(t.Context(), response, shareableErr.AsGoa(t.Context())))
	require.Equal(t, status, response.Code)
}

func organizationProjectCount(t *testing.T, ti *testInstance, organizationID string) int {
	t.Helper()

	items, err := repo.New(ti.conn).ListProjectsByOrganization(t.Context(), organizationID)
	require.NoError(t, err)
	return len(items)
}

func TestCreateProjectRefusedPastUserBudget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProjectsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	const userRate = 2
	svc := newBudgetedProjectsService(t, ti, newTestCreateBudget(t, ti.redisClient, userRate, testCreateBudgetRate))
	before := organizationProjectCount(t, ti, authCtx.ActiveOrganizationID)

	for i := range userRate {
		_, err := svc.CreateProject(ctx, createProjectPayload(authCtx.ActiveOrganizationID, fmt.Sprintf("budget-user-%d", i)))
		require.NoError(t, err)
	}

	_, err := svc.CreateProject(ctx, createProjectPayload(authCtx.ActiveOrganizationID, "budget-user-over"))
	requireCreateProjectStatus(t, err, oops.CodeRateLimitExceeded, http.StatusTooManyRequests)
	require.Equal(t, before+userRate, organizationProjectCount(t, ti, authCtx.ActiveOrganizationID))
}

func TestCreateProjectRefusedPastOrganizationBudget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProjectsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	const organizationRate = 1
	svc := newBudgetedProjectsService(t, ti, newTestCreateBudget(t, ti.redisClient, testCreateBudgetRate, organizationRate))

	_, err := svc.CreateProject(ctx, createProjectPayload(authCtx.ActiveOrganizationID, "budget-org-first"))
	require.NoError(t, err)

	_, err = svc.CreateProject(ctx, createProjectPayload(authCtx.ActiveOrganizationID, "budget-org-over"))
	requireCreateProjectStatus(t, err, oops.CodeRateLimitExceeded, http.StatusTooManyRequests)
}

func TestCreateProjectRefusedWithoutBudget(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestProjectsService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	svc := newBudgetedProjectsService(t, ti, projects.CreateBudget{User: nil, Organization: nil})
	before := organizationProjectCount(t, ti, authCtx.ActiveOrganizationID)

	_, err := svc.CreateProject(ctx, createProjectPayload(authCtx.ActiveOrganizationID, "budget-missing"))
	requireCreateProjectStatus(t, err, oops.CodeUnexpected, http.StatusInternalServerError)
	require.Equal(t, before, organizationProjectCount(t, ti, authCtx.ActiveOrganizationID))
}
