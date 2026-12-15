package mcpconnectionhealth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/attemptlog"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
)

const (
	// defaultProblemsDeadline bounds one problems request, well under its reads' own caps.
	defaultProblemsDeadline = 30 * time.Second

	// maxProblems bounds the problems one list returns.
	maxProblems = 100

	// maxProblemPeople bounds the people listed on one problem.
	maxProblemPeople = 50

	// maxFilterValues is the most values one Connection Logs filter takes.
	maxFilterValues = 50

	// problemBucket and problemChartSpan shape the failed attempts chart.
	problemBucket    = 10 * time.Minute
	problemChartSpan = 24 * time.Hour

	// problemFromSlack reaches the start of the attempt that opened the problem: an attempt runs at most this long before it counts as unfinished.
	problemFromSlack = mcpconnectionattempts.AttemptLiveWindow

	// maxFolded bounds the apps and servers folded into one person's row.
	maxFolded = 5

	partSpeakeasy gen.SuspectedProblemPart = "speakeasy"
	partService   gen.SuspectedProblemPart = "service"
)

func partOf(p mcpconnectionattempts.Part) gen.SuspectedProblemPart {
	if p == mcpconnectionattempts.PartAppSignIn {
		return partSpeakeasy
	}
	return partService
}

// onPart reports whether the problem, or any of its runs, broke on the part.
func onPart(p problems.Problem, part gen.SuspectedProblemPart) bool {
	return partOf(p.Part) == part || slices.ContainsFunc(p.Episodes, func(e mcpconnectionattempts.FailingPerson) bool { return partOf(e.Part) == part })
}

// listed is the provider's problems as one request sees them.
type listed struct {
	loggingEnabled bool
	issuerID       uuid.UUID
	issuerServers  []string
	serverID       string
	problems       []problems.Problem
}

// readProblems groups the provider's failures in the project, then keeps those on serverID when set.
func (s *Service) readProblems(ctx context.Context, c caller, issuerID string, serverID *string, now time.Time) (listed, error) {
	var out listed
	if serverID != nil {
		parsed, err := uuid.Parse(*serverID)
		if err != nil {
			return out, oops.E(oops.CodeBadRequest, err, "invalid server id").LogWarn(ctx, s.logger)
		}
		out.serverID = parsed.String()
	}
	issuer, err := s.provider(ctx, c, issuerID)
	if err != nil {
		return out, err
	}
	if out.loggingEnabled, err = s.loggingOn(ctx, c); err != nil || !out.loggingEnabled {
		return out, err
	}
	// A problem names other people.
	if c.ownSubjects != nil {
		return out, nil
	}
	out.issuerID = issuer.ID
	if out.issuerServers, err = s.issuerServerIDs(ctx, c, issuer.ID); err != nil {
		return out, err
	}
	recordedSince, err := s.logsOnSince(ctx, c.organizationID)
	if err != nil {
		return out, err
	}
	all, err := s.groupProblems(ctx, problems.ReadScope{
		OrganizationID: c.organizationID, ProjectID: c.projectID, WholeOrganization: false,
		IssuerID: out.issuerID, IssuerServerIDs: out.issuerServers,
	}, recordedSince, now)
	switch {
	case errors.Is(err, mcpconnectionattempts.ErrLogsOff):
		out.loggingEnabled = false
		return out, nil
	case err != nil:
		return out, err
	}
	for _, p := range c.shownProblems(all.Problems) {
		if out.serverID == "" || peopleOn(p, out.serverID) > 0 {
			out.problems = append(out.problems, p)
		}
	}
	return out, nil
}

// groupProblems reads the scope's suspected problems counted from recordedSince, or mcpconnectionattempts.ErrLogsOff.
func (s *Service) groupProblems(ctx context.Context, scope problems.ReadScope, recordedSince, now time.Time) (problems.Grouped, error) {
	all, err := problems.Read(ctx, s.ch, s.db, s.logsEnabled, scope, recordedSince, now)
	switch {
	case errors.Is(err, mcpconnectionattempts.ErrLogsOff):
		return all, err //nolint:wrapcheck // the callers' sentinel
	case err != nil:
		return all, s.unexpected(ctx, err, "read suspected problems")
	}
	return all, nil
}

// logsOnSince is when the organization's logs were last turned on, zero when no row says so; nothing is recorded while they are off.
func (s *Service) logsOnSince(ctx context.Context, organizationID string) (time.Time, error) {
	at, err := repo.New(s.db).GetLogsOnSince(ctx, repo.GetLogsOnSinceParams{OrganizationID: organizationID, FeatureName: string(productfeatures.FeatureLogs)})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, nil
	case err != nil:
		return time.Time{}, s.unexpected(ctx, err, "read when logs were turned on")
	}
	return at.Time, nil
}

const problemsUnavailable = "suspected problems took too long to read, try again in a minute"

type problemsRequestKey struct{}

// problemsContext bounds a suspected problems request and marks it, so its timeouts and read limits are answered by answerProblems.
func (s *Service) problemsContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, s.problemsDeadline)
	return context.WithValue(ctx, problemsRequestKey{}, true), cancel
}

// unexpected logs an unexpected failure. In a suspected problems request a timeout or a read over its limits is left unlogged for answerProblems.
func (s *Service) unexpected(ctx context.Context, err error, message string) error {
	if ctx.Value(problemsRequestKey{}) != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, mcpconnectionattempts.ErrReadTooLarge)) {
		return fmt.Errorf("%s: %w", message, err)
	}
	return oops.E(oops.CodeUnexpected, err, "%s", message).LogError(ctx, s.logger)
}

// answerProblems turns a suspected problems failure past the budget, or a read over its limits,
// into temporarily unavailable with one warning. Refusals, and unavailable answers, keep their code.
func (s *Service) answerProblems(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var shareable *oops.ShareableError
	if errors.As(err, &shareable) && slices.Contains([]oops.Code{oops.CodeUnauthorized, oops.CodeForbidden, oops.CodeNotFound, oops.CodeBadRequest, oops.CodeUnavailable}, shareable.Code) {
		return err
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, mcpconnectionattempts.ErrReadTooLarge) {
		return oops.E(oops.CodeUnavailable, err, problemsUnavailable).LogWarn(ctx, s.logger)
	}
	return err
}

// peopleOn counts the problem's people failing on a server, gateway member or toolset.
func peopleOn(p problems.Problem, serverID string) int {
	people := map[string]bool{}
	for _, e := range p.Episodes {
		if e.ServerID == serverID || e.MemberID == serverID {
			people[e.SubjectURN] = true
		}
	}
	return len(people)
}

func (s *Service) ListSuspectedProblems(ctx context.Context, payload *gen.ListSuspectedProblemsPayload) (res *gen.ListSuspectedProblemsResult, err error) {
	ctx, cancel := s.problemsContext(ctx)
	defer cancel()
	defer func() { err = s.answerProblems(ctx, err) }()
	c, err := s.beginLogs(ctx, nil)
	if err != nil {
		return nil, err
	}
	l, err := s.readProblems(ctx, c, payload.UserSessionIssuerID, payload.ServerID, s.now())
	if err != nil {
		return nil, err
	}
	result := &gen.ListSuspectedProblemsResult{LoggingEnabled: l.loggingEnabled, ViewerScope: c.viewerScope(), PeopleHidden: c.peopleHiddenField(), Problems: []*gen.SuspectedProblem{}, ProblemsTotal: 0}
	if payload.Part != nil {
		l.problems = slices.DeleteFunc(l.problems, func(p problems.Problem) bool { return !onPart(p, *payload.Part) })
	}
	l.problems, result.ProblemsTotal = capProblems(l.problems, maxProblems)
	if len(l.problems) == 0 {
		return result, nil
	}
	ids := newCollector()
	for _, p := range l.problems {
		listedIDs(ids, p)
	}
	n, err := resolve(ctx, s.db, c, ids)
	if err != nil {
		return nil, s.unexpected(ctx, err, "load names")
	}
	for _, p := range l.problems {
		view, _ := problemView(n, p, l.serverID)
		result.Problems = append(result.Problems, view)
	}
	return result, nil
}

func (s *Service) GetSuspectedProblem(ctx context.Context, payload *gen.GetSuspectedProblemPayload) (*gen.GetSuspectedProblemResult, error) {
	return s.suspectedProblem(ctx, payload, false)
}

// GetSignInSuspectedProblem is GetSuspectedProblem for the Platform MCP: each
// person carries their email, which the caller masks.
func (s *Service) GetSignInSuspectedProblem(ctx context.Context, payload *gen.GetSuspectedProblemPayload) (*gen.GetSuspectedProblemResult, error) {
	return s.suspectedProblem(ctx, payload, true)
}

func (s *Service) suspectedProblem(ctx context.Context, payload *gen.GetSuspectedProblemPayload, forPlatform bool) (res *gen.GetSuspectedProblemResult, err error) {
	ctx, cancel := s.problemsContext(ctx)
	defer cancel()
	defer func() { err = s.answerProblems(ctx, err) }()
	c, err := s.beginLogs(ctx, nil)
	if err != nil {
		return nil, err
	}
	if forPlatform {
		if err := c.refuseHidden(); err != nil {
			return nil, err
		}
	}
	now := s.now()
	l, err := s.readProblems(ctx, c, payload.UserSessionIssuerID, payload.ServerID, now)
	if err != nil {
		return nil, err
	}
	result := &gen.GetSuspectedProblemResult{LoggingEnabled: l.loggingEnabled, ViewerScope: c.viewerScope(), PeopleHidden: c.peopleHiddenField(), Found: false, Problem: nil}
	// While people are hidden, a problem about one person is found only by its opaque id.
	i := slices.IndexFunc(l.problems, func(p problems.Problem) bool { return c.problemID(p) == payload.ID })
	if i < 0 {
		return result, nil
	}
	detail, err := s.problemDetail(ctx, c, l.problems[i], l.issuerID, l.issuerServers, l.serverID, now, forPlatform)
	if err != nil {
		return nil, err
	}
	result.Found, result.Problem = true, detail
	return result, nil
}

// problemDetail is one problem with its people, servers, reasons and chart, read in
// the issuer's scope, or the project's when issuerID is nil. forPlatform is the
// Platform MCP's projection: each person keeps their email, for the caller to mask,
// and the reasons are the ones the episodes recorded rather than the dashboard's recount.
func (s *Service) problemDetail(ctx context.Context, c caller, p problems.Problem, issuerID uuid.UUID, issuerServers []string, listedServer string, now time.Time, forPlatform bool) (*gen.SuspectedProblemDetail, error) {
	rows := detailRowsOf(p)
	ids := newCollector()
	listedIDs(ids, p)
	rows.collect(ids)
	n, err := resolve(ctx, s.db, c, ids)
	if err != nil {
		return nil, s.unexpected(ctx, err, "load names")
	}
	view, widened := problemView(n, p, listedServer)
	var reasons []attemptlog.FacetValue
	var buckets []attemptlog.TimeCount
	if forPlatform {
		// The Platform MCP reports the reasons the grouped episodes recorded, not a recount.
		reasons, widened = episodeReasons(p), false
	} else if reasons, buckets, err = s.recount(ctx, c, p, issuerID, issuerServers, now); err != nil {
		return nil, err
	}
	detail := detailView(n, p, view, widened, rows, reasons, buckets, now)
	if detail.ServerCount, detail.ServerLink, err = s.problemServer(ctx, c, p); err != nil {
		return nil, err
	}
	if forPlatform {
		for i, row := range rows.people {
			detail.People[i].Person = n.person(row.subject, true)
		}
	}
	return detail, nil
}

// recount is the dashboard's tally of the problem's attempts by reason and over time.
// It counts by the problem's own filters, people included, whatever the caller is shown.
func (s *Service) recount(ctx context.Context, c caller, p problems.Problem, issuerID uuid.UUID, issuerServers []string, now time.Time) ([]attemptlog.FacetValue, []attemptlog.TimeCount, error) {
	own, _ := problemFilters(p)
	filters := filtersOf(&gen.ConnectionAttemptFilters{
		Outcomes:    own.Outcomes,
		Steps:       nil,
		ServerIds:   own.ServerIds,
		MemberIds:   nil,
		People:      own.People,
		Networks:    nil,
		Apps:        nil,
		AppVersions: own.AppVersions,
		Reasons:     own.Reasons,
		Services:    nil,
	})
	from := problemFrom(p)
	scope := attemptlog.Scope{
		OrganizationID:  c.organizationID,
		ProjectID:       c.projectID,
		IssuerID:        issuerID,
		IssuerServerIDs: issuerServers,
		ServerID:        "",
		AttemptID:       uuid.Nil,
		From:            from,
		To:              now,
		OwnSubjects:     nil,
	}
	// A filter that names no server would count the same people's failures on removed gateways,
	// with or without an open episode, so every removed gateway in the project is left out. The
	// ids travel as an external table, so the recount's query text does not grow with them.
	if len(filters.ServerIDs) == 0 {
		removed, err := repo.New(s.db).ListRemovedGatewaysInProject(ctx, repo.ListRemovedGatewaysInProjectParams{ProjectID: c.projectID, OrganizationID: c.organizationID})
		if err != nil {
			return nil, nil, s.unexpected(ctx, err, "list removed gateways")
		}
		for _, id := range removed {
			filters.ExcludeServerIDs = append(filters.ExcludeServerIDs, id.String())
		}
	}
	chart := scope
	chart.From = later(from, now.Add(-problemChartSpan))
	var reasons []attemptlog.FacetValue
	var buckets []attemptlog.TimeCount
	eg, egctx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		var err error
		if reasons, err = attemptlog.CountByReason(egctx, s.ch, scope, filters, now); err != nil {
			return fmt.Errorf("count by reason: %w", err)
		}
		return nil
	})
	eg.Go(func() error {
		var err error
		if buckets, err = attemptlog.CountOver(egctx, s.ch, chart, filters, problemBucket, now); err != nil {
			return fmt.Errorf("count over time: %w", err)
		}
		return nil
	})
	if err := eg.Wait(); err != nil {
		return nil, nil, s.unexpected(ctx, err, "count suspected problem attempts")
	}

	return reasons, buckets, nil
}

// episodeReasons are the distinct opening and latest reasons the problem's episodes recorded, in the order first seen.
func episodeReasons(p problems.Problem) []attemptlog.FacetValue {
	var out []attemptlog.FacetValue
	seen := map[string]bool{}
	for _, e := range p.Episodes {
		for _, reason := range []string{e.OpeningReason, e.Reason} {
			if reason != "" && !seen[reason] {
				seen[reason] = true
				out = append(out, attemptlog.FacetValue{Value: reason, Attempts: 0})
			}
		}
	}
	return out
}

// problemServer counts the servers the problem's failures reached, nil when one reached none, and links
// the one MCP server when there is exactly one, it is live and the caller may open its page.
func (s *Service) problemServer(ctx context.Context, c caller, p problems.Problem) (*int64, *gen.SuspectedProblemServerPage, error) {
	servers := map[string]string{}
	for _, e := range p.Episodes {
		if !e.OnMCPServer() {
			return nil, nil, nil
		}
		servers[problems.ServerOf(e)] = e.BackingServerID()
	}
	count := int64(len(servers))
	if count != 1 {
		return &count, nil, nil
	}
	var backing string
	for _, id := range servers {
		backing = id
	}
	id, err := uuid.Parse(backing)
	if err != nil {
		return &count, nil, nil
	}
	row, err := repo.New(s.db).GetLiveServerPage(ctx, repo.GetLiveServerPageParams{ProjectID: c.projectID, ID: id})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return &count, nil, nil
	case err != nil:
		return nil, nil, s.unexpected(ctx, err, "load the problem's MCP server")
	}
	project := authz.ProjectIDOf(c.projectID)
	decision, err := s.authz.Decide(authz.WithoutChallenges(ctx), authz.Project(project).Read(), authz.MCPServer(authz.MCPServerIDOf(row.GrantID), project).Read())
	if err != nil {
		return nil, nil, fmt.Errorf("check the problem's MCP server: %w", err)
	}
	if !decision.AllAllowed {
		return &count, nil, nil
	}
	return &count, &gen.SuspectedProblemServerPage{ID: row.ID.String(), Slug: conv.FromPGText[string](row.Slug), Name: conv.PtrEmpty(row.Name)}, nil
}

// capProblems lists what each person fixes last, keeps the first limit and counts them all.
func capProblems(ps []problems.Problem, limit int) ([]problems.Problem, int64) {
	slices.SortStableFunc(ps, func(a, b problems.Problem) int {
		return cmp.Compare(personFixes(a), personFixes(b))
	})
	return ps[:min(len(ps), limit)], int64(len(ps))
}

func personFixes(p problems.Problem) int {
	if p.WhoFixes == mcpconnectionattempts.WhoPerson {
		return 1
	}
	return 0
}

// whoFixesOf is the API's name for who fixes a problem.
func whoFixesOf(w mcpconnectionattempts.WhoFixes) gen.SuspectedProblemWhoFixes {
	if w == mcpconnectionattempts.WhoNobody {
		return "unknown"
	}
	return gen.SuspectedProblemWhoFixes(w)
}

// problemFrom is where the problem's attempts are counted from: the opening attempt's start, never before logs were last turned on.
func problemFrom(p problems.Problem) time.Time {
	return later(p.Since.Add(-problemFromSlack), p.RecordedSince)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// listedIDs collects what a listed problem names: its scope, and the first servers its fact names.
func listedIDs(ids *collector, p problems.Problem) {
	switch p.Scope.Kind {
	case problems.ScopePerson:
		ids.subject(p.Scope.Key)
	case problems.ScopeServer:
		_, rest, found := strings.Cut(p.Scope.Key, ":")
		if !found {
			rest = p.Scope.Key
		}
		id, _, _ := strings.Cut(rest, ":")
		ids.server(id)
	case problems.ScopeService, problems.ScopeAppVersion:
	}
	for _, e := range namedPlaces(p) {
		ids.server(e.ServerID)
		ids.server(e.MemberID)
	}
}

// problemView is the listed problem, and whether its filters had to leave a list out.
func problemView(n names, p problems.Problem, serverID string) (*gen.SuspectedProblem, bool) {
	scope := &gen.SuspectedProblemScope{Kind: string(p.Scope.Kind), ID: p.Scope.Key, Name: scopeName(n, p)}
	filters, widened := problemFilters(p)
	if n.hidden != nil {
		if p.Scope.Kind == problems.ScopePerson {
			scope.ID = ""
			if person := n.person(p.Scope.Key, false); person != nil {
				scope.ID = person.SubjectUrn
			}
		}
		filters.People, filters.Networks = nil, nil
	}
	view := &gen.SuspectedProblem{
		ID:                  n.problemID(p),
		Rule:                gen.SuspectedProblemRule(p.Rule),
		Part:                partOf(p.Part),
		WhoFixes:            new(whoFixesOf(p.WhoFixes)),
		Scope:               scope,
		Since:               formatTime(p.Since),
		SinceStart:          new(gen.SuspectedProblemStart(cmp.Or(p.SinceStart, mcpconnectionattempts.StartFirstFailure))),
		LastFailedAt:        formatTime(p.LastFailedAt),
		PeopleCount:         int64(p.People),
		PeopleOnServerCount: nil,
		Headline:            headline(n, p, scope.Name),
		Fact:                fact(n, p, false),
		Filters:             filters,
	}
	if serverID != "" {
		view.PeopleOnServerCount = new(int64(peopleOn(p, serverID)))
	}
	return view, widened
}

// scopeName is what the problem is about as the pages name it.
func scopeName(n names, p problems.Problem) string {
	key := p.Scope.Key
	switch p.Scope.Kind {
	case problems.ScopeServer:
		if name := serverKeyName(n, key); name != "" {
			return name
		}
		return "an MCP server"
	case problems.ScopeService:
		return hostOf(key)
	case problems.ScopeAppVersion:
		family, version, _ := strings.Cut(key, "@")
		return attemptlog.AppName(family) + " " + version
	case problems.ScopePerson:
		if n.hidden != nil {
			return "One person"
		}
		if person := n.person(key, false); person != nil && person.Name != nil {
			return *person.Name
		}
		return "Someone"
	}
	return key
}

// serverKeyName names a server scope key: an mcp_servers id, else kind:id[:member].
func serverKeyName(n names, key string) string {
	if _, err := uuid.Parse(key); err == nil {
		return conv.PtrValOr(n.serverName(key), "")
	}
	kind, rest, _ := strings.Cut(key, ":")
	id, _, _ := strings.Cut(rest, ":")
	if row, ok := n.lookup(id, serverKinds[kind]); ok {
		return row.Name
	}
	return ""
}

// episodeServerName names where an episode failed, empty when unknown.
func episodeServerName(n names, e mcpconnectionattempts.FailingPerson) string {
	if e.MemberID != "" {
		if name := n.serverName(e.MemberID); name != nil {
			return *name
		}
	}
	if row, ok := n.lookup(e.ServerID, serverKinds[e.ServerKind]); ok {
		return row.Name
	}
	return ""
}

// capSet keeps up to maxFilterValues distinct values and notes when there were more.
type capSet struct {
	values map[string]struct{}
	over   bool
}

func newCapSet() capSet { return capSet{values: map[string]struct{}{}, over: false} }

func (c *capSet) add(v string) {
	if v == "" || c.over {
		return
	}
	if _, ok := c.values[v]; ok {
		return
	}
	if len(c.values) == maxFilterValues {
		c.over, c.values = true, nil
		return
	}
	c.values[v] = struct{}{}
}

// list is the sorted values, nil when there were none or too many.
func (c *capSet) list() []string {
	if c.over || len(c.values) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(c.values))
}

// problemFilters are the Connection Logs filters for the problem's failed attempts, and
// whether a list over the filter's cap was left out, which widens the match.
func problemFilters(p problems.Problem) (*gen.SuspectedProblemFilters, bool) {
	servers, people, reasons := newCapSet(), newCapSet(), newCapSet()
	allOnServer := true
	for _, e := range p.Episodes {
		if e.ServerID == "" {
			allOnServer = false
		}
		servers.add(e.ServerID)
		people.add(e.SubjectURN)
		reasons.add(e.OpeningReason)
		reasons.add(e.Reason)
	}
	out := &gen.SuspectedProblemFilters{
		From:        formatTime(problemFrom(p)),
		Outcomes:    []gen.ConnectionOutcome{gen.ConnectionOutcome(attemptlog.OutcomeFailed)},
		Steps:       nil,
		ServerIds:   nil,
		MemberIds:   nil,
		People:      people.list(),
		Networks:    nil,
		Apps:        nil,
		AppVersions: nil,
		Reasons:     reasons.list(),
		Services:    nil,
	}
	if allOnServer {
		out.ServerIds = servers.list()
	}
	if p.Rule == problems.RuleSameAppVersion {
		out.AppVersions = []string{p.Scope.Key}
	}
	return out, !allOnServer || servers.over || people.over || reasons.over
}

type serverKey struct{ kind, id, member string }

type appKey struct{ family, version, key string }

// personRow is one person's episodes folded together, before names.
type personRow struct {
	subject      string
	first        time.Time
	firstStart   mcpconnectionattempts.Start
	attempts     uint64
	apps         []appKey
	appsTotal    int
	servers      []serverKey
	serversTotal int
}

// detailRows are the detail's people and servers, capped, before names.
type detailRows struct {
	people       []*personRow
	servers      []serverKey
	attempts     map[serverKey]uint64
	serversTotal int
}

func detailRowsOf(p problems.Problem) detailRows {
	out := detailRows{people: nil, servers: nil, attempts: map[serverKey]uint64{}, serversTotal: 0}
	bySubject := map[string]*personRow{}
	seenApp, seenPlace := map[string]bool{}, map[string]bool{}
	// Episodes are sorted by when they opened, so a person's first episode is their earliest failure.
	for _, e := range p.Episodes {
		k := serverKey{e.ServerKind, e.ServerID, e.MemberID}
		if e.OnMCPServer() {
			out.attempts[k] += e.Failures
		}
		row := bySubject[e.SubjectURN]
		if row == nil {
			if len(out.people) == maxProblemPeople {
				continue
			}
			row = &personRow{subject: e.SubjectURN, first: e.OpenedAt, firstStart: e.Start, attempts: 0, apps: nil, appsTotal: 0, servers: nil, serversTotal: 0}
			bySubject[e.SubjectURN] = row
			out.people = append(out.people, row)
		}
		row.attempts += e.Failures
		row.firstStart = row.firstStart.Weaker(e.Start)
		// A server or service run keeps one key for every app, so fold each app it saw.
		for _, a := range e.Apps {
			if app := e.SubjectURN + "|" + a.Family + "|" + a.Version + "|" + a.Key; !seenApp[app] {
				seenApp[app] = true
				row.appsTotal++
				if len(row.apps) < maxFolded {
					row.apps = append(row.apps, appKey{a.Family, a.Version, a.Key})
				}
			}
		}
		// A run keeps at most MaxEpisodeApps apps, so its own total is a floor.
		row.appsTotal = max(row.appsTotal, e.AppsTotal)
		if place := e.SubjectURN + "|" + k.kind + "|" + k.id + "|" + k.member; e.OnMCPServer() && !seenPlace[place] {
			seenPlace[place] = true
			row.serversTotal++
			if len(row.servers) < maxFolded {
				row.servers = append(row.servers, k)
			}
		}
	}
	all := slices.SortedFunc(maps.Keys(out.attempts), func(a, b serverKey) int {
		return cmp.Or(cmp.Compare(out.attempts[b], out.attempts[a]), cmp.Compare(a.id, b.id), cmp.Compare(a.member, b.member))
	})
	out.serversTotal = len(all)
	out.servers = all[:min(len(all), maxProblemPeople)]
	return out
}

// collect adds the ids the rows name.
func (r detailRows) collect(ids *collector) {
	for _, row := range r.people {
		ids.subject(row.subject)
		for _, k := range row.servers {
			ids.server(k.id)
			ids.server(k.member)
		}
	}
	for _, k := range r.servers {
		ids.server(k.id)
		ids.server(k.member)
	}
}

func detailView(n names, p problems.Problem, view *gen.SuspectedProblem, widened bool, rows detailRows, reasons []attemptlog.FacetValue, buckets []attemptlog.TimeCount, asOf time.Time) *gen.SuspectedProblemDetail {
	d := &gen.SuspectedProblemDetail{
		Source:                 nil,
		FailedPer10Minutes:     make([]*gen.SuspectedProblemBucket, len(buckets)),
		LastConnectedAt:        nil,
		OtherFailuresOnService: int64(p.OthersOnScope),
		Messages:               make([]*gen.SuspectedProblemMessage, len(reasons)),
		People:                 make([]*gen.SuspectedProblemPerson, 0, len(rows.people)),
		PeopleTotal:            int64(p.People),
		Servers:                []*gen.SuspectedProblemServer{},
		ServersTotal:           int64(rows.serversTotal),
		AsOf:                   formatTime(asOf),
		CountsWidened:          widened,
		StoppedConnections:     stoppedConnections(p),
		ServerCount:            nil,
		ServerLink:             nil,
		ID:                     view.ID,
		Rule:                   view.Rule,
		Part:                   view.Part,
		WhoFixes:               view.WhoFixes,
		Scope:                  view.Scope,
		Since:                  view.Since,
		SinceStart:             view.SinceStart,
		LastFailedAt:           view.LastFailedAt,
		PeopleCount:            view.PeopleCount,
		PeopleOnServerCount:    view.PeopleOnServerCount,
		Headline:               view.Headline,
		Fact:                   view.Fact,
		Filters:                view.Filters,
	}
	for i, b := range buckets {
		d.FailedPer10Minutes[i] = &gen.SuspectedProblemBucket{Start: formatTime(b.Start), Attempts: count(b.Attempts)}
	}
	for i, v := range reasons {
		meaning, _ := mcpconnectionattempts.MeaningOf(v.Value)
		d.Messages[i] = &gen.SuspectedProblemMessage{
			Reason:       v.Value,
			Message:      meaning.WhatHappened,
			AdminMessage: conv.PtrEmpty(meaning.WhatHappenedForAdmin),
			Attempts:     count(v.Attempts),
		}
	}

	var lastWorked time.Time
	var sources []attemptlog.Source
	for _, e := range p.Episodes {
		lastWorked = later(lastWorked, e.LastWorkedAt)
		if source := attemptlog.SourceOf(e.Reason, attemptlog.OutcomeFailed, ""); !slices.Contains(sources, source) {
			sources = append(sources, source)
		}
	}
	if !lastWorked.IsZero() {
		d.LastConnectedAt = new(formatTime(lastWorked))
	}
	if len(sources) == 1 && sources[0] != "" {
		d.Source = new(gen.ConnectionFailureSource(sources[0]))
	}

	for _, row := range rows.people {
		person := &gen.SuspectedProblemPerson{
			Person: n.person(row.subject, false), Apps: make([]*gen.ConnectionApp, len(row.apps)), AppsTotal: int64(row.appsTotal),
			Servers: []*gen.SuspectedProblemPlace{}, ServersTotal: int64(row.serversTotal),
			Attempts: count(row.attempts), FirstFailedAt: formatTime(row.first),
			FirstFailedStart: new(gen.SuspectedProblemStart(cmp.Or(row.firstStart, mcpconnectionattempts.StartFirstFailure))),
		}
		for i, a := range row.apps {
			person.Apps[i] = appView(a.family, a.version, a.key)
		}
		for _, k := range row.servers {
			if server := n.server(k.id, k.kind); server != nil {
				person.Servers = append(person.Servers, &gen.SuspectedProblemPlace{Server: server, Member: n.member(k.member)})
			}
		}
		d.People = append(d.People, person)
	}
	for _, k := range rows.servers {
		if server := n.server(k.id, k.kind); server != nil {
			d.Servers = append(d.Servers, &gen.SuspectedProblemServer{Server: server, Member: n.member(k.member), Attempts: count(rows.attempts[k])})
		}
	}
	return d
}
