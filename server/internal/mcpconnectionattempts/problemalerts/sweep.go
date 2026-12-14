// Package problemalerts reads the suspected connection problems listed now across
// projects, for staff: the hourly alerting job and the staff admin list.
//
// A run reads the suspected problems of every project with a recent failed connection,
// as the dashboard shows them at that moment, and logs one line per problem. It decides
// nothing about which problems are new: the alerting monitor groups lines by problem key
// and alerts when a key starts appearing. Customers see nothing.
package problemalerts

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
)

const (
	// Message is the log message of a listed suspected problem. Staff alerting matches on it.
	Message = "suspected MCP connection problem listed"

	// SummaryMessage is the log message every finished run writes, so a missing run shows.
	SummaryMessage = "suspected MCP connection problem alerts run finished"

	// FailedMessage is the log message of a run that could not find its projects.
	FailedMessage = "suspected MCP connection problem alerts run failed"

	// OnePersonKey is the problem key of every one-person problem: their id is derived from the person.
	OnePersonKey = "one_person"

	// Budget bounds a run: projects not started by then are left out.
	Budget = 15 * time.Minute
)

// Run logs every problem listed at now, in every tier. A repeated run only logs the same problems again.
func (r *Reader) Run(ctx context.Context, now time.Time) (Result, error) {
	res, err := r.Read(ctx, now, Scan{Tier: "", Budget: Budget, StartBy: time.Time{}}, func(ctx context.Context, p Project) error {
		r.log(ctx, p)
		return nil
	})
	if err != nil {
		r.logger.ErrorContext(ctx, FailedMessage, attr.SlogError(err))
		return res, err
	}

	r.logger.InfoContext(ctx, SummaryMessage,
		attr.SlogConnectionProblemAlertsCandidates(res.Candidates),
		attr.SlogConnectionProblemAlertsRead(res.Read),
		attr.SlogConnectionProblemAlertsLogsOff(res.LogsOff),
		attr.SlogConnectionProblemAlertsFailed(res.Failed),
		attr.SlogConnectionProblemAlertsLeftOut(res.LeftOut),
		attr.SlogConnectionProblemAlertsTruncated(res.Truncated),
		attr.SlogConnectionProblemAlertsReported(res.Reported),
	)
	// A run whose context ended before any project was read failed, as one whose every read failed.
	if res.Read == 0 && (res.Failed > 0 || (ctx.Err() != nil && res.LeftOut > 0)) {
		return res, fmt.Errorf("read suspected problems of %d projects: no read succeeded", res.Failed+res.LeftOut)
	}
	return res, nil
}

// log writes one line per problem the project lists.
func (r *Reader) log(ctx context.Context, p Project) {
	for _, problem := range p.Problems {
		attrs := []any{
			attr.SlogOrganizationID(p.OrganizationID),
			attr.SlogProjectID(p.ProjectID.String()),
			attr.SlogOrganizationAccountType(p.AccountType),
			attr.SlogConnectionProblemKey(Key(problem)),
			attr.SlogConnectionProblemRule(string(problem.Rule)),
			attr.SlogConnectionProblemScope(string(problem.Scope.Kind)),
			attr.SlogConnectionProblemPart(string(problem.Part)),
			attr.SlogConnectionWhoFixes(string(problem.WhoFixes)),
			attr.SlogConnectionReason(latestReason(problem)),
			attr.SlogConnectionProblemPeople(problem.People),
		}
		if server := OneServer(problem); server != "" {
			attrs = append(attrs, attr.SlogMcpServerID(server))
		}
		r.logger.InfoContext(ctx, Message, attrs...)
	}
}

// Key identifies the problem across reads. A problem's id hashes its organization, scope
// and way of failing; a one-person problem's scope is the person, so it gets OnePersonKey.
func Key(p problems.Problem) string {
	if p.Scope.Kind == problems.ScopePerson {
		return OnePersonKey
	}
	return p.ID
}

// latestReason is the reason of the problem's latest failure.
func latestReason(p problems.Problem) string {
	if len(p.Episodes) == 0 {
		return ""
	}
	return slices.MaxFunc(p.Episodes, func(a, b mcpconnectionattempts.FailingPerson) int {
		return a.LastFailureAt.Compare(b.LastFailureAt)
	}).Reason
}
