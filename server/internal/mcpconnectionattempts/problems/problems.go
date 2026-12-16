// Package problems groups the people who cannot connect right now into suspected problems.
//
// An episode is one person's ongoing failure on one connection, from
// mcpconnectionattempts.ReadFailingNow. Only people (users) count. The rule:
//  1. Each failure has a way: the part that broke and who has to fix its latest error.
//     The parts are the app's sign-in to the Speakeasy MCP server (inbound), and the
//     server's sign-in to the outside service and its request to it (outbound). Only
//     failures of the same way are grouped.
//  2. Within each way, a group is minPeople or more people whose failures share one of:
//     - a server: the Speakeasy MCP server, gateway or toolset the app connects to. A
//     direct server or gateway member is its mcp_servers row, anything else its own kind
//     and id (and member, when it has one);
//     - a service, only for outbound failures the provider fixes: what the server connects
//     out to (the outbound session issuer for a service sign-in when the server has one,
//     else the remote URL host), on minServersPerService or more servers;
//     - an app version: a named client family and version, with its failures where
//     another named family worked after the first failure there. For an app sign-in that
//     is the front the app signs in at (the direct server, or the gateway whichever its
//     member), and worked means served; otherwise it is the server behind every route,
//     and worked means the outside service answered, any member counting for a failure
//     at a gateway itself. When it has any such failure, it also takes its failures on no
//     MCP server; failures without that evidence stay out.
//  3. Every group becomes a problem. A failure that fits several is counted in one: the
//     group with the most people is taken first (ties: app version, server, service, then
//     key), its failures are set aside, and the rest are grouped again until none is left.
//     Once a server is taken, its service is not a group in that way.
//  4. A failure in no group that opened onePersonFor or more before now is a problem for
//     that person, one per person and way.
//  5. A failure with no usable account connection for the person, none ready or a refresh the
//     provider refused or that needs signing in again, is its own way. It counts only on an MCP server that answered them over
//     their own sign-in within RecentUse before that failure began, and then only in a server
//     group: one person, or a connection never made or left idle, is not a problem.
//  6. A refused renewal makes what follows it fail. Missing connections are grouped first. A
//     follow-on failure (the service connection needs renewing, or no usable one was found) is
//     explained when the same person has, in one of their problems, a run on the same server where
//     the service refused to renew their sign-in, no later than the follow-on began. A follow-on
//     naming a service connection needs the refusal on that connection; one naming none (an app
//     told to reconnect is recorded without one) can be explained by a refusal on any of them. A gateway where a member's renewal may explain a failure naming no member is
//     grouped whole after its members. A group of only explained failures, or one person's, takes
//     nothing and is not listed: its people are already counted with their renewal. A group with
//     anyone else is listed whole. A refusal explains nothing from the person's next sign-in to the
//     service on, worked or failed: a run still failing then is not a refused renewal.
//  7. A renewal the service refused with invalid_grant is the person's saved sign-in reaching the end
//     of its life, which they renew by signing in again. The read leaves it out, with the follow-on
//     failures it explains until the person next tries to sign in to the service (FailingNowFilter's
//     WithoutExpiredSignIns), so a problem is grouped from the other people alone. Refusals for any
//     other reason count as in 6.
package problems

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/issuerurl"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// minPeople is how many distinct people make a server, service or app version a problem.
	minPeople = 2

	// minServersPerService is how many servers must share an upstream for it to be a service problem.
	minServersPerService = 2

	// onePersonFor is how long one person must fail the same way to be a problem alone.
	onePersonFor = 24 * time.Hour

	// triedWithin is how recently a person must have last failed.
	triedWithin = 24 * time.Hour
)

// RecentUse is how long before a missing account connection's first failure the server must
// have answered the person for the connection to count as one that was working.
const RecentUse = 7 * 24 * time.Hour

// Rule is the rule a problem was listed by. The values are a contract with the dashboard.
type Rule string

const (
	// RuleSameServer is people failing the same way on one server.
	RuleSameServer Rule = "same_server"

	// RuleSameService is people failing the same way on servers sharing one upstream.
	RuleSameService Rule = "same_service"

	// RuleSameAppVersion is people failing the same way on one app version.
	RuleSameAppVersion Rule = "same_app_version"

	// RuleOnePerson is one person failing the same way for onePersonFor.
	RuleOnePerson Rule = "one_person"
)

// ScopeKind is what a problem is about. The values are a contract with the dashboard.
type ScopeKind string

const (
	// ScopeServer is one Speakeasy MCP server, gateway or toolset. Its key is the mcp_servers id, else kind:id.
	ScopeServer ScopeKind = "server"

	// ScopeService is what servers connect out to. Its key is the outbound session issuer or the remote URL host.
	ScopeService ScopeKind = "service"

	// ScopeAppVersion is one client family and version. Its key is family@version.
	ScopeAppVersion ScopeKind = "app_version"

	// ScopePerson is one person. Its key is the subject URN.
	ScopePerson ScopeKind = "person"
)

// Scope is what a problem is about and the key that identifies it.
type Scope struct {
	// Kind is the kind of scope.
	Kind ScopeKind

	// Key identifies it within its kind.
	Key string
}

// App is a client family and version.
type App struct {
	// Family is the client family.
	Family string

	// Version is the client version.
	Version string
}

// Upstream is the configured upstream of an mcp_servers row.
type Upstream struct {
	// URL is the remote MCP server URL.
	URL string

	// Issuer is the issuer the server signs in to for the person, empty for none.
	Issuer string
}

// Problem is a suspected problem: people failing the same way that a rule groups.
type Problem struct {
	// ID is a key of organization, scope and way, not an incident id: it changes when another scope wins.
	ID string

	// OrganizationID is the organization.
	OrganizationID string

	// Rule is the rule it was listed by.
	Rule Rule

	// Scope is what it is about.
	Scope Scope

	// Part is the part of the connection that is broken.
	Part mcpconnectionattempts.Part

	// WhoFixes is who has to fix the latest reason of its episodes.
	WhoFixes mcpconnectionattempts.WhoFixes

	// Since is the earliest OpenedAt of its episodes.
	Since time.Time

	// SinceStart says whether Since is when it began: only when every episode's start is known.
	SinceStart mcpconnectionattempts.Start

	// LastFailedAt is the latest failure of its episodes.
	LastFailedAt time.Time

	// People counts distinct subjects.
	People int

	// Episodes are the open episodes it groups.
	Episodes []mcpconnectionattempts.FailingPerson

	// SharedApp is the named family and version every episode has, zero otherwise.
	SharedApp App

	// OtherAppsWorked is whether another named family worked on one of its servers after its first failure there.
	OtherAppsWorked bool

	// OthersOnScope counts the people failing on its scope who are not in it, zero for a person.
	OthersOnScope int

	// RecordedSince is when its organization's logs were last turned on; nothing earlier counts toward it.
	RecordedSince time.Time
}

// way is how an episode failed: two episodes failed the same way when both are equal.
type way struct {
	part mcpconnectionattempts.Part
	who  mcpconnectionattempts.WhoFixes

	// stopped is a missing account connection, whichever part found it: it groups only with its own kind.
	stopped bool
}

// stoppedWay is the way of every missing account connection.
var stoppedWay = way{part: "", who: mcpconnectionattempts.WhoPerson, stopped: true}

func wayOf(e mcpconnectionattempts.FailingPerson) way {
	if MissingConnection(e) {
		return stoppedWay
	}
	// Reasons missing from the catalog all share WhoNobody, so they are one way per part.
	meaning, _ := mcpconnectionattempts.MeaningOf(e.Reason)
	return way{part: e.Part, who: meaning.WhoFixes, stopped: false}
}

// partOf is the problem's part: its way's, or for stopped connections the part every episode shares, else the service sign-in.
func partOf(w way, eps []mcpconnectionattempts.FailingPerson) mcpconnectionattempts.Part {
	if !w.stopped {
		return w.part
	}
	for _, e := range eps[1:] {
		if e.Part != eps[0].Part {
			return mcpconnectionattempts.PartServiceSignIn
		}
	}
	return eps[0].Part
}

// isPerson reports whether the subject is a user; keys, agents and workloads are not counted.
func isPerson(subject string) bool {
	s, err := urn.ParseSessionSubject(subject)
	return err == nil && s.Kind == urn.SessionSubjectKindUser
}

// servedKey is where evidence is looked up: the front an app signs in at, or with server set the merged server.
type servedKey struct{ kind, id, server string }

// evidenceKey is the front for an app sign-in, shared by a gateway's members as in the parent's appSignedIn, else the merged server behind every route.
func evidenceKey(e mcpconnectionattempts.FailingPerson, part mcpconnectionattempts.Part) servedKey {
	if part == mcpconnectionattempts.PartAppSignIn {
		return servedKey{kind: e.ServerKind, id: e.ServerID, server: ""}
	}
	return servedKey{kind: "", id: "", server: ServerOf(e)}
}

// workedAt is when a family was last served and last answered on one server.
type workedAt struct{ served, answered time.Time }

// ServerOf is the episode's server: its mcp_servers row, else its own kind, id and member.
func ServerOf(e mcpconnectionattempts.FailingPerson) string {
	if id := e.BackingServerID(); id != "" {
		return id
	}
	if e.MemberID == "" {
		return e.ServerKind + ":" + e.ServerID
	}
	return e.ServerKind + ":" + e.ServerID + ":" + e.MemberID
}

// kindRank breaks ties, narrowest first; the exhaustive linter requires ScopePerson.
var kindRank = map[ScopeKind]int{ScopeAppVersion: 0, ScopeServer: 1, ScopeService: 2, ScopePerson: 3}

var ruleOf = map[ScopeKind]Rule{
	ScopeServer:     RuleSameServer,
	ScopeService:    RuleSameService,
	ScopeAppVersion: RuleSameAppVersion,
	ScopePerson:     RuleOnePerson,
}

// grouper holds one Group call's inputs, indexed.
type grouper struct {
	organizationID string
	episodes       []mcpconnectionattempts.FailingPerson
	people         []bool
	ways           []way
	servers        []string
	scopes         [][]Scope
	onScope        map[Scope]map[string]struct{}
	worked         map[servedKey]map[string]workedAt

	// explained are the follow-on failures of refused renewals a problem took.
	explained []bool
}

func newGrouper(organizationID string, episodes []mcpconnectionattempts.FailingPerson, upstreams map[string]Upstream, served []mcpconnectionattempts.ServedByFamily) grouper {
	g := grouper{
		organizationID: organizationID,
		episodes:       episodes,
		people:         make([]bool, len(episodes)),
		ways:           make([]way, len(episodes)),
		servers:        make([]string, len(episodes)),
		scopes:         make([][]Scope, len(episodes)),
		worked:         map[servedKey]map[string]workedAt{},
		explained:      make([]bool, len(episodes)),
		onScope:        map[Scope]map[string]struct{}{},
	}
	for i, e := range episodes {
		g.people[i] = isPerson(e.SubjectURN)
		g.ways[i] = wayOf(e)
		g.servers[i] = ServerOf(e)
		if g.people[i] {
			g.scopes[i] = scopesOf(e, g.ways[i], g.servers[i], upstreams)
			// Everyone failing on a scope counts as others on it, whether or not they can join a problem.
			for _, sc := range g.scopes[i] {
				if g.onScope[sc] == nil {
					g.onScope[sc] = map[string]struct{}{}
				}
				g.onScope[sc][e.SubjectURN] = struct{}{}
			}
			if MissingConnection(e) {
				g.scopes[i] = stoppedWhileInUseScopes(e, g.scopes[i])
			}
		}
	}
	for _, s := range served {
		var row mcpconnectionattempts.FailingPerson
		row.ServerKind, row.ServerID, row.MemberID = s.ServerKind, s.ServerID, s.MemberID
		g.addWorked(evidenceKey(row, mcpconnectionattempts.PartAppSignIn), s)
		g.addWorked(evidenceKey(row, mcpconnectionattempts.PartServer), s)
		if s.OnGatewayMember() {
			// Any member answering shows the gateway itself works.
			row.MemberID = ""
			g.addWorked(evidenceKey(row, mcpconnectionattempts.PartServer), s)
		}
	}
	return g
}

func (g grouper) addWorked(k servedKey, s mcpconnectionattempts.ServedByFamily) {
	if g.worked[k] == nil {
		g.worked[k] = map[string]workedAt{}
	}
	w := g.worked[k][s.ClientFamily]
	if s.LastServedAt.After(w.served) {
		w.served = s.LastServedAt
	}
	if s.LastAnsweredAt.After(w.answered) {
		w.answered = s.LastAnsweredAt
	}
	g.worked[k][s.ClientFamily] = w
}

// scopesOf are the candidates an episode can join.
func scopesOf(e mcpconnectionattempts.FailingPerson, w way, server string, upstreams map[string]Upstream) []Scope {
	var out []Scope
	if e.OnMCPServer() {
		out = append(out, Scope{Kind: ScopeServer, Key: server})
		if w.part != mcpconnectionattempts.PartAppSignIn && w.who == mcpconnectionattempts.WhoProvider {
			if key := serviceOf(e, upstreams); key != "" {
				out = append(out, Scope{Kind: ScopeService, Key: key})
			}
		}
	}
	if mcpconnectionattempts.NamedClient(e.ClientFamily) && e.ClientVersion != "" {
		out = append(out, Scope{Kind: ScopeAppVersion, Key: e.ClientFamily + "@" + e.ClientVersion})
	}
	return out
}

// MissingConnection reports a run whose latest failure found no usable account connection for the person.
func MissingConnection(e mcpconnectionattempts.FailingPerson) bool {
	return mcpconnectionattempts.NoAccountConnection(e.Step, e.Reason)
}

// stoppedWhileInUse reports that the server answered the person within RecentUse before the run of its latest reason began.
func stoppedWhileInUse(e mcpconnectionattempts.FailingPerson) bool {
	at, since := e.LastAnsweredForPersonAt, e.ReasonSince
	if since.IsZero() {
		since = e.OpenedAt
	}
	return e.OnMCPServer() && !at.IsZero() && !at.Before(since.Add(-RecentUse)) && !at.After(since)
}

// stoppedWhileInUseScopes keeps a missing connection's server scope, only when it stopped while in use on a known server.
func stoppedWhileInUseScopes(e mcpconnectionattempts.FailingPerson, scopes []Scope) []Scope {
	// A gateway failure naming a service connection but no member could be any member's.
	if !stoppedWhileInUse(e) || (e.GatewayID() != "" && e.MemberID == "" && e.ServiceClientID != "") {
		return nil
	}
	return slices.DeleteFunc(scopes, func(s Scope) bool { return s.Kind != ScopeServer })
}

// candidate is a scope in one way, with counts kept as its episodes leave the pool.
type candidate struct {
	scope     Scope
	members   []int
	alive     int
	subjects  map[string]int
	servers   map[string]int
	dirty     bool
	qualifies bool

	// people and picks are what it would take now; an app version takes only episodes with evidence.
	people int
	picks  []int
}

// Group applies the package rule, most people first, then earliest Since, then ID; upstreams is keyed by mcp_servers id.
func Group(organizationID string, episodes []mcpconnectionattempts.FailingPerson, upstreams map[string]Upstream, served []mcpconnectionattempts.ServedByFamily, now time.Time) []Problem {
	g := newGrouper(organizationID, episodes, upstreams, served)
	taken := make([]bool, len(episodes))

	byWay := map[way][]int{}
	for i := range episodes {
		if len(g.scopes[i]) > 0 {
			byWay[g.ways[i]] = append(byWay[g.ways[i]], i)
		}
	}

	// Missing connections go first, so the follow-on failures of the renewals they take are known before the other ways.
	// A gateway where a member's renewal may explain a failure naming no member is grouped whole once those renewals are.
	stopped := byWay[stoppedWay]
	waiting := g.waitingGateways(stopped)
	out := g.groupWay(stoppedWay, slices.DeleteFunc(slices.Clone(stopped), func(i int) bool { return waiting[g.servers[i]] }), taken)
	g.explain(taken)
	out = append(out, g.groupWay(stoppedWay, slices.DeleteFunc(stopped, func(i int) bool { return !waiting[g.servers[i]] }), taken)...)
	for w, idx := range byWay {
		if w != stoppedWay {
			out = append(out, g.groupWay(w, idx, taken)...)
		}
	}
	out = append(out, g.longFailures(taken, now)...)

	slices.SortFunc(out, func(a, b Problem) int {
		return cmp.Or(cmp.Compare(b.People, a.People), a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// groupWay picks the candidates of one way. Picks in one way never change another, except that missing connections explain follow-on failures.
func (g grouper) groupWay(w way, idx []int, taken []bool) []Problem {
	cands := map[Scope]*candidate{}
	for _, i := range idx {
		for _, s := range g.scopes[i] {
			c := cands[s]
			if c == nil {
				c = &candidate{scope: s, members: nil, alive: 0, subjects: map[string]int{}, servers: map[string]int{}, dirty: true, qualifies: false, people: 0, picks: nil}
				cands[s] = c
			}
			c.members = append(c.members, i)
			c.alive++
			c.subjects[g.episodes[i].SubjectURN]++
			if g.episodes[i].OnMCPServer() {
				c.servers[g.servers[i]]++
			}
		}
	}

	var out []Problem
	for {
		// People, servers and evidence only leave, so a candidate that fails never qualifies again.
		var best *candidate
		for s, c := range cands {
			if c.dirty {
				g.evaluate(c, w, taken)
			}
			if !c.qualifies {
				delete(cands, s)
				continue
			}
			if best == nil || rank(c.scope, c.people, best.scope, best.people) < 0 {
				best = c
			}
		}
		if best == nil {
			return out
		}

		delete(cands, best.scope)
		picked := best.picks
		for _, i := range picked {
			taken[i] = true
			for _, s := range g.scopes[i] {
				c := cands[s]
				if c == nil {
					continue
				}
				if best.scope.Kind == ScopeServer && s.Kind == ScopeService {
					// One outage is one problem: its service is not listed on the servers left.
					delete(cands, s)
					continue
				}
				c.alive--
				c.dirty = true
				if c.subjects[g.episodes[i].SubjectURN]--; c.subjects[g.episodes[i].SubjectURN] == 0 {
					delete(c.subjects, g.episodes[i].SubjectURN)
				}
				if g.episodes[i].OnMCPServer() {
					if c.servers[g.servers[i]]--; c.servers[g.servers[i]] == 0 {
						delete(c.servers, g.servers[i])
					}
				}
			}
		}
		otherApps := best.scope.Kind == ScopeAppVersion || g.otherAppsWorked(w.part, picked)
		out = append(out, g.problem(best.scope, w, picked, best.people, otherApps))
	}
}

// explain marks the follow-on failures of the refused renewals taken so far.
func (g grouper) explain(taken []bool) {
	bySubject := map[string][]int{}
	for c, e := range g.episodes {
		if taken[c] && renewalRefused(e) {
			bySubject[e.SubjectURN] = append(bySubject[e.SubjectURN], c)
		}
	}
	for i, e := range g.episodes {
		if !g.people[i] || taken[i] || !followOn(e) {
			continue
		}
		g.explained[i] = slices.ContainsFunc(bySubject[e.SubjectURN], func(c int) bool { return follows(g.episodes[c], e) })
	}
}

// waitingGateways are the server keys of gateways with a follow-on failure naming no member that a
// refused renewal among idx on one of the gateway's members may explain.
func (g grouper) waitingGateways(idx []int) map[string]bool {
	renewals := map[string][]int{}
	for _, c := range idx {
		if e := g.episodes[c]; renewalRefused(e) {
			renewals[e.SubjectURN] = append(renewals[e.SubjectURN], c)
		}
	}
	out := map[string]bool{}
	for _, i := range idx {
		e := g.episodes[i]
		if followOn(e) && slices.ContainsFunc(renewals[e.SubjectURN], func(c int) bool {
			return ServerOf(g.episodes[c]) != ServerOf(e) && follows(g.episodes[c], e)
		}) {
			out[g.servers[i]] = true
		}
	}
	return out
}

// renewalRefused reports a missing connection whose run includes the service refusing to renew the person's
// sign-in, and ends before the person next tried to sign in to the service.
func renewalRefused(e mcpconnectionattempts.FailingPerson) bool {
	return MissingConnection(e) && !e.ProviderRefusedAt.IsZero() && beforeSignInTried(e, e)
}

// beforeSignInTried reports that e's run ended before the person tried to sign in again after cause's refusal.
func beforeSignInTried(cause, e mcpconnectionattempts.FailingPerson) bool {
	return cause.SignInTriedAt.IsZero() || e.LastFailureAt.Before(cause.SignInTriedAt)
}

// RefusedRenewals are p's refused renewals when each of its episodes is one or follows one, else nil.
func RefusedRenewals(p Problem) []mcpconnectionattempts.FailingPerson {
	var out []mcpconnectionattempts.FailingPerson
	bySubject := map[string][]mcpconnectionattempts.FailingPerson{}
	for _, e := range p.Episodes {
		if renewalRefused(e) {
			out = append(out, e)
			bySubject[e.SubjectURN] = append(bySubject[e.SubjectURN], e)
		}
	}
	for _, e := range p.Episodes {
		if !renewalRefused(e) && (!followOn(e) || !slices.ContainsFunc(bySubject[e.SubjectURN], func(c mcpconnectionattempts.FailingPerson) bool { return follows(c, e) })) {
			return nil
		}
	}
	return out
}

// followOn reports a run whose latest failure a refused renewal leads to: the service connection
// needs renewing when the app renews its own sign-in or makes a request, or no usable connection
// was found for a request. An agent's approval finding none is not the person's connection.
func followOn(e mcpconnectionattempts.FailingPerson) bool {
	return mcpconnectionattempts.RenewalFollowOn(e.Step, e.Reason)
}

// follows reports that e, a follow-on failure, comes from the refused renewal cause: the same
// person on the same server, opened no earlier than the refusal and ended before the person next
// tried to sign in, on the refused service connection unless e names none. A follow-on at a gateway naming no member can be any member's, so a member's renewal counts.
func follows(cause, e mcpconnectionattempts.FailingPerson) bool {
	sameServer := ServerOf(e) == ServerOf(cause) || (e.GatewayID() != "" && e.MemberID == "" && e.GatewayID() == cause.GatewayID())
	sameConnection := e.ServiceClientID == "" || e.ServiceClientID == cause.ServiceClientID
	return e.SubjectURN == cause.SubjectURN && sameServer && sameConnection && !e.OpenedAt.Before(cause.ProviderRefusedAt) && beforeSignInTried(cause, e)
}

func (g grouper) aliveMembers(c *candidate, taken []bool) []int {
	out := make([]int, 0, c.alive)
	for _, i := range c.members {
		if !taken[i] {
			out = append(out, i)
		}
	}
	return out
}

// evaluate refreshes whether c qualifies from its episodes still in the pool.
func (g grouper) evaluate(c *candidate, w way, taken []bool) {
	c.dirty = false
	c.picks, c.people = g.aliveMembers(c, taken), len(c.subjects)
	switch c.scope.Kind {
	case ScopeService:
		if len(c.servers) < minServersPerService {
			c.people = 0
		}
	case ScopeAppVersion:
		c.picks = g.withEvidence(w.part, c.picks)
		c.people = g.countPeople(c.picks)
	case ScopeServer, ScopePerson:
	}
	// A group of only follow-on failures is counted with their refused renewals, so it takes nothing.
	c.qualifies = c.people >= minPeople && slices.ContainsFunc(c.picks, func(i int) bool { return !g.explained[i] })
}

func (g grouper) countPeople(idx []int) int {
	subjects := map[string]bool{}
	for _, i := range idx {
		subjects[g.episodes[i].SubjectURN] = true
	}
	return len(subjects)
}

// rank orders candidates: most people, then narrowest kind, then key.
func rank(a Scope, aPeople int, b Scope, bPeople int) int {
	return cmp.Or(
		cmp.Compare(bPeople, aPeople),
		cmp.Compare(kindRank[a.Kind], kindRank[b.Kind]),
		cmp.Compare(a.Key, b.Key),
	)
}

type personWay struct {
	subject string
	way     way
}

// longFailures makes the one-person problems from the people's episodes left.
func (g grouper) longFailures(taken []bool, now time.Time) []Problem {
	groups := map[personWay][]int{}
	for i, e := range g.episodes {
		if !g.people[i] || taken[i] || g.explained[i] || now.Sub(e.OpenedAt) < onePersonFor || MissingConnection(e) {
			continue
		}
		k := personWay{subject: e.SubjectURN, way: g.ways[i]}
		groups[k] = append(groups[k], i)
	}
	out := make([]Problem, 0, len(groups))
	for k, idx := range groups {
		out = append(out, g.problem(Scope{Kind: ScopePerson, Key: k.subject}, k.way, idx, 1, g.otherAppsWorked(k.way.part, idx)))
	}
	return out
}

func (g grouper) problem(scope Scope, w way, idx []int, people int, otherApps bool) Problem {
	eps := make([]mcpconnectionattempts.FailingPerson, 0, len(idx))
	for _, i := range idx {
		eps = append(eps, g.episodes[i])
	}
	slices.SortFunc(eps, compareEpisodes)

	// Sorted by OpenedAt, so the first opened earliest.
	p := Problem{
		ID:              problemID(g.organizationID, scope, w),
		OrganizationID:  g.organizationID,
		Rule:            ruleOf[scope.Kind],
		Scope:           scope,
		Part:            partOf(w, eps),
		WhoFixes:        w.who,
		Since:           eps[0].OpenedAt,
		SinceStart:      eps[0].Start,
		LastFailedAt:    eps[0].LastFailureAt,
		People:          people,
		Episodes:        eps,
		SharedApp:       sharedApp(eps),
		OtherAppsWorked: otherApps,
		OthersOnScope:   g.othersOn(scope, eps),
		RecordedSince:   time.Time{},
	}
	for _, e := range eps[1:] {
		if e.LastFailureAt.After(p.LastFailedAt) {
			p.LastFailedAt = e.LastFailureAt
		}
		p.SinceStart = p.SinceStart.Weaker(e.Start)
	}
	return p
}

// othersOn counts the people who could join scope in any way and are not among eps.
func (g grouper) othersOn(scope Scope, eps []mcpconnectionattempts.FailingPerson) int {
	if scope.Kind == ScopePerson {
		return 0
	}
	in := map[string]bool{}
	for _, e := range eps {
		in[e.SubjectURN] = true
	}
	others := 0
	for subject := range g.onScope[scope] {
		if !in[subject] {
			others++
		}
	}
	return others
}

// otherAppsWorked is whether withEvidence keeps any of idx.
func (g grouper) otherAppsWorked(part mcpconnectionattempts.Part, idx []int) bool {
	return len(g.withEvidence(part, idx)) > 0
}

// withEvidence keeps the episodes on connections where a named family none of idx failed with worked after idx's first failure there, and, when any is kept, the episodes on no MCP server.
func (g grouper) withEvidence(part mcpconnectionattempts.Part, idx []int) []int {
	families := map[string]bool{}
	first := map[servedKey]time.Time{}
	for _, i := range idx {
		e := g.episodes[i]
		families[e.ClientFamily] = true
		if !e.OnMCPServer() {
			continue
		}
		k := evidenceKey(e, part)
		if at, ok := first[k]; !ok || e.OpenedAt.Before(at) {
			first[k] = e.OpenedAt
		}
	}
	worked := map[servedKey]bool{}
	for k, since := range first {
		for family, w := range g.worked[k] {
			at := w.answered
			if part == mcpconnectionattempts.PartAppSignIn {
				at = w.served
			}
			if mcpconnectionattempts.NamedClient(family) && !families[family] && at.After(since) {
				worked[k] = true
				break
			}
		}
	}
	if len(worked) == 0 {
		return nil
	}
	var out []int
	for _, i := range idx {
		if e := g.episodes[i]; !e.OnMCPServer() || worked[evidenceKey(e, part)] {
			out = append(out, i)
		}
	}
	return out
}

// serviceOf is the episode's configured upstream, empty when its server has none.
func serviceOf(e mcpconnectionattempts.FailingPerson, upstreams map[string]Upstream) string {
	id := e.BackingServerID()
	u, ok := upstreams[id]
	if id == "" || !ok {
		return ""
	}
	if e.Part == mcpconnectionattempts.PartServiceSignIn && u.Issuer != "" {
		if issuer, err := issuerurl.Parse(u.Issuer); err == nil {
			return issuer.String()
		}
	}
	return urlHost(u.URL)
}

// urlHost is the lowercase host of a URL, without port, empty when it has none.
func urlHost(raw string) string {
	parsed, err := url.Parse(raw)
	if raw == "" || err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(parsed.Hostname()), ".")
}

func sharedApp(eps []mcpconnectionattempts.FailingPerson) App {
	first := eps[0]
	if !mcpconnectionattempts.NamedClient(first.ClientFamily) || first.ClientVersion == "" {
		return App{Family: "", Version: ""}
	}
	for _, e := range eps[1:] {
		if e.ClientFamily != first.ClientFamily || e.ClientVersion != first.ClientVersion {
			return App{Family: "", Version: ""}
		}
	}
	return App{Family: first.ClientFamily, Version: first.ClientVersion}
}

// SameAs reports whether q is p as another read grouped it: the same id from the same episodes and
// evidence, so everything a list shows of it agrees. People failing on its scope outside it may differ.
func (p Problem) SameAs(q Problem) bool {
	return p.ID == q.ID && p.People == q.People && p.OtherAppsWorked == q.OtherAppsWorked &&
		slices.EqualFunc(p.Episodes, q.Episodes, func(a, b mcpconnectionattempts.FailingPerson) bool { return compareEpisodes(a, b) == 0 })
}

func problemID(organizationID string, scope Scope, w way) string {
	parts := []string{organizationID, string(scope.Kind), scope.Key, string(w.part), string(w.who)}
	if w.stopped {
		parts = append(parts, "stopped")
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// compareEpisodes orders by every field, so episodes that differ have a fixed order.
func compareEpisodes(a, b mcpconnectionattempts.FailingPerson) int {
	return cmp.Or(
		a.OpenedAt.Compare(b.OpenedAt),
		cmp.Compare(a.Start, b.Start),
		cmp.Compare(a.SubjectURN, b.SubjectURN),
		cmp.Compare(a.ServerKind, b.ServerKind),
		cmp.Compare(a.ServerID, b.ServerID),
		cmp.Compare(a.MemberID, b.MemberID),
		cmp.Compare(a.AppKey, b.AppKey),
		cmp.Compare(a.Part, b.Part),
		cmp.Compare(a.ClientFamily, b.ClientFamily),
		cmp.Compare(a.ClientVersion, b.ClientVersion),
		cmp.Compare(a.Reason, b.Reason),
		cmp.Compare(a.OpeningReason, b.OpeningReason),
		cmp.Compare(a.Step, b.Step),
		cmp.Compare(a.ServiceClientID, b.ServiceClientID),
		a.ProviderRefusedAt.Compare(b.ProviderRefusedAt),
		cmp.Compare(a.ProviderRefusalReason, b.ProviderRefusalReason),
		a.SignInTriedAt.Compare(b.SignInTriedAt),
		cmp.Compare(a.ProviderHost, b.ProviderHost),
		a.LastFailureAt.Compare(b.LastFailureAt),
		a.LastWorkedAt.Compare(b.LastWorkedAt),
		cmp.Compare(a.Failures, b.Failures),
		cmp.Compare(a.ProjectID.String(), b.ProjectID.String()),
		a.ServerLastAnsweredAt.Compare(b.ServerLastAnsweredAt),
		a.LastAnsweredForPersonAt.Compare(b.LastAnsweredForPersonAt),
		slices.Compare(a.Issuers, b.Issuers),
		compareBool(a.Unrecorded, b.Unrecorded),
	)
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}
