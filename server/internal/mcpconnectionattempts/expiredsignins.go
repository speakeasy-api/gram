package mcpconnectionattempts

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// RenewalFollowOn reports a failure that can only follow from the person's service connection
// having no usable grant: the app told to reconnect, or a request finding no connection.
func RenewalFollowOn(step, reason string) bool {
	switch reason {
	case CodeUpstreamReconnectRequired.name:
		return step != StepProviderRefresh.name
	case CodeInvalidRemoteSession.name:
		return step != StepInboundConsent.name
	}
	return false
}

// expiryRow is one of a person's rows that bears on an expired sign-in: the service refusing to
// renew their grant with invalid_grant, or the person signing in to a service, whatever came of it.
type expiryRow struct {
	SubjectURN string    `ch:"subject_urn"`
	ServerKind string    `ch:"server_kind"`
	ServerID   string    `ch:"server_id"`
	MemberID   string    `ch:"member_id"`
	ClientID   string    `ch:"remote_session_client_id"`
	At         time.Time `ch:"event_time"`
	Expired    bool      `ch:"expired"`
}

// expiryRowsQuery reads the people's expiries and sign-ins to a service in every project. Arguments:
// organization, from, until, subjects.
var expiryRowsQuery = `
SELECT subject_urn, server_kind, server_id, member_id, remote_session_client_id, event_time,
	step = '` + StepProviderRefresh.name + `' AND reason = '` + CodeInvalidGrant.name + `' AS expired
FROM ` + EventsTable + `
WHERE organization_id = ? AND event_time >= fromUnixTimestamp64Nano(?) AND event_time <= fromUnixTimestamp64Nano(?) AND subject_urn IN ?
	AND (step IN ('` + StepProviderSignIn.name + `', '` + StepProviderToken.name + `', '` + StepUpstreamEMA.name + `')
		OR (step = '` + StepProviderRefresh.name + `' AND (reason = '` + CodeInvalidGrant.name + `'
			OR step_result IN ('` + ResultRefreshed.name + `', '` + ResultAdoptedConcurrentWinner.name + `'))))` + failingReadSQL

// expiryBatch bounds the people in one expiry read.
const expiryBatch = 1000

// expiredSignIns is what decides which failures follow only from a person's saved sign-in to a
// service reaching the end of its life: the service refusing to renew it with invalid_grant.
type expiredSignIns struct {
	// rows are each person's expiries and sign-ins, oldest first.
	rows map[string][]expiryRow

	// used are the service connections each person used, by person and server.
	used map[string]map[string]bool

	// from is the earliest time read.
	from time.Time
}

// readExpiredSignIns reads the failing people's expiries and sign-ins to a service across the
// organization since from, and indexes the service connections each used on a server.
func readExpiredSignIns(ctx context.Context, ch driver.Conn, organizationID string, failures []failure, attempts []attemptFacts, ev evidence, from, now time.Time) (*expiredSignIns, error) {
	people := map[string]bool{}
	for _, f := range failures {
		people[f.a.SubjectURN] = true
	}
	x := &expiredSignIns{rows: map[string][]expiryRow{}, used: map[string]map[string]bool{}, from: from}
	for batch := range slices.Chunk(slices.Sorted(maps.Keys(people)), expiryBatch) {
		if err := x.read(ctx, ch, organizationID, batch, from, now); err != nil {
			return nil, err
		}
	}
	for _, rows := range x.rows {
		slices.SortFunc(rows, func(a, b expiryRow) int { return a.At.Compare(b.At) })
	}
	for _, a := range attempts {
		x.use(a.SubjectURN, a.ServerKind, a.ServerID, a.MemberID, a.RemoteSessionClientID, a.EndingClientID)
		for i := range a.SignInTimes {
			x.use(a.credited(a.SignInSubjects[i]), a.ServerKind, a.ServerID, a.SignInMembers[i], a.SignInClients[i])
		}
	}
	for _, rows := range ev.served {
		for _, s := range rows {
			x.use(s.SubjectURN, s.ServerKind, s.ServerID, s.MemberID, s.RemoteSessionClientID)
		}
	}
	for _, rows := range ev.backing {
		for _, s := range rows {
			x.use(s.SubjectURN, s.ServerKind, s.ServerID, s.MemberID, s.RemoteSessionClientID)
		}
	}
	for subject, rows := range x.rows {
		for _, r := range rows {
			x.use(subject, r.ServerKind, r.ServerID, r.MemberID, r.ClientID)
		}
	}
	return x, nil
}

func (x *expiredSignIns) read(ctx context.Context, ch driver.Conn, organizationID string, subjects []string, from, now time.Time) error {
	rows, err := ch.Query(failingReadContext(ctx), expiryRowsQuery, organizationID, from.UnixNano(), now.UnixNano(), subjects)
	if err != nil {
		return readFailed("query expired sign-ins", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })
	for rows.Next() {
		var r expiryRow
		if err := rows.ScanStruct(&r); err != nil {
			return fmt.Errorf("scan expired sign-in: %w", err)
		}
		x.rows[r.SubjectURN] = append(x.rows[r.SubjectURN], r)
	}
	if err := rows.Err(); err != nil {
		return readFailed("read expired sign-in rows", err)
	}
	return nil
}

// usedKeys are where a person's connection on a server counts as used: the server or gateway member,
// and for a gateway the gateway as a whole, since a failure there can name no member.
func usedKeys(subject, kind, server, member string) []string {
	if subject == "" || server == "" {
		return nil
	}
	keys := []string{subject + "|" + kind + "|" + server + "|" + member}
	if kind == serverKindMeta && member != "" {
		keys = append(keys, subject+"|"+kind+"|"+server+"|")
	}
	return keys
}

func (x *expiredSignIns) use(subject, kind, server, member string, clients ...string) {
	for _, key := range usedKeys(subject, kind, server, member) {
		for _, c := range clients {
			if c == "" {
				continue
			}
			if x.used[key] == nil {
				x.used[key] = map[string]bool{}
			}
			x.used[key][c] = true
		}
	}
}

// onlyConnection is the one service connection the person used on f's server, empty for none or several.
func (x *expiredSignIns) onlyConnection(f failure) string {
	used := x.used[f.a.SubjectURN+"|"+f.a.ServerKind+"|"+f.a.ServerID+"|"+f.a.MemberID]
	if len(used) != 1 {
		return ""
	}
	for c := range used {
		return c
	}
	return ""
}

// excludes reports a failure that only follows from the person's saved sign-in to a service reaching
// the end of its life: the service refusing to renew it, or, until the person next tries to sign in
// to that service, the app told to reconnect or a request finding no connection. A row the refusal
// stamped is decided by its stamp. An older row is decided only when it names the refused connection,
// or the person used no other connection on its server; otherwise it is not excluded.
// A sign-in or follow-on failure from before a refusal the person has since tried to sign in after is
// left out too, so the run after the expiry starts at that sign-in.
func (x *expiredSignIns) excludes(f failure) bool {
	switch {
	case f.end.Step == StepProviderRefresh.name && f.end.Reason == CodeInvalidGrant.name:
		return true
	case x.beforeExpiry(f):
		return true
	case !RenewalFollowOn(f.end.Step, f.end.Reason):
		return false
	}
	stamped := f.a.EndingSubReason == CauseRenewalRefused
	if !stamped && !legacyFollowOn(f) {
		return false
	}
	client := f.a.RemoteSessionClientID
	if client == "" && !stamped {
		if client = x.onlyConnection(f); client == "" {
			return false
		}
	}
	expiredAt, found := x.lastExpiry(f.a.SubjectURN, client, f.end.At)
	switch {
	case found:
	case stamped:
		// The refusal is older than the read; any sign-in since the read began ends the exclusion.
		expiredAt = x.from
	default:
		return false
	}
	return !x.triedBetween(f, client, expiredAt, f.end.At)
}

// legacyReconnectCauses are the causes an app told to reconnect was recorded with when its stored
// grant had expired, before rows named the connection and recorded renewal_refused.
var legacyReconnectCauses = []string{"grant_unusable", "chosen_grant_unusable", "hosted_registration_check"}

// legacyFollowOn reports an unstamped follow-on that may have been written before refusals were
// recorded on their rows. Every reconnect a stored-grant check decides now names its connection, so
// one naming it, or one with a cause no expiry gave, has another cause. A request that found no
// connection is one when it says only that: the stamp replaces that detail when the grant's renewal
// was refused, and a grant is the person's on that connection wherever it is used.
func legacyFollowOn(f failure) bool {
	switch f.end.Reason {
	case CodeUpstreamReconnectRequired.name:
		return f.a.RemoteSessionClientID == "" && slices.Contains(legacyReconnectCauses, f.a.EndingSubReason)
	case CodeInvalidRemoteSession.name:
		return f.a.EndingSubReason == "" || f.a.EndingSubReason == CodeInvalidRemoteSession.name
	}
	return false
}

// beforeExpiry reports a sign-in or follow-on failure on a connection the service later refused to
// renew, when the person has tried to sign in to it since that refusal: the run after the expiry
// starts at that sign-in and takes nothing from before it.
func (x *expiredSignIns) beforeExpiry(f failure) bool {
	if !signInStep(f.end.Step) && !RenewalFollowOn(f.end.Step, f.end.Reason) {
		return false
	}
	client := cmp.Or(f.a.RemoteSessionClientID, x.onlyConnection(f))
	if client == "" {
		return false
	}
	expired := false
	for _, r := range x.rows[f.a.SubjectURN] {
		switch {
		case !r.At.After(f.end.At):
		case r.Expired:
			expired = expired || r.ClientID == client
		case expired && sameServiceAs(f, client, r):
			return true
		}
	}
	return false
}

// signInStep reports a step of the person signing in to a service.
func signInStep(step string) bool {
	return step == StepProviderSignIn.name || step == StepProviderToken.name || step == StepUpstreamEMA.name
}

// lastExpiry is the person's latest refusal on client at or before at; any client when client is empty.
func (x *expiredSignIns) lastExpiry(subject, client string, at time.Time) (time.Time, bool) {
	var last time.Time
	found := false
	for _, r := range x.rows[subject] {
		if r.At.After(at) {
			break
		}
		if r.Expired && (client == "" || r.ClientID == client) {
			last, found = r.At, true
		}
	}
	return last, found
}

// triedBetween reports the person signing in to f's service, on client when it is known, after after and no later than until.
func (x *expiredSignIns) triedBetween(f failure, client string, after, until time.Time) bool {
	for _, r := range x.rows[f.a.SubjectURN] {
		if r.At.After(until) {
			break
		}
		if !r.Expired && r.At.After(after) && sameServiceAs(f, client, r) {
			return true
		}
	}
	return false
}

// sameServiceAs compares the service connection when both name one, else the server or member the sign-in is for.
func sameServiceAs(f failure, client string, r expiryRow) bool {
	if client != "" && r.ClientID != "" {
		return client == r.ClientID
	}
	endpoint := serviceEndpoint(f.a.ServerKind, f.a.ServerID, f.a.MemberID)
	return endpoint != "" && endpoint == serviceEndpoint(r.ServerKind, r.ServerID, r.MemberID)
}

// signInTriedAfter is the person's first sign-in to the refused service after the refusal, worked or failed;
// zero for none, or when nothing was read.
func (x *expiredSignIns) signInTriedAfter(refusal failure) time.Time {
	if x == nil {
		return time.Time{}
	}
	for _, r := range x.rows[refusal.a.SubjectURN] {
		if !r.Expired && r.At.After(refusal.end.At) && sameServiceAs(refusal, refusal.a.RemoteSessionClientID, r) {
			return r.At
		}
	}
	return time.Time{}
}
