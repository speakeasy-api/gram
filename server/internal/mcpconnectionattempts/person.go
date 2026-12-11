package mcpconnectionattempts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// maxPersonAttempts caps the attempts one person's read returns.
const maxPersonAttempts = 50_000

// PersonFilter selects one person's connections in one project.
type PersonFilter struct {
	// OrganizationID is the organization. Required.
	OrganizationID string

	// ProjectID is the project. uuid.Nil reads the organization gateway, which belongs to no project.
	ProjectID uuid.UUID

	// Subject is the person. Required.
	Subject string

	// ServerID keeps one server, gateway, gateway member or toolset, or every one when empty.
	ServerID string

	// From is the earliest attempt start read: the retention start, or when logs were
	// last turned on if that is later. Required.
	From time.Time
}

// PersonConnection is one connection of a person: a server or gateway, the gateway
// member when there is one, and an app. It never carries the person or any session.
type PersonConnection struct {
	ServerKind string
	ServerID   string
	MemberID   string
	AppKey     string
	// ClientFamily and ClientVersion name the app of the latest attempt. A gateway
	// member's listings are one connection per app key whatever client made them.
	ClientFamily  string
	ClientVersion string

	// Reference is the latest attempt's id, which Connection Logs shows as its reference.
	Reference uuid.UUID

	// StartedAt is when the latest attempt started.
	StartedAt time.Time

	// Ending is how the latest attempt ended. For a gateway member it is the member's
	// own latest listing or request.
	Ending Ending

	// SubReason is the finer label on the row that ended it, empty for none.
	SubReason string

	// InProgress reports a latest attempt still inside its live window, or a member
	// whose company sign-in was still pending.
	InProgress bool

	// ProviderHost is the provider of the latest attempt, empty for none. Only callers
	// who may read every connection log in the project may be shown it.
	ProviderHost string

	// SignInProviderID is the sign-in provider (remote_session_issuers) on the latest
	// ending's row, empty for none. The same callers as ProviderHost may be shown it.
	SignInProviderID string

	// EarlierReason is a different reason an earlier failure gave since the connection
	// last worked, empty when there was none.
	EarlierReason string

	// LastConnectedAt is the latest time this connection worked in the read, zero for none read.
	LastConnectedAt time.Time

	// Failing are the open runs of failures, one per part or service connection that
	// is failing now; empty when nothing is. A gateway member's listings report their
	// latest ending and last success, not a run.
	Failing []PersonFailure
}

// PersonFailure is a person's open run of failures on one connection, without the person.
type PersonFailure struct {
	Part Part
	// ServiceClientID is the service connection a service sign-in run is on, empty for other parts.
	ServiceClientID string
	Reason          string
	OpeningReason   string
	Step            string
	OpenedAt        time.Time
	Start           Start
	LastFailureAt   time.Time
	Failures        uint64
	LastWorkedAt    time.Time
}

// personAttempt is one of the person's attempts, with the finer label on its ending row.
type personAttempt struct {
	attemptFacts

	EndingSubReason string `ch:"ending_sub_reason"`

	// EndingSignInProvider is the sign-in provider on the ending row, empty for none.
	EndingSignInProvider string `ch:"ending_sign_in_provider"`
}

// memberConnection is one gateway member's listings for one app, reduced in ClickHouse
// over every listing in the read so no limit can hide its latest ending or last success.
type memberConnection struct {
	ServerKind   string    `ch:"m_kind"`
	ServerID     string    `ch:"m_server"`
	MemberID     string    `ch:"m_member"`
	AppKey       string    `ch:"m_app"`
	AttemptID    uuid.UUID `ch:"m_attempt"`
	StartedAt    time.Time `ch:"m_started"`
	At           time.Time `ch:"m_at"`
	Result       string    `ch:"m_result"`
	Reason       string    `ch:"m_reason"`
	SubReason    string    `ch:"m_sub_reason"`
	ProviderHost string    `ch:"m_host"`
	// SignInProviderID is the sign-in provider on the latest listing row, empty for none.
	SignInProviderID string    `ch:"m_sign_in_provider"`
	LastOK           time.Time `ch:"m_last_ok"`
	Earlier          string    `ch:"m_earlier"`
}

type personKey struct {
	kind, server, member, app, family string
}

// keyOf is a connection's key; a gateway member's leaves out the client family.
func keyOf(kind, server, member, app, family string) personKey {
	if member != "" {
		family = ""
	}
	return personKey{kind: kind, server: server, member: member, app: app, family: family}
}

// personAttemptIDs selects the attempts with a row naming the person. Arguments:
// organization, project, from, before, subject, then the server twice when set.
func personAttemptIDs(serverID string) string {
	q := `SELECT attempt_id FROM ` + EventsTable + ` WHERE organization_id = ? AND project_id = ?
		AND attempt_started_at >= fromUnixTimestamp64Nano(?) AND attempt_started_at < fromUnixTimestamp64Nano(?) AND subject_urn = ?`
	if serverID != "" {
		q += ` AND (server_id = ? OR member_id = ?)`
	}
	return q
}

func (f PersonFilter) idArgs(before time.Time) []any {
	args := []any{f.OrganizationID, f.ProjectID, f.From.UnixNano(), before.UnixNano(), f.Subject}
	if f.ServerID != "" {
		args = append(args, f.ServerID, f.ServerID)
	}
	return args
}

// ReadPersonConnections returns the latest attempt on each of one person's connections,
// and what is failing now. Only the person's own attempts and evidence are read, and an
// attempt counts as theirs only when its ending was theirs. It returns ErrLogsOff when
// the organization has logs turned off.
func ReadPersonConnections(ctx context.Context, ch driver.Conn, logsEnabled func(context.Context, string) (bool, error), filter PersonFilter, now time.Time) ([]PersonConnection, error) {
	if filter.OrganizationID == "" || filter.Subject == "" || filter.From.IsZero() {
		return nil, errors.New("a person's connections need an organization, a subject and a start")
	}
	enabled, err := logsEnabled(ctx, filter.OrganizationID)
	if err != nil {
		return nil, fmt.Errorf("check logs enabled: %w", err)
	}
	if !enabled {
		return nil, ErrLogsOff
	}
	before := now.Add(time.Nanosecond)
	attempts, err := readPersonAttempts(ctx, ch, filter, before, now)
	if err != nil {
		return nil, err
	}
	members, err := readMemberConnections(ctx, ch, filter, before, now)
	if err != nil {
		return nil, err
	}
	connections := latestConnections(filter.Subject, attempts, members, now)

	failing, err := ReadFailingNow(ctx, ch, logsEnabled, FailingNowFilter{
		OrganizationID: filter.OrganizationID, ProjectID: filter.ProjectID, IssuerID: uuid.Nil, IssuerServerIDs: nil,
		ProviderHost: "", ServerID: filter.ServerID, TriedSince: filter.From, Subject: filter.Subject, OwnEvidence: true,
		StartedFrom: filter.From,
	}, now)
	if err != nil {
		return nil, err
	}
	for _, e := range failing {
		if e.ProjectID != filter.ProjectID {
			continue
		}
		connections = attachFailure(connections, e.Episode)
	}
	if filter.ServerID != "" {
		connections = slices.DeleteFunc(connections, func(c PersonConnection) bool {
			return c.ServerID != filter.ServerID && c.MemberID != filter.ServerID
		})
	}
	slices.SortFunc(connections, func(a, b PersonConnection) int {
		return cmp.Or(cmp.Compare(a.ServerKind, b.ServerKind), cmp.Compare(a.ServerID, b.ServerID), cmp.Compare(a.MemberID, b.MemberID),
			cmp.Compare(a.AppKey, b.AppKey), cmp.Compare(a.ClientFamily, b.ClientFamily))
	})
	return connections, nil
}

func readPersonAttempts(ctx context.Context, ch driver.Conn, filter PersonFilter, before, now time.Time) ([]personAttempt, error) {
	settings := failingReadSettings()
	settings["max_result_rows"] = maxPersonAttempts
	settings["result_overflow_mode"] = "throw"
	args := append([]any{filter.OrganizationID, filter.ProjectID, filter.From.UnixNano(), before.UnixNano(), now.UnixNano()}, filter.idArgs(before)...)
	rows, err := ch.Query(clickhouse.Context(ctx, clickhouse.WithSettings(settings)), `SELECT * EXCEPT (sign_ins) FROM (SELECT`+episodeColumns+`,
		if(countIf(is_final) > 0,
			argMinIf(toString(sub_reason), (event_time, step, outcome, reason, toString(sub_reason)), is_final),
			argMax(toString(sub_reason), (event_time, step, reason, toString(sub_reason)))) AS ending_sub_reason,
		if(countIf(is_final) > 0,
			argMinIf(remote_session_issuer_id, (event_time, step, outcome, reason, `+AttemptHostSQL+`), is_final),
			argMax(remote_session_issuer_id, (event_time, step, reason, `+AttemptHostSQL+`))) AS ending_sign_in_provider
		FROM `+EventsTable+`
		WHERE organization_id = ? AND project_id = ?
			AND attempt_started_at >= fromUnixTimestamp64Nano(?) AND attempt_started_at < fromUnixTimestamp64Nano(?)
			AND event_time <= fromUnixTimestamp64Nano(?)
			AND attempt_id IN (`+personAttemptIDs(filter.ServerID)+`)
		GROUP BY organization_id, attempt_id)`+failingReadSQL, args...)
	if err != nil {
		return nil, readFailed("query person attempts", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	var out []personAttempt
	for rows.Next() {
		var a personAttempt
		if err := rows.ScanStruct(&a); err != nil {
			return nil, fmt.Errorf("scan person attempt: %w", err)
		}
		if a.NamedFamily != "" {
			a.ClientFamily, a.ClientVersion = a.NamedFamily, a.NamedVersion
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailed("read person attempt rows", err)
	}
	return out, nil
}

// memberRowsSQL reduces the person's gateway member rows per member and app key. A row
// is the person's when it names them, or names nobody on an attempt whose only user is
// them. A row with no reason worked, except a pending company sign-in. Arguments: the
// person's rows' scope, then the sole-user scope, then subject.
// memberRowsSQL is the member reduction; with a server, both the rows and the sole-user
// attempts are narrowed to that server's attempts before anything is grouped.
func memberRowsSQL(server bool) string {
	narrow := ""
	if server {
		narrow = personServerAttempts
	}
	return `
SELECT m_kind, m_server, m_member, m_app,
	argMax(attempt_id, (event_time, attempt_id)) AS m_attempt,
	argMax(attempt_started_at, (event_time, attempt_id)) AS m_started,
	max(event_time) AS m_at,
	argMax(row_result, (event_time, attempt_id)) AS m_result,
	argMax(row_reason, (event_time, attempt_id)) AS m_reason,
	argMax(row_sub_reason, (event_time, attempt_id)) AS m_sub_reason,
	argMax(row_host, (event_time, attempt_id)) AS m_host,
	argMax(row_provider, (event_time, attempt_id)) AS m_sign_in_provider,
	max(last_ok) AS m_last_ok,
	argMaxIf(row_reason, event_time, row_reason != '' AND event_time > last_ok AND row_reason != latest_reason) AS m_earlier
FROM (
	SELECT attempt_id, attempt_started_at, event_time,
		server_kind AS m_kind, server_id AS m_server, member_id AS m_member, app_key AS m_app,
		toString(step_result) AS row_result, toString(reason) AS row_reason, toString(sub_reason) AS row_sub_reason, provider_host AS row_host, remote_session_issuer_id AS row_provider,
		max(if(reason = '' AND step_result != '` + ResultAccepted.name + `', event_time, toDateTime64(0, 9, 'UTC'))) OVER w AS last_ok,
		argMax(toString(reason), (event_time, attempt_id)) OVER w AS latest_reason
	FROM ` + EventsTable + `
	WHERE organization_id = ? AND project_id = ?
		AND attempt_started_at >= fromUnixTimestamp64Nano(?) AND attempt_started_at < fromUnixTimestamp64Nano(?)
		AND event_time <= fromUnixTimestamp64Nano(?)
		AND step = '` + StepDiscoveryMember.name + `' AND member_id != ''` + narrow + `
		AND (subject_urn = ? OR (subject_urn = '' AND attempt_id IN (
			SELECT attempt_id FROM ` + EventsTable + `
			WHERE organization_id = ? AND project_id = ?
				AND attempt_started_at >= fromUnixTimestamp64Nano(?) AND attempt_started_at < fromUnixTimestamp64Nano(?)` + narrow + `
			GROUP BY attempt_id
			HAVING uniqExactIf(subject_urn, ` + userRows + `) = 1 AND anyIf(subject_urn, ` + userRows + `) = ?)))
	WINDOW w AS (PARTITION BY server_kind, server_id, member_id, app_key)
)
GROUP BY m_kind, m_server, m_member, m_app`
}

// personServerAttempts keeps the attempts on one server, gateway or member. Arguments:
// organization, project, from, before, the server twice.
var personServerAttempts = `
		AND attempt_id IN (SELECT attempt_id FROM ` + EventsTable + ` WHERE organization_id = ? AND project_id = ?
			AND attempt_started_at >= fromUnixTimestamp64Nano(?) AND attempt_started_at < fromUnixTimestamp64Nano(?)
			AND (server_id = ? OR member_id = ?))`

func readMemberConnections(ctx context.Context, ch driver.Conn, filter PersonFilter, before, now time.Time) ([]memberConnection, error) {
	from, until := filter.From.UnixNano(), before.UnixNano()
	server := filter.ServerID != ""
	narrow := func() []any {
		if !server {
			return nil
		}
		return []any{filter.OrganizationID, filter.ProjectID, from, until, filter.ServerID, filter.ServerID}
	}
	args := append([]any{filter.OrganizationID, filter.ProjectID, from, until, now.UnixNano()}, narrow()...)
	args = append(args, filter.Subject, filter.OrganizationID, filter.ProjectID, from, until)
	args = append(append(args, narrow()...), filter.Subject)
	rows, err := ch.Query(failingReadContext(ctx), memberRowsSQL(server)+failingReadSQL, args...)
	if err != nil {
		return nil, readFailed("query person member rows", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	var out []memberConnection
	for rows.Next() {
		var m memberConnection
		if err := rows.ScanStruct(&m); err != nil {
			return nil, fmt.Errorf("scan person member row: %w", err)
		}
		// The epoch is the window's "never".
		if m.LastOK.Unix() <= 0 {
			m.LastOK = time.Time{}
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailed("read person member rows", err)
	}
	return out, nil
}

// personEnding is one ending on one connection, from an attempt or a member's listings.
type personEnding struct {
	reference      uuid.UUID
	startedAt      time.Time
	ending         Ending
	subReason      string
	inProgress     bool
	providerHost   string
	signInProvider string
	family         string
	version        string
	earlierReason  string
	lastOK         time.Time
}

func latestConnections(subject string, attempts []personAttempt, members []memberConnection, now time.Time) []PersonConnection {
	byKey := map[personKey][]personEnding{}
	families := map[uuid.UUID][2]string{}
	for _, a := range attempts {
		families[a.AttemptID] = [2]string{a.ClientFamily, a.ClientVersion}
		// An attempt is this person's when its ending was theirs.
		if a.credited(a.EndingSubject) != subject {
			continue
		}
		e := a.End(now)
		member := a.MemberID
		if PartOf(e.Step, e.Reason) == PartAppSignIn {
			member = ""
		}
		key := keyOf(a.ServerKind, a.ServerID, member, a.AppKey, a.ClientFamily)
		byKey[key] = append(byKey[key], personEnding{
			reference: a.AttemptID, startedAt: a.StartedAt, ending: e, subReason: a.EndingSubReason,
			inProgress:   e.Outcome == OutcomeAbandoned && now.Before(a.StartedAt.Add(AttemptLiveWindow)),
			providerHost: a.ProviderHost, signInProvider: a.EndingSignInProvider, family: a.ClientFamily, version: a.ClientVersion, earlierReason: "", lastOK: time.Time{},
		})
	}
	for _, m := range members {
		key := keyOf(m.ServerKind, m.ServerID, m.MemberID, m.AppKey, "")
		e := Ending{Step: StepDiscoveryMember.name, Outcome: OutcomeConnected, Reason: "", At: m.At}
		pending := false
		switch {
		case m.Reason != "":
			e.Outcome, e.Reason = OutcomeFailed, m.Reason
			if meaning, known := MeaningOf(m.Reason); known && (meaning.Outcome == OutcomeBlocked || meaning.Outcome == OutcomeDeclined) {
				e.Outcome = meaning.Outcome
			}
		case m.Result == ResultAccepted.name:
			e.Outcome, pending = OutcomeAbandoned, true
		}
		family := families[m.AttemptID]
		byKey[key] = append(byKey[key], personEnding{
			reference: m.AttemptID, startedAt: m.StartedAt, ending: e, subReason: m.SubReason, inProgress: pending,
			providerHost: m.ProviderHost, signInProvider: m.SignInProviderID, family: family[0], version: family[1], earlierReason: m.Earlier, lastOK: m.LastOK,
		})
	}

	out := make([]PersonConnection, 0, len(byKey))
	for key, endings := range byKey {
		slices.SortFunc(endings, func(a, b personEnding) int {
			return cmp.Or(b.ending.At.Compare(a.ending.At), cmp.Compare(b.reference.String(), a.reference.String()))
		})
		latest := endings[0]
		c := PersonConnection{
			ServerKind: key.kind, ServerID: key.server, MemberID: key.member, AppKey: key.app, ClientFamily: latest.family,
			ClientVersion: latest.version, Reference: latest.reference, StartedAt: latest.startedAt, Ending: latest.ending,
			SubReason: latest.subReason, InProgress: latest.inProgress, ProviderHost: latest.providerHost, SignInProviderID: latest.signInProvider,
			EarlierReason: latest.earlierReason, LastConnectedAt: time.Time{}, Failing: nil,
		}
		for i, e := range endings {
			c.LastConnectedAt = later(c.LastConnectedAt, e.lastOK)
			if e.ending.Outcome == OutcomeConnected {
				c.LastConnectedAt = later(c.LastConnectedAt, e.ending.At)
				continue
			}
			if c.LastConnectedAt.IsZero() && i > 0 && c.EarlierReason == "" && e.ending.Reason != "" && e.ending.Reason != latest.ending.Reason {
				c.EarlierReason = e.ending.Reason
			}
		}
		out = append(out, c)
	}
	return out
}

// attachFailure adds an open run of failures to its connection, or adds the connection when no attempt was read for it.
func attachFailure(connections []PersonConnection, e Episode) []PersonConnection {
	failure := PersonFailure{
		Part: e.Part, ServiceClientID: e.ServiceClientID, Reason: e.Reason, OpeningReason: e.OpeningReason, Step: e.Step,
		OpenedAt: e.OpenedAt, Start: e.Start, LastFailureAt: e.LastFailureAt, Failures: e.Failures, LastWorkedAt: e.LastWorkedAt,
	}
	match := -1
	for i, c := range connections {
		if c.ServerKind != e.ServerKind || c.ServerID != e.ServerID || c.MemberID != e.MemberID || c.AppKey != e.AppKey {
			continue
		}
		if match < 0 || c.ClientFamily == e.ClientFamily {
			match = i
		}
	}
	if match >= 0 {
		connections[match].Failing = append(connections[match].Failing, failure)
		return connections
	}
	return append(connections, PersonConnection{
		ServerKind: e.ServerKind, ServerID: e.ServerID, MemberID: e.MemberID, AppKey: e.AppKey, ClientFamily: e.ClientFamily,
		ClientVersion: e.ClientVersion, Reference: uuid.Nil, StartedAt: time.Time{},
		Ending:    Ending{Step: e.Step, Outcome: OutcomeFailed, Reason: e.Reason, At: e.LastFailureAt},
		SubReason: "", InProgress: false, ProviderHost: e.ProviderHost, SignInProviderID: "", EarlierReason: "", LastConnectedAt: time.Time{},
		Failing: []PersonFailure{failure},
	})
}
