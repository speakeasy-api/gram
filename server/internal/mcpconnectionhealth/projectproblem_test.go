package mcpconnectionhealth_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	problemsrepo "github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// The project's problem reads with the same id the project's list gives it, with its people and reasons.
func TestGetProjectSuspectedProblem_ReadsTheListedProblem(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	listed := ti.listProject(t, ctx, nil)
	require.Len(t, listed.Problems, 1)

	got, err := ti.service.GetProjectSuspectedProblem(ctx, listed.Problems[0].ID)
	require.NoError(t, err)
	require.True(t, got.LoggingEnabled)
	require.True(t, got.Found)
	require.Equal(t, listed.Problems[0].Headline, got.Problem.Headline)
	require.Equal(t, listed.Problems[0].Fact, got.Problem.Fact)
	require.Len(t, got.Problem.People, 2)
	require.NotEmpty(t, got.Problem.Messages)
	require.Equal(t, mcpconnectionattempts.CodeStaticKeyRejected.String(), got.Problem.Messages[0].Reason)

	missing, err := ti.service.GetProjectSuspectedProblem(ctx, "not-a-problem")
	require.NoError(t, err)
	require.False(t, missing.Found)
}

func TestGetProjectSuspectedProblem_NeedsLogRead(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	id := ti.listProject(t, withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead), nil).Problems[0].ID

	got, err := ti.service.GetProjectSuspectedProblem(withProjectGrants(t, ctx, authz.ScopeProjectRead), id)
	require.NoError(t, err)
	require.Equal(t, gen.ConnectionViewerScope("own"), got.ViewerScope)
	require.False(t, got.Found)
	require.Nil(t, got.Problem)
}

func TestGetProjectSuspectedProblem_SaysLoggingIsOffAndKeepsTheFlag(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	id := ti.listProject(t, ctx, nil).Problems[0].ID

	ti.logsOn.Store(false)
	got, err := ti.service.GetProjectSuspectedProblem(ctx, id)
	require.NoError(t, err)
	require.False(t, got.LoggingEnabled)
	require.False(t, got.Found)

	ti.flags.targetOrganizations()
	_, err = ti.service.GetProjectSuspectedProblem(ctx, id)
	requireOopsCode(t, err, oops.CodeNotFound)
}

// Another project's problem is not found in this one.
func TestGetProjectSuspectedProblem_KeepsToItsProject(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	full := withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	id := ti.listProject(t, full, nil).Problems[0].ID

	other, _ := ti.otherProject(t)
	got, err := ti.service.GetProjectSuspectedProblem(asProject(t, ctx, other, authz.ScopeProjectRead, authz.ScopeLogRead), id)
	require.NoError(t, err)
	require.False(t, got.Found)
}

// A problem only on a removed gateway is not listed for the project, nor read by its id.
func TestProjectSuspectedProblems_LeaveOutARemovedGateway(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	removed := ti.gateway(t, "Old tools")
	ti.failPeople(t, removed, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	listed := ti.listProject(t, ctx, nil)
	require.Len(t, listed.Problems, 1)
	id := listed.Problems[0].ID

	n, err := problemsrepo.New(ti.conn).SoftDeleteGatewayFixture(t.Context(), problemsrepo.SoftDeleteGatewayFixtureParams{ID: removed, ProjectID: ti.project})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	require.Empty(t, ti.listProject(t, ctx, nil).Problems)
	got, err := ti.service.GetProjectSuspectedProblem(ctx, id)
	require.NoError(t, err)
	require.False(t, got.Found)
}

// Concurrent reads of the project's problems share one grouping.
func TestGetProjectSuspectedProblem_SharesOneGroupingAcrossConcurrentCalls(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)
	ctx = withProjectGrants(t, ctx, authz.ScopeProjectRead, authz.ScopeLogRead)
	ti.failPeople(t, ti.server, 2, time.Hour, mcpconnectionattempts.CodeStaticKeyRejected)
	id := ti.listProject(t, ctx, nil).Problems[0].ID
	const callers = 4
	var reads atomic.Int32
	joined := make(chan struct{}, callers)
	mcpconnectionhealth.SetProjectFlightHooks(ti.service, func() {
		reads.Add(1)
		for range callers {
			<-joined
		}
	}, func() { joined <- struct{}{} }, nil)

	var wg sync.WaitGroup
	found := make([]bool, callers)
	errs := make([]error, callers)
	for i := range callers {
		wg.Go(func() {
			res, err := ti.service.GetProjectSuspectedProblem(ctx, id)
			errs[i] = err
			found[i] = err == nil && res.Found
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), reads.Load())
	for i := range callers {
		require.NoError(t, errs[i])
		require.True(t, found[i])
	}
}
