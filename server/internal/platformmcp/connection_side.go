package platformmcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// ConnectionSideStatus is what the connection side of a diagnosis found. The set is closed.
type ConnectionSideStatus string

const (
	// ConnectionSidePeopleFailing is a server people cannot connect to now.
	ConnectionSidePeopleFailing ConnectionSideStatus = "people_failing_to_connect"
	// ConnectionSideNoneListed is a server no suspected connection problem lists now.
	ConnectionSideNoneListed ConnectionSideStatus = "no_connection_problem_listed"
	// ConnectionSideNotChecked is a connection side that could not be read. It never means nobody is failing.
	ConnectionSideNotChecked ConnectionSideStatus = "not_checked"
)

// maxConnectionSideProblems bounds the problems a diagnosis names; list_connection_problems reads the rest.
const maxConnectionSideProblems = 5

// MCPConnectionSide is who cannot connect to one server now, read from the project's
// suspected connection problems as list_connection_problems with this mcp_id reads them.
type MCPConnectionSide struct {
	Status ConnectionSideStatus `json:"status"`
	// PeopleFailing counts the distinct people in those problems who failed on this server.
	PeopleFailing int64 `json:"people_failing"`
	// ProblemsTotal counts the suspected problems with a failure on this server.
	ProblemsTotal int64                      `json:"problems_total"`
	Problems      []MCPConnectionSideProblem `json:"problems"`
	// ProblemsTruncated reports more problems than are named here.
	ProblemsTruncated bool   `json:"problems_truncated,omitempty"`
	Message           string `json:"message"`
}

// MCPConnectionSideProblem is one suspected connection problem on the server, in the
// words list_connection_problems uses.
type MCPConnectionSideProblem struct {
	ProblemID string `json:"problem_id"`
	Headline  string `json:"headline"`
	// Part is which part of the connection failed.
	Part           string `json:"part"`
	PeopleOnServer int64  `json:"people_on_server"`
	Since          string `json:"since"`
	SinceStart     string `json:"since_start"`
}

const (
	connectionSideUnavailable = "Connection health reads are not available on this server, so whether people can connect to it was not checked. These results cover tool calls only."
	connectionSideSwitchedOff = "Connection health is not switched on for you or your organization, so whether people can connect to this server was not checked. These results cover tool calls only."
	connectionSideNeedsRead   = "Whether people can connect to this server was not checked: reading other people's connections needs " + ConnectionLogPermission + ". These results cover tool calls only."
	connectionSideLogsOff     = "Connection logging is off for this organization, so whether people can connect to this server was not checked. These results cover tool calls only."
	connectionSideUnreadable  = "Whether people can connect to this server could not be read just now, so it was not checked. These results cover tool calls only; list_connection_problems with this mcp_id reads it."
	connectionSideNoneListed  = "No suspected connection problem lists this server now. A problem is listed when 2 or more people fail the same way, or one person fails for 24 hours; for one person's recent failures use explain_mcp_connection."
)

func connectionSideNotChecked(message string) MCPConnectionSide {
	return MCPConnectionSide{Status: ConnectionSideNotChecked, PeopleFailing: 0, ProblemsTotal: 0, Problems: []MCPConnectionSideProblem{}, ProblemsTruncated: false, Message: message}
}

// ServerConnectionSide reads who cannot connect to one server now. A read that cannot
// be made is reported as not checked, never as nobody failing.
func (s *ConnectionHealthService) ServerConnectionSide(ctx context.Context, principal Principal, projectID, mcpID string) MCPConnectionSide {
	if s == nil || s.health == nil || s.reader == nil {
		return connectionSideNotChecked(connectionSideUnavailable)
	}
	serverID, ok := connectionServerID(mcpID)
	if !ok {
		return connectionSideNotChecked(connectionSideUnreadable)
	}
	// The diagnosis that asks has already spent the budget, so this read spends none and
	// leaves the allowance for the follow-up tools it points to.
	project, err := s.reader.ResolveProjectRead(ctx, principal, FindMCPInput{ProjectID: projectID, ProjectSlug: "", Query: "", Cursor: "", Limit: 0, Readiness: ""})
	if err != nil {
		return s.connectionSideError(ctx, err)
	}
	scoped, err := s.projectContext(ctx, project)
	if err != nil {
		return s.connectionSideError(ctx, err)
	}
	viewer, err := s.health.ViewerScope(scoped)
	if err != nil {
		return s.connectionSideError(ctx, err)
	}
	if viewer != "all" {
		return connectionSideNotChecked(connectionSideNeedsRead)
	}
	on, err := s.health.ListProjectSuspectedProblemsOn(scoped, serverID)
	if err != nil {
		return s.connectionSideError(ctx, err)
	}
	switch {
	case on.ListProjectSuspectedProblemsResult == nil:
		return connectionSideNotChecked(connectionSideUnreadable)
	case on.ViewerScope != "all":
		return connectionSideNotChecked(connectionSideNeedsRead)
	case !on.LoggingEnabled:
		return connectionSideNotChecked(connectionSideLogsOff)
	}
	side := MCPConnectionSide{Status: ConnectionSideNoneListed, PeopleFailing: on.People, ProblemsTotal: on.ProblemsTotal, Problems: []MCPConnectionSideProblem{}, ProblemsTruncated: false, Message: connectionSideNoneListed}
	for _, p := range on.Problems[:min(len(on.Problems), maxConnectionSideProblems)] {
		side.Problems = append(side.Problems, MCPConnectionSideProblem{
			ProblemID: p.ID, Headline: plainText(p.Headline), Part: partLabel(p.Part),
			PeopleOnServer: conv.PtrValOr(p.PeopleOnServerCount, 0), Since: p.Since, SinceStart: string(conv.PtrValOr(p.SinceStart, "first_failure")),
		})
	}
	side.ProblemsTruncated = int64(len(side.Problems)) < side.ProblemsTotal
	if side.PeopleFailing > 0 || side.ProblemsTotal > 0 {
		side.Status = ConnectionSidePeopleFailing
		side.Message = peopleFailingMessage(side.PeopleFailing, side.ProblemsTotal)
	}
	return side
}

func peopleFailingMessage(people, problems int64) string {
	who := fmt.Sprintf("%d people have", people)
	if people == 1 {
		who = "1 person has"
	}
	listed := fmt.Sprintf("%d suspected connection problems list", problems)
	if problems == 1 {
		listed = "1 suspected connection problem lists"
	}
	return who + " a connection failure on this server that has not cleared, recorded in Connection Logs: " + listed + " it. Most connection failures happen before any tool call, so the tool-call outcomes do not count them; a failed tool call can be recorded in both. Read them with list_connection_problems with this mcp_id, then explain_connection_problem for who, which apps and why."
}

// connectionSideError says why the connection side was not read. Expected refusals are not logged.
func (s *ConnectionHealthService) connectionSideError(ctx context.Context, err error) MCPConnectionSide {
	switch {
	case errors.Is(err, mcpconnectionhealth.ErrSwitchedOff):
		return connectionSideNotChecked(connectionSideSwitchedOff)
	case errors.Is(err, ErrForbidden), errors.Is(err, ErrUnauthorized):
		return connectionSideNotChecked(connectionSideNeedsRead)
	}
	if shareable, ok := errors.AsType[*oops.ShareableError](err); ok {
		switch shareable.Code {
		case oops.CodeForbidden, oops.CodeUnauthorized:
			return connectionSideNotChecked(connectionSideNeedsRead)
		case oops.CodeUnavailable, oops.CodeNotFound:
			return connectionSideNotChecked(connectionSideUnreadable)
		default:
		}
	}
	if _, refused := errors.AsType[*ToolRefusalError](err); !refused && ctx.Err() == nil && !errors.Is(err, mcpconnectionhealth.ErrRolloutUnknown) && !errors.Is(err, ErrOperationRateLimited) {
		s.reader.logger.WarnContext(ctx, "read connection side of mcp diagnostics", attr.SlogError(err))
	}
	return connectionSideNotChecked(connectionSideUnreadable)
}
