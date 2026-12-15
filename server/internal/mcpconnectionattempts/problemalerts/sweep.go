// Package problemalerts reads the suspected connection problems listed now across
// projects, for staff: the hourly alerting job and the staff admin list.
//
// A run reads the suspected problems of every project with a recent failed connection,
// as the dashboard shows them at that moment, and logs one line per problem. It decides
// nothing about which problems are new: the alerting monitor groups lines by problem key
// and alerts when a key starts appearing. Customers see nothing.
package problemalerts

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth"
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
// flags choose where each server's sign-in provider is taken from, as serving takes it.
func (r *Reader) Run(ctx context.Context, now time.Time, flags feature.Provider) (Result, error) {
	res, err := r.Read(ctx, now, Scan{Tier: "", Budget: Budget, StartBy: time.Time{}}, func(ctx context.Context, p Project) error {
		r.log(ctx, p, feature.UpstreamIssuerFromAssociations(ctx, flags, p.OrganizationID), now)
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

// log writes one line per problem the project lists. What cannot be read is left off the
// line, never the line: a missing slug is written as its id, so every line groups.
// now is the run's time, which the alert's duration counts to.
func (r *Reader) log(ctx context.Context, p Project, fromAssociations bool, now time.Time) {
	if len(p.Problems) == 0 {
		return
	}
	staff := make([]mcpconnectionhealth.StaffProblem, len(p.Problems))
	for i, problem := range p.Problems {
		staff[i] = mcpconnectionhealth.StaffProblem{Problem: problem, ServerID: OneServer(problem)}
	}
	// Naming is optional: it gets its own short deadline, so it cannot hold the project's read slot.
	naming, cancel := context.WithTimeout(ctx, namingTimeout)
	defer cancel()
	words, err := mcpconnectionhealth.WordForStaff(naming, r.db, p.OrganizationID, p.ProjectID, staff, true)
	if err != nil {
		r.logger.WarnContext(ctx, "name what connection problems are about", attr.SlogError(err), attr.SlogOrganizationID(p.OrganizationID), attr.SlogProjectID(p.ProjectID.String()))
	}
	providers, err := SignInProviders(naming, r.db, p, fromAssociations)
	if err != nil {
		r.logger.WarnContext(ctx, "read sign-in providers of connection problems", attr.SlogError(err), attr.SlogOrganizationID(p.OrganizationID), attr.SlogProjectID(p.ProjectID.String()))
	}
	orgSlug, projectSlug := cmp.Or(p.OrganizationSlug, p.OrganizationID), cmp.Or(p.ProjectSlug, p.ProjectID.String())
	for i, problem := range p.Problems {
		server := staff[i].ServerID
		where := orgSlug + " / " + projectSlug
		attrs := []any{
			attr.SlogOrganizationID(p.OrganizationID),
			attr.SlogOrganizationSlug(orgSlug),
			attr.SlogProjectID(p.ProjectID.String()),
			attr.SlogProjectSlug(projectSlug),
			attr.SlogOrganizationAccountType(p.AccountType),
			attr.SlogConnectionProblemKey(Key(problem)),
			attr.SlogConnectionProblemRule(string(problem.Rule)),
			attr.SlogConnectionProblemScope(string(problem.Scope.Kind)),
			attr.SlogConnectionProblemPart(string(problem.Part)),
			attr.SlogConnectionWhoFixes(string(problem.WhoFixes)),
			attr.SlogConnectionReason(latestReason(problem)),
			attr.SlogConnectionProblemPeople(problem.People),
			attr.SlogConnectionProblemSummary(oneLine(words[i].Headline)),
			attr.SlogConnectionProblemFirstFailureAt(problem.Since, problem.SinceStart == mcpconnectionattempts.StartEarliestSeen),
			attr.SlogConnectionProblemLastFailureAt(problem.LastFailedAt),
		}
		var details []string
		provider := oneLine(providers[i].Slug)
		if provider != "" {
			attrs = append(attrs, attr.SlogConnectionProblemSignInProvider(provider))
			details = append(details, "provider now: "+provider)
		}
		title := []string{cmp.Or(words[i].AlertHeadline, words[i].Headline), "project " + literal(projectSlug)}
		if words[i].AlertServers != "" {
			title = append(title, words[i].AlertServers)
		}
		apps := appNames(problem)
		switch {
		case problem.Rule == problems.RuleSameAppVersion && len(apps) == 1 && apps[0] == attemptlog.AppName(problem.SharedApp.Family):
			// The headline names this one app and its version.
		case len(apps) == 1:
			title = append(title, "all on "+apps[0])
		case len(apps) > 1:
			title = append(title, "on "+strings.Join(apps, ", "))
		}
		if len(apps) > 0 {
			attrs = append(attrs, attr.SlogConnectionProblemApps(apps))
			details = append(details, strings.Join(apps, ", "))
		}
		fix := []string{cmp.Or(words[i].AlertFix, "Fix: unclear")}
		if provider != "" {
			fix = append(fix, "sign-in provider "+literal(provider))
		}
		var success time.Time
		if server != "" {
			serverSlug := cmp.Or(oneLine(words[i].ServerSlug), server)
			where += " / " + serverSlug
			attrs = append(attrs, attr.SlogMcpServerID(server), attr.SlogMcpServerSlug(serverSlug))
			if success = lastSuccess(problem); !success.IsZero() {
				attrs = append(attrs, attr.SlogConnectionProblemLastSuccessAt(success))
				details = append(details, "last success "+success.UTC().Format(attr.ConnectionProblemTimeLayout))
			}
		}
		attrs = append(attrs,
			attr.SlogConnectionProblemWhere(oneLine(where)),
			attr.SlogConnectionProblemTitle(printable(strings.Join(title, " · "))),
			attr.SlogConnectionProblemText(printable(cmp.Or(words[i].AlertCause, "Cause: unknown."))),
			attr.SlogConnectionProblemTimes(times(problem, success, now)),
			attr.SlogConnectionProblemContext(printable(strings.Join(fix, " · "))),
		)
		if len(details) > 0 {
			attrs = append(attrs, attr.SlogConnectionProblemDetails(oneLine(strings.Join(details, " · "))))
		}
		r.logger.InfoContext(ctx, Message, attrs...)
	}
}

// literal marks slugs as code, so Slack shows them as written; a backtick is dropped so it cannot end the mark.
func literal(s string) string {
	s = strings.ReplaceAll(oneLine(s), "`", "")
	if s == "" {
		return ""
	}
	return "`" + s + "`"
}

// slackEscaper escapes what Slack reads as markup: the alert prints these values raw, and an
// issuer host an organization sets can hold "<!channel>".
var slackEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// printable keeps a value to its line and escapes it for Slack, for the attributes the alert prints raw.
func printable(s string) string {
	return slackEscaper.Replace(oneLine(s))
}

// times is when the problem started and how long ago, when it last failed, and the server's last
// recorded direct answer to anyone. Left out when no answer is recorded. A date is written only where the day changes, and
// a year on every date when they span more than one UTC year.
func times(p problems.Problem, success, now time.Time) string {
	since, last := p.Since.UTC(), p.LastFailedAt.UTC()
	years := since.Year() != last.Year() || (!success.IsZero() && success.UTC().Year() != last.Year())
	first := "Since " + shortTime(since, time.Time{}, years) + " UTC"
	age := duration(now.Sub(since))
	if p.SinceStart == mcpconnectionattempts.StartEarliestSeen {
		first += " or earlier"
		age += "+"
	}
	first += " (" + age + ")"
	out := []string{first, "last failure " + shortTime(last, since, years)}
	if !success.IsZero() {
		out = append(out, "server last answered anyone "+shortTime(success, last, years))
	}
	return strings.Join(out, " · ")
}

// duration is how long, compact: minutes under an hour, hours under two days, else days.
func duration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", max(int(d/time.Minute), 0))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}

// shortTime writes t to the minute in UTC, without its date when it falls on after's day, with its year when years.
func shortTime(t, after time.Time, years bool) string {
	t, after = t.UTC(), after.UTC()
	switch {
	case !after.IsZero() && t.Year() == after.Year() && t.YearDay() == after.YearDay():
		return t.Format("15:04")
	case years:
		return t.Format("Jan 2 2006 15:04")
	default:
		return t.Format("Jan 2 15:04")
	}
}

// namingTimeout bounds naming a project's problems and reading their sign-in providers.
const namingTimeout = 5 * time.Second

// oneLine turns line breaks and other control characters into single spaces, so a value
// keeps to its line of an alert.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, unicode.IsControl), " ")
}

// maxApps is the most apps a line names: more says nothing about which app is at fault.
const maxApps = 2

// appNames are the display names of the problem's apps, empty when it has more than maxApps or one has no display name.
func appNames(p problems.Problem) []string {
	var families []string
	for _, e := range p.Episodes {
		if len(e.Apps) == 0 || e.AppsTotal > len(e.Apps) {
			return nil
		}
		for _, app := range e.Apps {
			if app.Family == "" {
				return nil
			}
			if !slices.Contains(families, app.Family) {
				families = append(families, app.Family)
			}
		}
	}
	if len(families) > maxApps {
		return nil
	}
	names := make([]string, 0, len(families))
	for _, family := range families {
		name := attemptlog.AppName(family)
		if name == attemptlog.UnlistedAppName {
			return nil
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// lastSuccess is when the problem's server last answered anyone, zero for never. Through a
// gateway that answer may be another member's, so a problem reached through one has none.
func lastSuccess(p problems.Problem) time.Time {
	var last time.Time
	for _, e := range p.Episodes {
		if e.GatewayID() != "" {
			return time.Time{}
		}
		if e.ServerLastAnsweredAt.After(last) {
			last = e.ServerLastAnsweredAt
		}
	}
	return last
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
