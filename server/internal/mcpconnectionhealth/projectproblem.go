package mcpconnectionhealth

import (
	"context"
	"slices"

	"github.com/google/uuid"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
)

// ViewerScope says whether the caller reads everyone's connections in the
// project or only their own, by the same rule as every connection read.
func (s *Service) ViewerScope(ctx context.Context) (gen.ConnectionViewerScope, error) {
	c, err := s.beginLogs(ctx, nil)
	if err != nil {
		return "", err
	}
	if err := c.refuseHidden(); err != nil {
		return "", err
	}
	return c.viewerScope(), nil
}

// GetProjectSuspectedProblem is one of the project's suspected problems, as
// listProjectSuspectedProblems groups it, with the detail getSuspectedProblem
// gives one MCP sign-in's problem. It is the Platform MCP's read: ctx carries the
// caller's grants and an auth context naming the project. Each person carries
// their email, which the caller masks. A caller without log:read gets no
// problem, as on the dashboard.
func (s *Service) GetProjectSuspectedProblem(ctx context.Context, problemID string) (res *gen.GetSuspectedProblemResult, err error) {
	ctx, cancel := s.problemsContext(ctx)
	defer cancel()
	defer func() { err = s.answerProblems(ctx, err) }()
	c, err := s.beginLogs(ctx, nil)
	if err != nil {
		return nil, err
	}
	if err := c.refuseHidden(); err != nil {
		return nil, err
	}
	result := &gen.GetSuspectedProblemResult{LoggingEnabled: false, ViewerScope: c.viewerScope(), PeopleHidden: nil, Found: false, Problem: nil}
	// A problem names other people; a caller who may not read them learns nothing more, logging included.
	if c.ownSubjects != nil {
		return result, nil
	}
	if result.LoggingEnabled, err = s.loggingOn(ctx, c); err != nil || !result.LoggingEnabled {
		return result, err
	}
	recordedSince, err := s.logsOnSince(ctx, c.organizationID)
	if err != nil {
		return nil, err
	}
	// The project's list and every problem read from it share one grouping per project.
	read, err := s.sharedProjectProblems(ctx, c, recordedSince)
	if err != nil {
		return nil, err
	}
	if !read.loggingEnabled {
		result.LoggingEnabled = false
		return result, nil
	}
	i := slices.IndexFunc(read.grouped, func(p problems.Problem) bool { return p.ID == problemID })
	if i < 0 {
		return result, nil
	}
	detail, err := s.problemDetail(ctx, c, read.grouped[i], uuid.Nil, nil, "", s.now(), true)
	if err != nil {
		return nil, err
	}
	result.Found, result.Problem = true, detail
	return result, nil
}
