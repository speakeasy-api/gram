package platformmcp

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestServerConnectionSide_CountsPeopleFailingOnTheServer(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_side_failing")
	server := uuid.NewString()
	problem := listedProblem("problem-1", server)
	problem.Part = "speakeasy"
	problem.PeopleOnServerCount = new(int64(8))
	f.health.onList = &gen.ListProjectSuspectedProblemsResult{LoggingEnabled: true, ViewerScope: "all", Problems: []*gen.ProjectSuspectedProblem{problem}, ProblemsTotal: 1}
	f.health.onPeople = 8

	got := f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, server, f.health.on)
	require.Equal(t, ConnectionSidePeopleFailing, got.Status)
	require.EqualValues(t, 8, got.PeopleFailing)
	require.EqualValues(t, 1, got.ProblemsTotal)
	require.Len(t, got.Problems, 1)
	require.Equal(t, "the app connecting to Speakeasy", got.Problems[0].Part)
	require.EqualValues(t, 8, got.Problems[0].PeopleOnServer)
	require.NotContains(t, got.Problems[0].Headline, "\n", "headlines are kept to one plain line")
	require.Equal(t, "earliest_seen", got.Problems[0].SinceStart)
	require.Contains(t, got.Message, "8 people have a connection failure on this server")
	require.Contains(t, got.Message, "can be recorded in both", "a failed tool call can be in both sources")
	require.Contains(t, got.Message, "list_connection_problems")
}

func TestServerConnectionSide_NothingListed(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_side_none")
	f.health.onList = &gen.ListProjectSuspectedProblemsResult{LoggingEnabled: true, ViewerScope: "all", Problems: []*gen.ProjectSuspectedProblem{}, ProblemsTotal: 0}
	got := f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), uuid.NewString())
	require.Equal(t, ConnectionSideNoneListed, got.Status)
	require.Zero(t, got.PeopleFailing)
	require.NotNil(t, got.Problems)
}

func TestServerConnectionSide_NotCheckedIsNeverClean(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_side_unchecked")
	server := uuid.NewString()

	f.health.onList = &gen.ListProjectSuspectedProblemsResult{LoggingEnabled: false, ViewerScope: "all", Problems: nil, ProblemsTotal: 0}
	got := f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, ConnectionSideNotChecked, got.Status)
	require.Contains(t, got.Message, "logging is off")

	f.health.viewer = "own"
	got = f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, ConnectionSideNotChecked, got.Status)
	require.Contains(t, got.Message, ConnectionLogPermission)
	f.health.viewer = ""

	f.health.err = mcpconnectionhealth.ErrSwitchedOff
	got = f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, ConnectionSideNotChecked, got.Status)
	require.Contains(t, got.Message, "not switched on")

	f.health.err = oops.E(oops.CodeUnavailable, errors.New("slow"), "slow")
	got = f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, ConnectionSideNotChecked, got.Status)

	var unavailable *ConnectionHealthService
	got = unavailable.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, ConnectionSideNotChecked, got.Status)
	require.Contains(t, got.Message, "tool calls only")
}

func TestListConnectionProblems_RefusesAMalformedServerID(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_problems_malformed")
	f.health.onList = &gen.ListProjectSuspectedProblemsResult{LoggingEnabled: true, ViewerScope: "all", Problems: []*gen.ProjectSuspectedProblem{}, ProblemsTotal: 0}
	for _, id := range []string{"not-an-id", "gateway:" + uuid.NewString(), uuid.Nil.String(), "(" + uuid.NewString() + ")", "{" + uuid.NewString() + "}", "urn:uuid:" + uuid.NewString()} {
		_, err := f.service.ListConnectionProblems(f.ctx, f.principal, ListConnectionProblemsInput{ProjectID: f.project.ID.String(), ProjectSlug: "", MCPID: id})
		requireRefusal(t, err, "invalid_request")
		require.NotContains(t, err.Error(), "No suspected problems")
	}
	require.Empty(t, f.health.on, "a malformed id reads nothing")
}

func TestWithConnectionSide(t *testing.T) {
	t.Parallel()
	failing := MCPConnectionSide{Status: ConnectionSidePeopleFailing, PeopleFailing: 8, ProblemsTotal: 1, Problems: []MCPConnectionSideProblem{}, ProblemsTruncated: false, Message: "8 people cannot connect"}

	clean := attributeFault(Readiness{}, false, outcomeTotals{Total: 40, Success: 40}, outcomeTotals{})
	require.Equal(t, FaultNone, clean.Fault)
	require.Equal(t, reasonNoFailures, clean.Reason)

	got := withConnectionSide(clean, failing)
	require.Equal(t, FaultIndeterminate, got.Fault, "people failing to connect is never no fault")
	require.Equal(t, reasonPeopleCannotConnect, got.Reason)
	require.Equal(t, failing, got.Connections)

	silent := withConnectionSide(attributeFault(Readiness{}, false, outcomeTotals{}, outcomeTotals{}), failing)
	require.Equal(t, reasonPeopleCannotConnect, silent.Reason, "nobody reaching a tool call is the connection finding, not silence")

	busy := attributeFault(Readiness{}, false, outcomeTotals{Total: 40, Success: 40}, outcomeTotals{Total: 140, Success: 140})
	require.Equal(t, FaultScopeOrganizationWide, busy.Scope)
	require.Equal(t, FaultScopeUnknown, withConnectionSide(busy, failing).Scope, "a tool-call rate comparison says nothing about where connections fail")

	failingCalls := attributeFault(Readiness{}, false, outcomeTotals{Total: 20, Success: 2, Unauthorized: 18}, outcomeTotals{})
	got = withConnectionSide(failingCalls, failing)
	require.Equal(t, FaultGramConfiguration, got.Fault, "a failing call pattern keeps its own verdict")
	require.Equal(t, reasonUnauthorizedDominant, got.Reason)
	require.Equal(t, ConnectionSidePeopleFailing, got.Connections.Status)

	healthy := withConnectionSide(clean, MCPConnectionSide{Status: ConnectionSideNoneListed, PeopleFailing: 0, ProblemsTotal: 0, Problems: []MCPConnectionSideProblem{}, ProblemsTruncated: false, Message: ""})
	require.Equal(t, FaultNone, healthy.Fault)
	require.Equal(t, reasonNoFailures, healthy.Reason)

	unchecked := withConnectionSide(clean, connectionSideNotChecked(connectionSideLogsOff))
	require.Equal(t, FaultNone, unchecked.Fault)
	require.Equal(t, ConnectionSideNotChecked, unchecked.Connections.Status, "the verdict says the connection side was not checked")
}

func TestDiagnosticsTargetError(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, diagnosticsTargetError("x", ErrDiagnosticsTargetNotFound), ErrDiagnosticsTargetNotFound)
	require.Same(t, ErrForbidden, diagnosticsTargetError("x", errors.Join(ErrForbidden)), "a project the caller cannot read answers with the bare refusal")
	result, ok := operationBudgetToolResult(diagnosticsTargetError("x", ErrDiagnosticsTargetNotFound))
	require.True(t, ok)
	require.True(t, result.IsError)
	refusal, _ := refusalFromResult(result)
	require.Contains(t, refusal.Payload, "mcp_not_found")
	require.Contains(t, refusal.Payload, "will not help")
	require.Contains(t, refusal.Payload, "gateway")
}

func TestServerConnectionSide_SpendsNoBudget(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_connection_side_budget")
	f.service.budget = denyBudget()
	f.health.viewer = "own"
	got := f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), uuid.NewString())
	require.Equal(t, connectionSideNeedsRead, got.Message, "a caller who cannot read others' connections is told so")
	require.Empty(t, f.health.on)

	// The diagnosis already paid; a spent budget must not hide the connection side or
	// leave the follow-up tools with less allowance.
	f.health.viewer = ""
	server := uuid.NewString()
	f.service.ServerConnectionSide(f.ctx, f.principal, f.project.ID.String(), server)
	require.Equal(t, server, f.health.on, "the read is made with the budget spent")
}

func TestGetMCPForDiagnostics_UnknownServerIsNotFound(t *testing.T) {
	t.Parallel()
	f := newConnectionProblemsFixture(t, "platform_mcp_diagnostics_unknown_server")
	_, err := f.service.reader.GetMCPForDiagnostics(f.ctx, f.principal, GetMCPInput{ProjectID: f.project.ID.String(), MCPID: uuid.NewString()})
	require.ErrorIs(t, err, ErrDiagnosticsTargetNotFound, "an unknown or gateway ID answers not found, not a retryable failure")
	_, err = f.service.reader.GetMCPForDiagnostics(f.ctx, f.principal, GetMCPInput{ProjectID: unknownProjectID.String(), MCPID: uuid.NewString()})
	require.ErrorIs(t, err, ErrForbidden, "an unknown project stays forbidden")
	require.Same(t, ErrForbidden, diagnosticsTargetError("resolve diagnostics mcp", err))
}
