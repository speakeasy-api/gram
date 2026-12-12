package platformmcp

import (
	"context"
	"errors"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
)

// stubConnectionHealth composes the connection tools where no read is made.
type stubConnectionHealth struct{}

var errStubConnectionHealth = errors.New("stub connection health is never read")

func (stubConnectionHealth) ListProjectSuspectedProblems(context.Context, *gen.ListProjectSuspectedProblemsPayload) (*gen.ListProjectSuspectedProblemsResult, error) {
	return nil, errStubConnectionHealth
}

func (stubConnectionHealth) GetProjectSuspectedProblem(context.Context, string) (*gen.GetSuspectedProblemResult, error) {
	return nil, errStubConnectionHealth
}

func (stubConnectionHealth) GetPersonReport(context.Context, mcpconnectionhealth.PersonQuery) (*mcpconnectionhealth.PersonReport, error) {
	return nil, errStubConnectionHealth
}

func (stubConnectionHealth) ListProjectSuspectedProblemsOn(context.Context, string) (mcpconnectionhealth.ServerProblems, error) {
	return mcpconnectionhealth.ServerProblems{}, errStubConnectionHealth
}

func (stubConnectionHealth) GetSignInSuspectedProblem(context.Context, *gen.GetSuspectedProblemPayload) (*gen.GetSuspectedProblemResult, error) {
	return nil, errStubConnectionHealth
}

func (stubConnectionHealth) ViewerScope(context.Context) (gen.ConnectionViewerScope, error) {
	return "", errStubConnectionHealth
}
