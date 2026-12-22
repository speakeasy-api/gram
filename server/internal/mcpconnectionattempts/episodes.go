package mcpconnectionattempts

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// Episode is a person's open run of failures of one part of a connection (a server,
// gateway member and app): every such failure since that part last worked. Repeats and
// retries stay in the same run. Two parts broken at once are two episodes.
type Episode struct {
	// SubjectURN is the person.
	SubjectURN string

	// ProjectID is the project of the server, uuid.Nil for an organization gateway.
	ProjectID uuid.UUID

	// ServerKind is the kind of server, or provider_session or identity_provider for none.
	ServerKind string

	// ServerID is the server, gateway or toolset, empty when the attempts reached none.
	ServerID string

	// MemberID is the gateway member, empty for none.
	MemberID string

	// AppKey is the app.
	AppKey string

	// ClientFamily is the client of the latest failure.
	ClientFamily string

	// ClientVersion is the version on the row that named ClientFamily, empty when not recorded.
	ClientVersion string

	// Apps are the distinct apps of the run's failures, latest first, at most MaxEpisodeApps.
	Apps []EpisodeApp

	// AppsTotal counts the distinct apps of the run's failures, without the MaxEpisodeApps cap.
	AppsTotal int

	// ProviderHost is the provider of the latest failure.
	ProviderHost string

	// Part is the part of the connection that is broken.
	Part Part

	// OpeningReason is the reason of the first failure.
	OpeningReason string

	// Reason is the reason of the latest failure.
	Reason string

	// Step is the step of the latest failure.
	Step string

	// OpenedAt is when the first failure ended.
	OpenedAt time.Time

	// Start says whether OpenedAt is when the run began or only the earliest failure read.
	Start Start

	// ReasonSince is when the unbroken run of failures with the latest reason began, no earlier than OpenedAt.
	ReasonSince time.Time

	// LastFailureAt is when the latest failure ended.
	LastFailureAt time.Time

	// Failures counts failed attempts, limiter repeats included.
	Failures uint64

	// LastWorkedAt is when the broken part last worked before the run, zero when it was
	// not seen working in the time read.
	LastWorkedAt time.Time

	// Issuers are the MCP sign-ins recorded on the run's failures, sorted.
	Issuers []string

	// Unrecorded reports a failure in the run that records no MCP sign-in.
	Unrecorded bool

	// ServiceClientID is the service connection a service sign-in run failed on, empty for other parts.
	ServiceClientID string

	// ProviderRefusedAt is the run's earliest failure where the service refused to renew the
	// person's sign-in, zero when none did.
	ProviderRefusedAt time.Time

	// ProviderRefusalReason is the reason of the failure ProviderRefusedAt is from, empty when none.
	ProviderRefusalReason string

	// SignInTriedAt is the person's first sign-in to the refused service after ProviderRefusedAt,
	// worked or failed, zero when none. What fails from then on is not the refusal's.
	SignInTriedAt time.Time
}

// Start says what an episode's OpenedAt is.
type Start string

const (
	// StartFirstFailure is the run's first failure: the part was seen working after the start of what was read, then failed.
	StartFirstFailure Start = "first_failure"

	// StartEarliestSeen is the earliest failure read: nothing read shows the part working before it, so the run may have begun earlier.
	StartEarliestSeen Start = "earliest_seen"
)

// Weaker is the start of two runs read as one: when either start is not known, neither is.
func (s Start) Weaker(o Start) Start {
	if o == StartEarliestSeen {
		return o
	}
	return s
}

// MaxEpisodeApps bounds the apps an episode keeps.
const MaxEpisodeApps = 5

// EpisodeApp is one app a run's failures came from.
type EpisodeApp struct {
	// Key is the app key.
	Key string

	// Family is the client family, empty when not named.
	Family string

	// Version is the client version, empty when not recorded.
	Version string
}

// BackingServerID is the mcp_servers id reached (server or gateway member), else empty.
func (e Episode) BackingServerID() string {
	return backingServerID(e.ServerKind, e.ServerID, e.MemberID)
}

// memberOver is the one gateway member e's person was answered on over e's service connection,
// empty when there is none or more than one.
func (ev evidence) memberOver(e Episode) string {
	member := ""
	for _, s := range ev.served[serverRef{kind: e.ServerKind, id: e.ServerID}] {
		if s.SubjectURN != e.SubjectURN || s.MemberID == "" || s.RemoteSessionClientID != e.ServiceClientID {
			continue
		}
		if member != "" && member != s.MemberID {
			return ""
		}
		member = s.MemberID
	}
	return member
}

// backingServerID is the mcp_servers id a server kind, id and gateway member reach, else empty.
func backingServerID(kind, server, member string) string {
	var raw string
	switch kind {
	case serverKindMCP:
		raw = server
	case serverKindMeta:
		raw = member
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return ""
	}
	return id.String()
}

// GatewayID is the gateway the episode's attempts reached, empty when they reached none.
func (e Episode) GatewayID() string {
	if e.ServerKind != serverKindMeta {
		return ""
	}
	id, err := uuid.Parse(e.ServerID)
	if err != nil {
		return ""
	}
	return id.String()
}

// NoAccountConnection reports a failure that found no usable account connection for the person:
// none ready for a request, or the provider refusing to refresh one or asking them to sign in again. Consent records the former
// for an agent's connection, which is not the person's.
func NoAccountConnection(step, reason string) bool {
	switch {
	case reason == CodeInvalidRemoteSession.name:
		return step != StepInboundConsent.name
	case step == StepProviderRefresh.name:
		return reason == CodeInvalidGrant.name || reason == CodeUpstreamReconnectRequired.name
	}
	return false
}

// OnMCPServer reports whether the episode's server is an MCP server, gateway or toolset, by its kind and id only.
func (e Episode) OnMCPServer() bool {
	switch e.ServerKind {
	case serverKindMCP, serverKindMeta, serverKindToolset:
		return e.ServerID != ""
	}
	return false
}

// attemptFacts is one attempt reduced for episodes.
type attemptFacts struct {
	AttemptSummary

	// MemberID and EndingClientID are the gateway member and service connection on the
	// row End decides the attempt by: its earliest final row, else its latest row.
	MemberID       string `ch:"member"`
	EndingClientID string `ch:"ending_client"`

	// ClientVersion is the version on the row that named the client, empty when it had none.
	ClientVersion string `ch:"version"`

	// NamedFamily and NamedVersion are the earliest row naming a client's family and version, empty when none does.
	NamedFamily  string `ch:"named_family"`
	NamedVersion string `ch:"named_version"`

	// EndingSubject is the subject on the row End decides the attempt by.
	EndingSubject string `ch:"ending_subject"`

	// EndingSubReason is the finer label on the row End decides the attempt by.
	EndingSubReason string `ch:"ending_sub_reason"`

	// Users counts the attempt's distinct user subjects.
	Users uint64 `ch:"users"`

	// FirstUser is the earliest user subject on the attempt, empty when none.
	FirstUser string `ch:"first_user"`

	// SignInMembers, SignInClients, SignInSubjects and SignInTimes are the member, service
	// connection, subject and time of each row where a sign-in to a service worked.
	SignInMembers  []string    `ch:"sign_in_members"`
	SignInClients  []string    `ch:"sign_in_clients"`
	SignInSubjects []string    `ch:"sign_in_subjects"`
	SignInTimes    []time.Time `ch:"sign_in_times"`

	// Issuers are the MCP sign-ins (user_session_issuers) recorded on the attempt's rows.
	Issuers []string `ch:"issuers"`
}

// serviceSignInRows selects the rows where a person's sign-in to a service worked: they
// signed in, the service renewed it, or their company issued one.
var serviceSignInRows = `(
	(step IN ('` + StepProviderSignIn.name + `', '` + StepProviderToken.name + `') AND step_result = '` + ResultSignedIn.name + `')
	OR (step = '` + StepProviderRefresh.name + `' AND step_result IN ('` + ResultRefreshed.name + `', '` + ResultAdoptedConcurrentWinner.name + `'))
	OR (step = '` + StepUpstreamEMA.name + `' AND step_result = '` + ResultAssertionIssued.name + `'))`

// namedClientRows are the rows whose family NamedClient accepts.
var namedClientRows = `client_family NOT IN ('', '` + FamilyOther + `', '` + FamilyScript + `', '` + FamilyBrowser + `')`

// userRows are the rows whose subject is a user.
var userRows = `startsWith(subject_urn, '` + string(urn.SessionSubjectKindUser) + `:')`

// episodeColumns adds what episodes need to an attempt's summary.
var episodeColumns = attemptColumns + `,
	if(countIf(is_final) > 0,
		argMinIf(member_id, (event_time, step, outcome, reason, member_id), is_final),
		argMax(member_id, (event_time, step, reason, member_id))) AS member,
	if(countIf(is_final) > 0,
		argMinIf(remote_session_client_id, (event_time, step, outcome, reason, remote_session_client_id), is_final),
		argMax(remote_session_client_id, (event_time, step, reason, remote_session_client_id))) AS ending_client,
	if(countIf(is_final) > 0,
		argMinIf(toString(sub_reason), (event_time, step, outcome, reason, toString(sub_reason)), is_final),
		argMax(toString(sub_reason), (event_time, step, reason, toString(sub_reason)))) AS ending_sub_reason,
` + creditColumns + `,
	argMinIf(client_family, (event_time, client_family, client_version), ` + namedClientRows + `) AS named_family,
	argMinIf(client_version, (event_time, client_family, client_version), ` + namedClientRows + `) AS named_version,
	if(countIf(client_family NOT IN ('', 'browser')) > 0,
		argMinIf(client_version, (event_time, client_family, client_version), client_family NOT IN ('', 'browser')),
		argMinIf(client_version, (event_time, client_version), client_family = 'browser')) AS version,
	groupArrayIf((member_id, remote_session_client_id, event_time, subject_urn), ` + serviceSignInRows + `) AS sign_ins,
	arrayMap(x -> toString(x.1), sign_ins) AS sign_in_members,
	arrayMap(x -> toString(x.2), sign_ins) AS sign_in_clients,
	arrayMap(x -> x.3, sign_ins) AS sign_in_times,
	arrayMap(x -> toString(x.4), sign_ins) AS sign_in_subjects,
	groupUniqArrayIf(user_session_issuer_id, user_session_issuer_id != '') AS issuers`

// episodeHaving keeps the attempts that can be a failure or show a part working: ones
// that connected, carry a reason, or hold a service sign-in.
const episodeHaving = ` AND ((` + fixCandidates + `) OR length(sign_ins) > 0)`

// readEpisodeAttempts reads the attempts episodes are derived from, as recorded by now:
// every attempt started from from by a person with an attempt that can read as failed
// since since. An unfinished one does once its live window has passed.
func readEpisodeAttempts(ctx context.Context, ch driver.Conn, filter FailingNowFilter, from, since, now time.Time) ([]attemptFacts, error) {
	organizationID := filter.OrganizationID
	until := now.Add(time.Nanosecond)
	where, args, err := AttemptFilter{
		StartedFrom: from, StartedBefore: until, OrganizationID: organizationID, ExcludeOrganizationIDs: nil, ProjectID: uuid.Nil, ServerID: "",
		PeopleFailingFrom: later(from, since.Add(-AttemptLiveWindow)), PeopleFailingBefore: until,
		PeopleProjectID: filter.ProjectID, PeopleIssuerID: filter.IssuerID, PeopleIssuerServerIDs: filter.IssuerServerIDs, PeopleSubject: filter.Subject, FixCandidatesOnly: false,
	}.where()
	if err != nil {
		return nil, err
	}
	having := episodeHaving
	args = append(append([]any{organizationID}, args...), now.UnixNano())
	if filter.ProjectID != uuid.Nil {
		// Servers belong to one project, so another project's attempt can end a failure here only by a service sign-in.
		having, args = having+` AND (project = ? OR length(sign_ins) > 0)`, append(args, filter.ProjectID)
	}
	rows, err := ch.Query(clickhouse.Context(ctx, clickhouse.WithSettings(episodeReadSettings(filter))), `SELECT * EXCEPT (sign_ins) FROM (SELECT`+episodeColumns+` FROM `+EventsTable+
		` WHERE organization_id = ? AND `+where+` AND event_time <= fromUnixTimestamp64Nano(?) GROUP BY organization_id, attempt_id HAVING subject != ''`+having+`)`+failingReadSQL,
		args...)
	if err != nil {
		return nil, readFailed("query episode attempts", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })

	var out []attemptFacts
	for rows.Next() {
		var a attemptFacts
		if err := rows.ScanStruct(&a); err != nil {
			return nil, fmt.Errorf("scan episode attempt: %w", err)
		}
		// A named client on any row names the attempt's app, so every episode read sees one pair.
		if a.NamedFamily != "" {
			a.ClientFamily, a.ClientVersion = a.NamedFamily, a.NamedVersion
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, readFailed("read episode attempt rows", err)
	}
	return out, nil
}

// failure is one failed attempt that can make a person failing.
type failure struct {
	a    attemptFacts
	end  Ending
	part Part

	// knownAt is when the attempt could first be read as failed: an attempt with no
	// final row is only failed once its live window has passed.
	knownAt time.Time
}

// failuresOf keeps the attempts that ended as a broken connection of a known person.
// An anonymous session is not one: the recorder cannot tell such callers apart.
func failuresOf(attempts []attemptFacts, now time.Time) []failure {
	var out []failure
	for _, a := range attempts {
		e := a.End(now)
		if !e.CountsAsFailing() || strings.HasPrefix(a.SubjectURN, string(urn.SessionSubjectKindAnonymous)+":") {
			continue
		}
		f := failure{a: a, end: e, part: PartOf(e.Step, e.Reason), knownAt: e.At}
		if !a.HasFinal {
			f.knownAt = later(e.At, a.StartedAt.Add(AttemptLiveWindow))
		}
		// The service connection that failed is the one on the row that ended the attempt.
		f.a.RemoteSessionClientID = a.EndingClientID
		// An app signs in to the gateway, not to the member a call was for.
		if f.part == PartAppSignIn {
			f.a.MemberID = ""
		}
		out = append(out, f)
	}
	return out
}

// connectionKey is the part of a connection a failure broke, told apart as far as its
// evidence is: an app sign-in by the client when one is named, a service sign-in by its
// service connection, and an attempt that reached no server by its project. Failures
// under one key are over together, so two that different successes end never share one.
func (f failure) connectionKey() string {
	a := f.a
	key := string(f.part) + "|" + a.SubjectURN + "|" + a.ServerKind + "|" + a.ServerID + "|" + a.MemberID + "|" + a.AppKey
	switch {
	case f.part == PartAppSignIn && NamedClient(a.ClientFamily):
		key += "|" + a.ClientFamily
	case f.part == PartServiceSignIn:
		key += "|" + a.RemoteSessionClientID
	}
	if a.ServerID == "" {
		key += "|" + a.ProjectID.String() + "|" + a.RemoteSessionClientID
	}
	return key
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// signIn is one recorded sign-in that worked: the app's to Speakeasy, or the person's
// to a service.
type signIn struct {
	part                              Part
	serverKind, server, member        string
	project                           uuid.UUID
	app, clientFamily, remoteClientID string
	at                                time.Time
}

// serverRef is a server, gateway or toolset by kind and id.
type serverRef struct{ kind, id string }

// evidence is everything recorded that shows part of a connection working.
type evidence struct {
	signIns map[string][]signIn

	// served are the failing people's own connections, and answers anyone's latest
	// answer per member, on the failing servers.
	served  map[serverRef][]lastServed
	answers map[serverRef][]lastServed

	// backing are the failing people's connections that used their own service sign-in, by the
	// MCP server reached directly or as a gateway member, read for runs with no usable one.
	backing map[string][]lastServed
}

func indexEvidence(attempts []attemptFacts, served, answers, backing []lastServed, now time.Time) evidence {
	ev := evidence{signIns: map[string][]signIn{}, served: map[serverRef][]lastServed{}, answers: map[serverRef][]lastServed{}, backing: map[string][]lastServed{}}
	for _, s := range served {
		ref := serverRef{kind: s.ServerKind, id: s.ServerID}
		ev.served[ref] = append(ev.served[ref], s)
	}
	for _, s := range answers {
		ref := serverRef{kind: s.ServerKind, id: s.ServerID}
		ev.answers[ref] = append(ev.answers[ref], s)
	}
	for _, s := range backing {
		if id := backingServerID(s.ServerKind, s.ServerID, s.MemberID); id != "" {
			ev.backing[id] = append(ev.backing[id], s)
		}
	}
	for _, a := range attempts {
		s := signIn{
			part: PartAppSignIn, serverKind: a.ServerKind, server: a.ServerID, member: "", project: a.ProjectID,
			app: a.AppKey, clientFamily: a.ClientFamily, remoteClientID: a.RemoteSessionClientID, at: time.Time{},
		}
		// Connected on the token step means the app was handed a working sign-in, new or
		// renewed. A renewed company sign-in is the same for an attempt that reached no server.
		// First-party sign-in has no token step and connects on consent.
		e := a.End(now)
		if e.Outcome == OutcomeConnected && (e.Step == StepInboundToken.name || e.Step == StepSignInRenewal.name ||
			(e.Step == StepInboundConsent.name && a.AppKey == AppFirstParty.key)) {
			s.at = e.At
			if who := a.credited(a.EndingSubject); who != "" {
				ev.signIns[who] = append(ev.signIns[who], s)
			}
		}
		s.part = PartServiceSignIn
		for i, at := range a.SignInTimes {
			s.member, s.remoteClientID, s.at = a.SignInMembers[i], a.SignInClients[i], at
			if who := a.credited(a.SignInSubjects[i]); who != "" {
				ev.signIns[who] = append(ev.signIns[who], s)
			}
		}
	}
	return ev
}

// creditColumns are what credited reads from an attempt's rows.
var creditColumns = `
	if(countIf(is_final) > 0,
		argMinIf(subject_urn, (event_time, step, outcome, reason, subject_urn), is_final),
		argMax(subject_urn, (event_time, step, reason, subject_urn))) AS ending_subject,
	uniqExactIf(subject_urn, ` + userRows + `) AS users,
	argMinIf(subject_urn, (event_time, subject_urn), ` + userRows + `) AS first_user`

// CreditedSubject is whom one attempt is credited to, as the person reads credit it:
// the subject that received its ending, else its only user. Empty for none.
func CreditedSubject(ctx context.Context, ch driver.Conn, organizationID string, attemptID uuid.UUID, from, to time.Time) (string, error) {
	rows, err := ch.Query(failingReadContext(ctx), `SELECT`+creditColumns+` FROM `+EventsTable+
		` WHERE organization_id = ? AND attempt_id = ? AND event_time >= fromUnixTimestamp64Nano(?) AND event_time <= fromUnixTimestamp64Nano(?)`+failingReadSQL,
		organizationID, attemptID, from.UnixNano(), to.UnixNano())
	if err != nil {
		return "", readFailed("query attempt credit", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })
	var a attemptFacts
	for rows.Next() {
		if err := rows.Scan(&a.EndingSubject, &a.Users, &a.FirstUser); err != nil {
			return "", fmt.Errorf("scan attempt credit: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return "", readFailed("read attempt credit", err)
	}
	return a.credited(a.EndingSubject), nil
}

// credited is the row's subject, else the attempt's only user, else none; a non-user subject is credited only to itself.
func (a attemptFacts) credited(rowSubject string) string {
	switch {
	case rowSubject != "":
		return rowSubject
	case a.Users == 1:
		return a.FirstUser
	}
	return ""
}

// lastWorked is the latest time the part f broke is known to have worked for f's
// connection, zero for never. Later than the failure, it means the failure is over.
func (ev evidence) lastWorked(f failure) time.Time {
	switch f.part {
	case PartAppSignIn:
		return ev.appSignedIn(f)
	case PartServiceSignIn:
		return ev.serviceSignedIn(f)
	case PartServer:
		return ev.answered(f.a.ServerKind, f.a.ServerID, f.a.MemberID)
	default:
		return time.Time{}
	}
}

// appSignedIn is when the person's app last signed in on f's server, or last had a
// request there served, whoever answered it. A service sign-in does not count: one made
// while signing in comes before the app has its own.
func (ev evidence) appSignedIn(f failure) time.Time {
	a := f.a
	var at time.Time
	for _, s := range ev.signIns[a.SubjectURN] {
		if s.part == PartAppSignIn && f.sameServer(s) && f.sameApp(s.app, s.clientFamily) {
			at = later(at, s.at)
		}
	}
	for _, s := range ev.served[serverRef{kind: a.ServerKind, id: a.ServerID}] {
		if s.SubjectURN == a.SubjectURN && f.sameApp(s.AppKey, s.ClientFamily) {
			at = later(at, s.ServedAt)
		}
	}
	return at
}

// serviceSignedIn is when the person last signed in to f's service, or the server last
// answered them over it. Speakeasy serving a request does not count, except for a
// failure at a gateway's own gate.
func (ev evidence) serviceSignedIn(f failure) time.Time {
	a := f.a
	var at time.Time
	signInEnds := !slices.Contains(endedOnlyByAnswer, f.end.Reason)
	for _, s := range ev.signIns[a.SubjectURN] {
		if signInEnds && s.part == PartServiceSignIn && f.sameService(s) {
			at = later(at, s.at)
		}
	}
	atGate := a.ServerKind == serverKindMeta && a.MemberID == "" && a.RemoteSessionClientID == ""
	for _, s := range ev.served[serverRef{kind: a.ServerKind, id: a.ServerID}] {
		if s.SubjectURN != a.SubjectURN {
			continue
		}
		switch {
		case atGate && s.MemberID == "":
			// The gateway serving the person again shows its gate let them through.
			at = later(at, s.ServedAt)
		case f.servedBySameService(s):
			at = later(at, s.AnsweredAt)
		}
	}
	return at
}

// answered is when the server, or the gateway member, last answered anyone. Any member
// answering through a gateway shows the gateway's own checks work.
func (ev evidence) answered(kind, server, member string) time.Time {
	var at time.Time
	if server == "" {
		return at
	}
	for _, s := range ev.answers[serverRef{kind: kind, id: server}] {
		if s.MemberID == member || (kind == serverKindMeta && member == "") {
			at = later(at, s.AnsweredAt)
		}
	}
	return at
}

// answeredBefore is the latest answer, from from and no later than e's latest reason began, given
// to e's person over their own service sign-in: on the MCP server e reached, directly or through any
// gateway, else on e's route. A failure at a gateway alone counts only its own service connection.
func (ev evidence) answeredBefore(e Episode, from time.Time) time.Time {
	before := e.ReasonSince
	if before.IsZero() {
		before = e.OpenedAt
	}
	var at time.Time
	keep := func(s lastServed) {
		if s.SubjectURN == e.SubjectURN && s.RemoteSessionClientID != "" && !s.AnsweredAt.After(before) && !s.AnsweredAt.Before(from) {
			at = later(at, s.AnsweredAt)
		}
	}
	if backing := e.BackingServerID(); backing != "" {
		for _, s := range ev.backing[backing] {
			keep(s)
		}
		return at
	}
	if e.ServerID == "" {
		return at
	}
	atGateway := e.ServerKind == serverKindMeta && e.MemberID == ""
	for _, s := range ev.served[serverRef{kind: e.ServerKind, id: e.ServerID}] {
		switch {
		case atGateway && e.ServiceClientID != "":
			// The failure names its service connection: only answers over it count.
			if s.RemoteSessionClientID == e.ServiceClientID {
				keep(s)
			}
		case atGateway || s.MemberID == e.MemberID:
			// A gateway's own gate names no member: the person's own sign-ins to any of its members count.
			keep(s)
		}
	}
	return at
}

func (f failure) sameServer(s signIn) bool {
	a := f.a
	if s.serverKind != a.ServerKind || s.server != a.ServerID {
		return false
	}
	return a.ServerID != "" || (s.project == a.ProjectID && s.remoteClientID == a.RemoteSessionClientID)
}

// sameApp: unnamed failures match any app but the dashboard; named ones the same family under any app key, else the same app key.
func (f failure) sameApp(app, clientFamily string) bool {
	switch {
	case !NamedClient(f.a.ClientFamily):
		return app != AppFirstParty.key || f.a.AppKey == AppFirstParty.key
	case f.a.ClientFamily == clientFamily:
		return true
	case f.a.AppKey != AppUnverified.key && app != f.a.AppKey:
		return false
	}
	return !NamedClient(clientFamily)
}

// servedBySameService reports whether the person's served connection s, on f's server,
// used the service sign-in that failed.
func (f failure) servedBySameService(s lastServed) bool {
	failed, used := f.a.RemoteSessionClientID, s.RemoteSessionClientID
	if s.MemberID != f.a.MemberID {
		// A failure on the gateway alone can be any member's service, so only the same service connection ties a member to it.
		return f.a.MemberID == "" && failed != "" && failed == used
	}
	// A failure naming a service connection ends only over that one. Hosted failures name none.
	return failed == "" || failed == used
}

// sameService compares the service connection when both rows name one. Otherwise the
// server or member the sign-in is for decides, which a gateway alone does not name.
func (f failure) sameService(s signIn) bool {
	a := f.a
	if a.RemoteSessionClientID != "" && s.remoteClientID != "" {
		return a.RemoteSessionClientID == s.remoteClientID
	}
	endpoint := serviceEndpoint(a.ServerKind, a.ServerID, a.MemberID)
	return endpoint != "" && endpoint == serviceEndpoint(s.serverKind, s.server, s.member)
}

// serviceEndpoint is the server a service sign-in is for: the gateway member, or the
// server itself. A sign-in for a direct server names it as the member too.
func serviceEndpoint(kind, server, member string) string {
	switch {
	case member != "":
		return member
	case kind == serverKindMCP || kind == serverKindToolset:
		return server
	default:
		return ""
	}
}

// openEpisodes returns the run of failures since the broken part last worked, for each
// part of a connection whose latest failure is not over and became known since since.
// Evidence at exactly the failure's time does not end it. from is the earliest attempt
// start read: a run's start is known only when the part was seen working after it.
// expired, when read, dates the person's next sign-in to the service after a refused renewal.
func openEpisodes(failures []failure, ev evidence, expired *expiredSignIns, since, from time.Time) []Episode {
	byKey := map[string][]failure{}
	for _, f := range failures {
		byKey[f.connectionKey()] = append(byKey[f.connectionKey()], f)
	}
	var episodes []Episode
	for _, fs := range byKey {
		latest := slices.MaxFunc(fs, func(x, y failure) int {
			return cmp.Or(x.end.At.Compare(y.end.At), slices.Compare(x.a.AttemptID[:], y.a.AttemptID[:]))
		})
		if latest.knownAt.Before(since) {
			continue
		}
		worked := ev.lastWorked(latest)
		if worked.After(latest.end.At) {
			continue
		}
		a := latest.a
		e := Episode{
			SubjectURN: a.SubjectURN, ProjectID: a.ProjectID, ServerKind: a.ServerKind, ServerID: a.ServerID, MemberID: a.MemberID,
			AppKey: a.AppKey, ClientFamily: a.ClientFamily, ClientVersion: a.ClientVersion, ProviderHost: a.ProviderHost,
			Part: latest.part, OpeningReason: latest.end.Reason, Reason: latest.end.Reason, Step: latest.end.Step,
			OpenedAt: latest.end.At, Start: StartEarliestSeen, ReasonSince: latest.end.At, LastFailureAt: latest.end.At, Failures: 0, LastWorkedAt: worked,
			Apps:      []EpisodeApp{{Key: a.AppKey, Family: a.ClientFamily, Version: a.ClientVersion}},
			AppsTotal: 1,
			Issuers:   nil, Unrecorded: false, ServiceClientID: "", ProviderRefusedAt: time.Time{}, ProviderRefusalReason: "",
			SignInTriedAt: time.Time{},
		}
		if latest.part == PartServiceSignIn {
			e.ServiceClientID = a.RemoteSessionClientID
		}
		apps := map[EpisodeApp]bool{e.Apps[0]: true}
		opening, folded, sameReason := latest, false, true
		var refusal failure
		refused := false
		// Newest first, so the kept apps are the latest when there are more than MaxEpisodeApps.
		slices.SortFunc(fs, func(x, y failure) int {
			return cmp.Or(y.end.At.Compare(x.end.At), slices.Compare(y.a.AttemptID[:], x.a.AttemptID[:]))
		})
		for _, f := range fs {
			if f.end.At.Before(worked) {
				continue
			}
			if sameReason = sameReason && f.end.Reason == latest.end.Reason; sameReason {
				e.ReasonSince = f.end.At
			}
			if f.end.Step == StepProviderRefresh.name && NoAccountConnection(f.end.Step, f.end.Reason) {
				e.ProviderRefusedAt, e.ProviderRefusalReason, refusal, refused = f.end.At, f.end.Reason, f, true
			}
			e.Failures += f.a.Weight
			folded = folded || f.a.Weight > 1
			e.Unrecorded = e.Unrecorded || len(f.a.Issuers) == 0
			for _, issuer := range f.a.Issuers {
				if !slices.Contains(e.Issuers, issuer) {
					e.Issuers = append(e.Issuers, issuer)
				}
			}
			if app := (EpisodeApp{Key: f.a.AppKey, Family: f.a.ClientFamily, Version: f.a.ClientVersion}); !apps[app] {
				apps[app] = true
				e.AppsTotal++
				if len(e.Apps) < MaxEpisodeApps {
					e.Apps = append(e.Apps, app)
				}
			}
			if cmp.Or(f.end.At.Compare(opening.end.At), slices.Compare(f.a.AttemptID[:], opening.a.AttemptID[:])) < 0 {
				opening = f
			}
		}
		e.OpenedAt, e.OpeningReason = opening.end.At, opening.end.Reason
		if refused {
			e.SignInTriedAt = expired.signInTriedAfter(refusal)
		}
		// An attempt started before from is not read, so one ending after the part worked is read only once it worked a live window after from.
		// A row the limiter folded repeats into stands for earlier failures whose times were not kept.
		if !worked.Before(from.Add(AttemptLiveWindow)) && worked.Before(e.OpenedAt) && !folded {
			e.Start = StartFirstFailure
		}
		slices.Sort(e.Issuers)
		episodes = append(episodes, e)
	}
	return episodes
}
