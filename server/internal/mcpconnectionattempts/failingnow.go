package mcpconnectionattempts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const (
	// EpisodeLookback is how far back failures are read, so an episode opens no earlier.
	EpisodeLookback = 7 * 24 * time.Hour

	// failingReadMemoryBytes caps each ClickHouse read, so a very large organization
	// fails its own read instead of holding the caller.
	failingReadMemoryBytes = 2 << 30

	// maxEpisodeAttempts caps the attempts one episode read returns: 2,000 people failing
	// at once, each with 100 attempts in the lookback.
	maxEpisodeAttempts = 200_000
)

func failingReadContext(ctx context.Context) context.Context {
	return clickhouse.Context(ctx, clickhouse.WithSettings(failingReadSettings()))
}

func failingReadSettings() clickhouse.Settings {
	return clickhouse.Settings{"max_memory_usage": failingReadMemoryBytes}
}

// failingReadSQL caps each read at the 30 second budget of the requests that wait on it. It is
// in the query because the driver replaces a context's max_execution_time with its deadline plus five seconds.
const failingReadSQL = " SETTINGS max_execution_time = 30"

// episodeReadSettings also caps the rows an episode read across MCP sign-ins returns. An MCP
// sign-in's read is not capped: its people's attempts in other projects would count toward it.
func episodeReadSettings(filter FailingNowFilter) clickhouse.Settings {
	settings := failingReadSettings()
	if filter.IssuerID == uuid.Nil {
		settings["max_result_rows"] = maxEpisodeAttempts
		settings["result_overflow_mode"] = "throw"
	}
	return settings
}

// ErrLogsOff means the organization has logs turned off, so its connections are not shown.
var ErrLogsOff = errors.New("logs are off for this organization")

// ErrReadTooLarge means a read hit its time, memory or row cap.
var ErrReadTooLarge = errors.New("the read is over its limits")

// readLimitCodes are the ClickHouse errors of a read over its caps.
var readLimitCodes = []int32{158, 159, 241, 307, 396}

// readFailed wraps a ClickHouse error, marking a read over its caps.
func readFailed(what string, err error) error {
	if exception, ok := errors.AsType[*clickhouse.Exception](err); ok && slices.Contains(readLimitCodes, exception.Code) {
		return fmt.Errorf("%s: %w: %w", what, ErrReadTooLarge, err)
	}
	return fmt.Errorf("%s: %w", what, err)
}

// FailingNowFilter selects whose failures to read.
type FailingNowFilter struct {
	// OrganizationID is the organization. Required.
	OrganizationID string

	// ProjectID keeps one project's failures, or every one when nil. A project leaves out organization gateways.
	ProjectID uuid.UUID

	// IssuerID keeps one MCP sign-in's (inbound session issuer's) failures, as Connection Logs attributes them, or every one when nil.
	IssuerID uuid.UUID

	// IssuerServerIDs are the servers and gateways attached to IssuerID now.
	IssuerServerIDs []string

	// ProviderHost keeps one provider, by its normalized host, or every one when empty.
	ProviderHost string

	// ServerID keeps one server, gateway, gateway member or toolset, or every one when empty.
	ServerID string

	// TriedSince keeps the connections whose latest failure became known since then, or
	// every one in EpisodeLookback when zero.
	TriedSince time.Time

	// Subject keeps one person's failures, or everyone's when empty.
	Subject string

	// OwnEvidence ends a failure only on the person's own evidence: their sign-ins and their
	// requests being answered. Another caller being answered does not end a server failure,
	// so a reader for one person learns nothing about anyone else. It needs Subject.
	OwnEvidence bool

	// StartedFrom, when set, is the earliest attempt start read at all, so nothing older
	// opens or extends a failure: when logs were last turned on, or a retention start.
	StartedFrom time.Time

	// WithoutExpiredSignIns leaves out what follows only from a person's saved sign-in to a service
	// reaching the end of its life, until they next try to sign in to it. A person's own view keeps it.
	WithoutExpiredSignIns bool
}

// FailingPerson is a person who cannot use a server, gateway member or toolset right now.
type FailingPerson struct {
	Episode

	// ServerLastAnsweredAt is when the server, member or toolset last answered anyone,
	// zero for never. Later than LastFailureAt, it serves others while this person fails.
	ServerLastAnsweredAt time.Time

	// LastAnsweredForPersonAt is the latest time, no later than OpenedAt and not before the read's
	// StartedFrom, the server or member answered this person on any of their connections there.
	// Read only for a run with no usable account connection; zero for none.
	LastAnsweredForPersonAt time.Time
}

// ReadFailingNow returns the people failing at now: the part their latest failure on a
// connection broke has not worked since, and the grace of its reason has passed since
// the run opened. Rows naming no person are never counted. Served requests keep only
// their latest times, so ones later than now are read too: the read is exact only for
// now. Served writes are throttled per connection, about five minutes, so a person can
// still be listed for a while after they recovered. Failures from before served
// requests were recorded (before that deploy, or while the organization's logs were
// off) cannot be ended by them, so the caller must pass a TriedSince no earlier than
// that. The ServerID and ProviderHost filters apply after the read.
func ReadFailingNow(ctx context.Context, ch driver.Conn, logsEnabled func(context.Context, string) (bool, error), filter FailingNowFilter, now time.Time) ([]FailingPerson, error) {
	if filter.OrganizationID == "" {
		return nil, errors.New("failing now needs an organization")
	}
	enabled, err := logsEnabled(ctx, filter.OrganizationID)
	if err != nil {
		return nil, fmt.Errorf("check logs enabled: %w", err)
	}
	if !enabled {
		return nil, ErrLogsOff
	}

	if filter.OwnEvidence && filter.Subject == "" {
		return nil, errors.New("own evidence needs one person")
	}
	from := later(now.Add(-EpisodeLookback), filter.StartedFrom)
	since := later(from, filter.TriedSince)
	attempts, err := readEpisodeAttempts(ctx, ch, filter, from, since, now)
	if err != nil {
		return nil, err
	}
	// The read keeps the failing people's other attempts as evidence; only their failures here count.
	if filter.Subject != "" {
		// A person's read credits each attempt to whoever received its ending, as their
		// connections do, and to nobody when no one did.
		for i := range attempts {
			attempts[i].SubjectURN = attempts[i].credited(attempts[i].EndingSubject)
		}
	}
	failures := triedSince(slices.DeleteFunc(failuresOf(attempts, now), func(f failure) bool { return !filter.keeps(f.a) }), since)
	if len(failures) == 0 {
		return nil, nil
	}
	served, answers, err := readServed(ctx, ch, filter.OrganizationID, filter.ProjectID, failures, servedBatch, !filter.OwnEvidence)
	if err != nil {
		return nil, err
	}
	if filter.OwnEvidence {
		// The person's own answered requests are the only answers that count.
		answers = served
	}
	backing, err := readBackingServed(ctx, ch, filter.OrganizationID, filter.ProjectID, failures, servedBatch)
	if err != nil {
		return nil, err
	}
	ev := indexEvidence(attempts, served, answers, backing, now)
	var expired *expiredSignIns
	if filter.WithoutExpiredSignIns {
		// Read across projects: a scheduled renewal and a new sign-in can be recorded under another.
		if expired, err = readExpiredSignIns(ctx, ch, filter.OrganizationID, failures, attempts, ev, from, now); err != nil {
			return nil, err
		}
		failures = slices.DeleteFunc(failures, expired.excludes)
	}

	var out []FailingPerson
	for _, e := range openEpisodes(failures, ev, expired, since, from) {
		switch {
		case now.Sub(e.OpenedAt) < GraceOf(e.Reason),
			filter.ServerID != "" && e.ServerID != filter.ServerID && e.MemberID != filter.ServerID,
			filter.ProviderHost != "" && e.ProviderHost != filter.ProviderHost:
			continue
		}
		p := FailingPerson{Episode: e, ServerLastAnsweredAt: ev.answered(e.ServerKind, e.ServerID, e.MemberID), LastAnsweredForPersonAt: time.Time{}}
		if NoAccountConnection(e.Step, e.Reason) {
			p.LastAnsweredForPersonAt = ev.answeredBefore(e, filter.StartedFrom)
			// A refresh at a gateway names only its service connection: the member it was answered over is the one that broke.
			if e.ServerKind == serverKindMeta && e.MemberID == "" && e.ServiceClientID != "" {
				p.MemberID = ev.memberOver(e)
			}
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b FailingPerson) int {
		return cmp.Or(a.OpenedAt.Compare(b.OpenedAt), cmp.Compare(a.SubjectURN, b.SubjectURN), cmp.Compare(a.ServerID, b.ServerID), cmp.Compare(a.MemberID, b.MemberID), cmp.Compare(a.AppKey, b.AppKey), cmp.Compare(a.Part, b.Part), cmp.Compare(a.ClientFamily, b.ClientFamily), cmp.Compare(a.Reason, b.Reason))
	})
	return out, nil
}

// keeps reports whether a failed attempt is in the filter's project and, as Connection
// Logs attributes it, the filter's provider: on its servers or the provider itself, or
// stamped with it, and never stamped only with another provider.
func (filter FailingNowFilter) keeps(a attemptFacts) bool {
	if filter.ProjectID != uuid.Nil && a.ProjectID != filter.ProjectID {
		return false
	}
	if filter.Subject != "" && a.SubjectURN != filter.Subject {
		return false
	}
	if filter.IssuerID == uuid.Nil {
		return true
	}
	issuer := filter.IssuerID.String()
	stamped := slices.Contains(a.Issuers, issuer)
	if len(a.Issuers) > 0 && !stamped {
		return false
	}
	return stamped || a.ServerID == issuer || slices.Contains(filter.IssuerServerIDs, a.ServerID)
}

// triedSince keeps the failures of the connections whose latest failure became known
// since since. The caller decides how recently someone must have tried.
func triedSince(failures []failure, since time.Time) []failure {
	known := map[string]time.Time{}
	for _, f := range failures {
		known[f.connectionKey()] = later(known[f.connectionKey()], f.knownAt)
	}
	return slices.DeleteFunc(failures, func(f failure) bool { return known[f.connectionKey()].Before(since) })
}

// lastServed is one connection's latest served times in lastServedTable, with max()
// taken over its unmerged rows. AnsweredAt is zero when the server never answered.
type lastServed struct {
	ServerKind            string    `ch:"server_kind"`
	ServerID              string    `ch:"server_id"`
	MemberID              string    `ch:"member_id"`
	SubjectURN            string    `ch:"subject_urn"`
	AppKey                string    `ch:"app_key"`
	ClientFamily          string    `ch:"client_family"`
	RemoteSessionClientID string    `ch:"remote_session_client_id"`
	ServedAt              time.Time `ch:"served_at"`
	AnsweredAt            time.Time `ch:"answered_at"`
}

// servedQuery reads the failing people's own connections on the failing servers and
// gateways. Arguments: organization, every project, project, server kinds, server ids, subjects.
const servedQuery = `
SELECT
	server_kind, server_id, member_id, subject_urn, app_key, client_family, remote_session_client_id,
	max(last_served_at) AS served_at, max(last_answered_at) AS answered_at
FROM ` + lastServedTable + `
WHERE organization_id = ? AND (? OR project_id = ?) AND server_kind IN ? AND server_id IN ? AND subject_urn IN ?
GROUP BY server_kind, server_id, member_id, subject_urn, app_key, client_family, remote_session_client_id` + failingReadSQL

// answersQuery reads anyone's latest answer per member on the failing servers and
// gateways: a server failure ends on anyone's answer. Arguments: organization, every
// project, project, server kinds, server ids.
const answersQuery = `
SELECT
	server_kind, server_id, member_id, '' AS subject_urn, '' AS app_key, '' AS client_family, '' AS remote_session_client_id,
	max(last_served_at) AS served_at, max(last_answered_at) AS answered_at
FROM ` + lastServedTable + `
WHERE organization_id = ? AND (? OR project_id = ?) AND server_kind IN ? AND server_id IN ?
GROUP BY server_kind, server_id, member_id` + failingReadSQL

// servedBatch bounds the server and person pairs, and the servers, in one served query.
const servedBatch = 1000

type servedPair struct{ kind, server, subject string }

// readServed reads the failing people's served connections, and anyone's latest answers,
// on the servers the failures reached, in batches of the pairs and servers observed, so
// the queries grow with the failures. A nil project reads every project.
func readServed(ctx context.Context, ch driver.Conn, organizationID string, projectID uuid.UUID, failures []failure, batch int, readAnswers bool) (served, answers []lastServed, err error) {
	pairSet, serverSet := map[servedPair]bool{}, map[servedPair]bool{}
	for _, f := range failures {
		if f.a.ServerID == "" {
			continue
		}
		pairSet[servedPair{f.a.ServerKind, f.a.ServerID, f.a.SubjectURN}] = true
		serverSet[servedPair{f.a.ServerKind, f.a.ServerID, ""}] = true
	}
	cmpPair := func(a, b servedPair) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.server, b.server), cmp.Compare(a.subject, b.subject))
	}
	every := projectID == uuid.Nil
	columns := func(pairs []servedPair) (kinds, ids, subjects []string) {
		for _, p := range pairs {
			kinds, ids, subjects = appendOnce(kinds, p.kind), appendOnce(ids, p.server), appendOnce(subjects, p.subject)
		}
		return kinds, ids, subjects
	}
	for pairs := range slices.Chunk(slices.SortedFunc(maps.Keys(pairSet), cmpPair), batch) {
		kinds, ids, subjects := columns(pairs)
		rows, err := queryServed(ctx, ch, servedQuery, organizationID, every, projectID, kinds, ids, subjects)
		if err != nil {
			return nil, nil, err
		}
		served = append(served, rows...)
	}
	if !readAnswers {
		return served, nil, nil
	}
	for servers := range slices.Chunk(slices.SortedFunc(maps.Keys(serverSet), cmpPair), batch) {
		kinds, ids, _ := columns(servers)
		rows, err := queryServed(ctx, ch, answersQuery, organizationID, every, projectID, kinds, ids)
		if err != nil {
			return nil, nil, err
		}
		answers = append(answers, rows...)
	}
	return served, answers, nil
}

// backingServedQuery reads the failing people's connections that used their own service sign-in on
// MCP servers, reached directly or as a gateway member. Arguments: organization, every project,
// project, subjects, server ids, member ids.
const backingServedQuery = `
SELECT
	server_kind, server_id, member_id, subject_urn, app_key, client_family, remote_session_client_id,
	max(last_served_at) AS served_at, max(last_answered_at) AS answered_at
FROM ` + lastServedTable + `
WHERE organization_id = ? AND (? OR project_id = ?) AND subject_urn IN ? AND remote_session_client_id != ''
	AND ((server_kind = '` + serverKindMCP + `' AND server_id IN ?) OR (server_kind = '` + serverKindMeta + `' AND member_id IN ?))
GROUP BY server_kind, server_id, member_id, subject_urn, app_key, client_family, remote_session_client_id` + failingReadSQL

// readBackingServed reads, for failures with no usable account connection on an MCP server, the
// failing people's own-sign-in connections to that server by any route, in batches of the pairs.
func readBackingServed(ctx context.Context, ch driver.Conn, organizationID string, projectID uuid.UUID, failures []failure, batch int) ([]lastServed, error) {
	pairSet := map[servedPair]bool{}
	for _, f := range failures {
		if !NoAccountConnection(f.end.Step, f.end.Reason) {
			continue
		}
		if id := backingServerID(f.a.ServerKind, f.a.ServerID, f.a.MemberID); id != "" {
			pairSet[servedPair{kind: "", server: id, subject: f.a.SubjectURN}] = true
		}
	}
	var out []lastServed
	for pairs := range slices.Chunk(slices.SortedFunc(maps.Keys(pairSet), func(a, b servedPair) int {
		return cmp.Or(cmp.Compare(a.server, b.server), cmp.Compare(a.subject, b.subject))
	}), batch) {
		var ids, subjects []string
		for _, p := range pairs {
			ids, subjects = appendOnce(ids, p.server), appendOnce(subjects, p.subject)
		}
		rows, err := queryServed(ctx, ch, backingServedQuery, organizationID, projectID == uuid.Nil, projectID, subjects, ids, ids)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

func appendOnce(values []string, v string) []string {
	if slices.Contains(values, v) {
		return values
	}
	return append(values, v)
}

func queryServed(ctx context.Context, ch driver.Conn, query string, args ...any) ([]lastServed, error) {
	rows, err := ch.Query(failingReadContext(ctx), query, args...)
	if err != nil {
		return nil, readFailed("query served connections", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	var out []lastServed
	for rows.Next() {
		var s lastServed
		if err := rows.ScanStruct(&s); err != nil {
			return nil, fmt.Errorf("scan served connection: %w", err)
		}
		// The epoch is the column's "never".
		if s.AnsweredAt.Unix() <= 0 {
			s.AnsweredAt = time.Time{}
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailed("read served connection rows", err)
	}
	return out, nil
}

// servedByFamilyBatch bounds the server ids in one served-by-family query, keeping its text small.
const servedByFamilyBatch = 1000

// ServedByFamily is when one client family was last served and last answered on one server, gateway member or toolset.
type ServedByFamily struct {
	// ServerKind is the kind of server.
	ServerKind string `ch:"server_kind"`

	// ServerID is the server, gateway or toolset.
	ServerID string `ch:"server_id"`

	// MemberID is the gateway member, empty for none.
	MemberID string `ch:"member_id"`

	// ClientFamily is the client family served.
	ClientFamily string `ch:"client_family"`

	// LastServedAt is when a request was last served, whoever answered it.
	LastServedAt time.Time `ch:"served_at"`

	// LastAnsweredAt is when the server itself last answered, zero for never.
	LastAnsweredAt time.Time `ch:"answered_at"`
}

// OnGatewayMember reports whether the row is a gateway member's.
func (s ServedByFamily) OnGatewayMember() bool {
	return s.ServerKind == serverKindMeta && s.MemberID != ""
}

// servedByFamilyQuery takes organization, every project, project, server kinds and server ids.
const servedByFamilyQuery = `
SELECT server_kind, server_id, member_id, client_family,
	max(last_served_at) AS served_at, max(last_answered_at) AS answered_at
FROM ` + lastServedTable + `
WHERE organization_id = ? AND (? OR project_id = ?) AND server_kind IN ? AND server_id IN ?
GROUP BY server_kind, server_id, member_id, client_family` + failingReadSQL

// ReadServedByFamily reads when each client family was last served and answered on the failing people's servers, in one project unless nil.
func ReadServedByFamily(ctx context.Context, ch driver.Conn, organizationID string, projectID uuid.UUID, failing []FailingPerson) ([]ServedByFamily, error) {
	kindSet, idSet := map[string]bool{}, map[string]bool{}
	for _, f := range failing {
		if !f.OnMCPServer() {
			continue
		}
		kindSet[f.ServerKind] = true
		idSet[f.ServerID] = true
	}
	kinds, ids := slices.Sorted(maps.Keys(kindSet)), slices.Sorted(maps.Keys(idSet))

	var out []ServedByFamily
	for batch := range slices.Chunk(ids, servedByFamilyBatch) {
		rows, err := queryServedByFamily(ctx, ch, organizationID, projectID, kinds, batch)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

func queryServedByFamily(ctx context.Context, ch driver.Conn, organizationID string, projectID uuid.UUID, kinds, ids []string) ([]ServedByFamily, error) {
	rows, err := ch.Query(failingReadContext(ctx), servedByFamilyQuery, organizationID, projectID == uuid.Nil, projectID, kinds, ids)
	if err != nil {
		return nil, readFailed("query served by family", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	var out []ServedByFamily
	for rows.Next() {
		var s ServedByFamily
		if err := rows.ScanStruct(&s); err != nil {
			return nil, fmt.Errorf("scan served by family: %w", err)
		}
		// The epoch is the column's "never".
		if s.LastAnsweredAt.Unix() <= 0 {
			s.LastAnsweredAt = time.Time{}
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailed("read served by family rows", err)
	}
	return out, nil
}
