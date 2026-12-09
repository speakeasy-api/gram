package mcpconnectionattempts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// AttemptHostSQL leaves out a listing row's host, which is its member's, not the attempt's provider.
const AttemptHostSQL = `if(step = 'discovery_member', '', provider_host)`

// attemptEndingColumns are the columns that decide how an attempt ended, plus its
// provider (the one on the ending row, else the earliest) and weight. They reduce an
// attempt's rows in ClickHouse as Summarize does in Go, with the same tie-breaks on equal times.
const attemptEndingColumns = `
	organization_id,
	attempt_id,
	min(attempt_started_at) AS started_at,
	toBool(countIf(is_final) > 0) AS has_final,
	toString(argMinIf((step, outcome, reason), (event_time, step, outcome, reason), is_final).1) AS final_step,
	toString(argMinIf((step, outcome, reason), (event_time, step, outcome, reason), is_final).2) AS final_outcome,
	toString(argMinIf((step, outcome, reason), (event_time, step, outcome, reason), is_final).3) AS final_reason,
	minIf(event_time, is_final) AS final_at,
	toString(argMax((step, reason), (event_time, step, reason)).1) AS last_step,
	toString(argMax((step, reason), (event_time, step, reason)).2) AS last_reason,
	max(event_time) AS last_at,
	ifNull(nullIf(if(countIf(is_final) > 0,
			argMinIf(` + AttemptHostSQL + `, (event_time, step, outcome, reason, ` + AttemptHostSQL + `), is_final),
			argMax(` + AttemptHostSQL + `, (event_time, step, reason, ` + AttemptHostSQL + `))), ''),
		argMinIf(` + AttemptHostSQL + `, (event_time, ` + AttemptHostSQL + `), ` + AttemptHostSQL + ` != '')) AS provider,
	toUInt64(max(repeats)) + 1 AS weight`

// attemptColumns reduces an attempt's rows to one AttemptSummary.
const attemptColumns = attemptEndingColumns + `,
	argMinIf(subject_urn, (event_time, subject_urn), subject_urn != '') AS subject,
	any(app_key) AS app,
	any(server_id) AS server,
	any(server_kind) AS kind,
	any(project_id) AS project,
	argMinIf(remote_session_client_id, (event_time, remote_session_client_id), remote_session_client_id != '') AS remote_client,
	toString(if(countIf(client_family NOT IN ('', 'browser')) > 0,
		argMinIf(client_family, (event_time, client_family), client_family NOT IN ('', 'browser')),
		if(countIf(client_family = 'browser') > 0, 'browser', ''))) AS client,
	toBool(countIf(step_result = 'signed_in') > 0) AS signed_in,
	arraySort(arrayFilter(x -> x != '', arrayDistinct(arrayConcat(
		groupUniqArray(server_id), groupUniqArray(member_id), groupUniqArray(auth_client_id),
		groupUniqArray(remote_session_issuer_id), groupUniqArray(user_session_issuer_id),
		groupUniqArray(remote_session_client_id))))) AS touched`

// fixCandidates keeps reduced attempts that ended connected or carry a reason.
const fixCandidates = `(has_final AND (final_outcome = '` + string(OutcomeConnected) + `' OR final_reason != '')) OR (NOT has_final AND last_reason != '')`

// ExcludedOrganizations are left out of cross-organization reads: the demo organization's attempts are made up.
func ExcludedOrganizations() []string {
	return []string{constants.DemoOrganizationID}
}

// AttemptFilter selects whole attempts. Every field is the same on all of an
// attempt's rows, so no filter can drop the row that decides how an attempt ended.
type AttemptFilter struct {
	// StartedFrom bounds attempt start, inclusive. Required.
	StartedFrom time.Time

	// StartedBefore bounds attempt start, exclusive. Required.
	StartedBefore time.Time

	// OrganizationID keeps one organization, or every one when empty.
	OrganizationID string

	// ExcludeOrganizationIDs drops these organizations.
	ExcludeOrganizationIDs []string

	// ProjectID keeps one project, or every one when nil.
	ProjectID uuid.UUID

	// ServerID keeps one server or gateway, or every one when empty.
	ServerID string

	// PeopleFailingFrom and PeopleFailingBefore, when set, keep only attempts by a
	// person with an attempt that started in this range and has a row with a reason.
	PeopleFailingFrom time.Time

	// PeopleFailingBefore is the exclusive end of PeopleFailingFrom's range.
	PeopleFailingBefore time.Time

	// PeopleProjectID, PeopleIssuerID and PeopleIssuerServerIDs, when set, narrow the people
	// to those failing in one project and on one provider's servers, the provider itself, or
	// rows stamped with it. Their other attempts are still read: they can show a part working.
	PeopleProjectID uuid.UUID

	// PeopleIssuerID is the provider the people must have failed on, or any when nil.
	PeopleIssuerID uuid.UUID

	// PeopleIssuerServerIDs are the servers and gateways attached to PeopleIssuerID now.
	PeopleIssuerServerIDs []string

	// PeopleSubject narrows the people to one subject, or leaves them all when empty.
	PeopleSubject string

	// FixCandidatesOnly keeps only attempts that ended connected or carry a reason: the
	// successes that can fix a failure and the failures that show it was not fixed yet.
	// It applies after the attempt is reduced, so it keeps every attempt End can call
	// connected, failed or blocked for any now.
	FixCandidatesOnly bool
}

func (f AttemptFilter) where() (string, []any, error) {
	if f.StartedFrom.IsZero() || f.StartedBefore.IsZero() {
		return "", nil, errors.New("attempt filter needs a start range")
	}
	if f.PeopleFailingFrom.IsZero() != f.PeopleFailingBefore.IsZero() {
		return "", nil, errors.New("attempt filter needs both ends of the people range")
	}
	conds := []string{"attempt_started_at >= fromUnixTimestamp64Nano(?)", "attempt_started_at < fromUnixTimestamp64Nano(?)"}
	args := []any{f.StartedFrom.UnixNano(), f.StartedBefore.UnixNano()}
	if f.OrganizationID != "" {
		conds, args = append(conds, "organization_id = ?"), append(args, f.OrganizationID)
	}
	if len(f.ExcludeOrganizationIDs) > 0 {
		conds, args = append(conds, "NOT has(?, organization_id)"), append(args, f.ExcludeOrganizationIDs)
	}
	if f.ProjectID != uuid.Nil {
		conds, args = append(conds, "project_id = ?"), append(args, f.ProjectID)
	}
	if f.ServerID != "" {
		conds, args = append(conds, "server_id = ?"), append(args, f.ServerID)
	}
	if !f.PeopleFailingFrom.IsZero() {
		from, before := f.PeopleFailingFrom.UnixNano(), f.PeopleFailingBefore.UnixNano()
		window, windowArgs := "attempt_started_at >= fromUnixTimestamp64Nano(?) AND attempt_started_at < fromUnixTimestamp64Nano(?)", []any{from, before}
		if f.OrganizationID != "" {
			window, windowArgs = window+" AND organization_id = ?", append(windowArgs, f.OrganizationID)
		}
		failing, failingArgs := window, slices.Clone(windowArgs)
		if f.PeopleProjectID != uuid.Nil {
			failing, failingArgs = failing+" AND project_id = ?", append(failingArgs, f.PeopleProjectID)
		}
		failingAttempts, failingAttemptArgs := failing+" AND reason != ''", slices.Clone(failingArgs)
		if f.PeopleIssuerID != uuid.Nil {
			issuer := f.PeopleIssuerID.String()
			failingAttempts += ` AND attempt_id IN (SELECT attempt_id FROM ` + EventsTable + ` WHERE ` + failing + ` AND (has(?, server_id) OR server_id = ? OR user_session_issuer_id = ?))`
			failingAttemptArgs = append(append(failingAttemptArgs, failingArgs...), nonNilStrings(f.PeopleIssuerServerIDs), issuer, issuer)
		}
		// The person and the failure may be on different rows of one attempt.
		people, peopleArgs := window, slices.Clone(windowArgs)
		if f.PeopleSubject != "" {
			people, peopleArgs = people+" AND subject_urn = ?", append(peopleArgs, f.PeopleSubject)
		}
		conds = append(conds, `(organization_id, subject_urn) IN (
		SELECT organization_id, subject_urn FROM `+EventsTable+`
		WHERE `+people+` AND subject_urn != ''
			AND attempt_id IN (SELECT attempt_id FROM `+EventsTable+` WHERE `+failingAttempts+`))`)
		args = append(append(args, peopleArgs...), failingAttemptArgs...)
		// A row without the person still belongs to the attempt, so select whole attempts.
		inner := strings.Join(conds, " AND ")
		return `attempt_id IN (SELECT attempt_id FROM ` + EventsTable + ` WHERE ` + inner + `) AND ` + strings.Join(conds[:2], " AND "), append(args, f.StartedFrom.UnixNano(), f.StartedBefore.UnixNano()), nil
	}
	return strings.Join(conds, " AND "), args, nil
}

// ReadAttempts summarizes every attempt the filter selects, calling each once per attempt.
func ReadAttempts(ctx context.Context, ch driver.Conn, filter AttemptFilter, each func(AttemptSummary)) error {
	where, args, err := filter.where()
	if err != nil {
		return err
	}
	having := ""
	if filter.FixCandidatesOnly {
		having = ` HAVING ` + fixCandidates
	}
	rows, err := ch.Query(ctx, `SELECT`+attemptColumns+` FROM `+EventsTable+` WHERE `+where+` GROUP BY organization_id, attempt_id`+having, args...)
	if err != nil {
		return fmt.Errorf("query attempts: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	for rows.Next() {
		var a AttemptSummary
		if err := rows.ScanStruct(&a); err != nil {
			return fmt.Errorf("scan attempt: %w", err)
		}
		each(a)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read attempt rows: %w", err)
	}
	return nil
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
