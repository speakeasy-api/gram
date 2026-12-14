// Package problemalerts logs the suspected connection problems listed now, for staff alerting.
//
// A run reads the suspected problems of every project with a recent failed connection,
// as the dashboard shows them at that moment, and logs one line per problem. It decides
// nothing about which problems are new: the alerting monitor groups lines by problem key
// and alerts when a key starts appearing. Customers see nothing.
package problemalerts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problemalerts/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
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

	// candidateLookback covers the failures a listed problem needs: one known in the last
	// day, from an attempt that started up to its live window before, rounded to buckets.
	candidateLookback = 26 * time.Hour

	// MaxProjects bounds the projects one run reads: enterprise first, then the latest failures.
	MaxProjects = 500

	// MaxCandidates bounds the projects with failures that a run looks up before choosing
	// MaxProjects, so eligibility and tier decide which are read.
	MaxCandidates = 20000

	// Budget bounds a run: projects not started by then are left out.
	Budget = 15 * time.Minute

	// CandidatesTimeout bounds finding the projects to read.
	CandidatesTimeout = time.Minute

	enterpriseTier = "enterprise"
	concurrency    = 4
	projectTimeout = 30 * time.Second
)

// Result counts what a run did.
type Result struct {
	// Candidates are the projects with a recent failure, up to MaxCandidates.
	Candidates int
	// Read are the projects whose problems were read.
	Read int
	// LogsOff are the projects skipped because their organization's logs are off.
	LogsOff int
	// Failed are the projects whose read failed.
	Failed int
	// LeftOut are the eligible projects not read: past MaxProjects or not started within Budget.
	LeftOut int
	// Truncated reports more projects with failures than MaxCandidates.
	Truncated bool
	// Reported are the problems logged.
	Reported int
}

// Sweeper reads and logs the listed suspected problems.
type Sweeper struct {
	logger      *slog.Logger
	ch          driver.Conn
	db          repo.DBTX
	logsEnabled func(context.Context, string) (bool, error)
}

func NewSweeper(logger *slog.Logger, ch driver.Conn, db repo.DBTX, logsEnabled func(context.Context, string) (bool, error)) *Sweeper {
	return &Sweeper{logger: logger.With(attr.SlogComponent("mcp_connection_problem_alerts")), ch: ch, db: db, logsEnabled: logsEnabled}
}

type candidate struct {
	organizationID string
	projectID      uuid.UUID
	accountType    string
	logsOnSince    time.Time
}

// Run logs every problem listed at now. A failed project does not stop the others, and
// a repeated run only logs the same problems again.
func (s *Sweeper) Run(ctx context.Context, now time.Time) (Result, error) {
	var res Result
	candidates, err := s.candidates(ctx, now, &res)
	if err != nil {
		s.logger.ErrorContext(ctx, FailedMessage, attr.SlogError(err))
		return res, err
	}

	budget, cancel := context.WithTimeout(ctx, Budget)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, concurrency)
	for i, c := range candidates {
		select {
		case slots <- struct{}{}:
		case <-budget.Done():
		}
		if budget.Err() != nil {
			mu.Lock()
			res.LeftOut += len(candidates) - i
			mu.Unlock()
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			reported, err := s.project(ctx, c, now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, mcpconnectionattempts.ErrLogsOff):
				res.LogsOff++
			case err != nil:
				res.Failed++
				s.logger.WarnContext(ctx, "read suspected problems for alerts", attr.SlogError(err), attr.SlogOrganizationID(c.organizationID), attr.SlogProjectID(c.projectID.String()))
			default:
				res.Read++
				res.Reported += reported
			}
		}()
	}
	wg.Wait()

	s.logger.InfoContext(ctx, SummaryMessage,
		attr.SlogConnectionProblemAlertsCandidates(res.Candidates),
		attr.SlogConnectionProblemAlertsRead(res.Read),
		attr.SlogConnectionProblemAlertsLogsOff(res.LogsOff),
		attr.SlogConnectionProblemAlertsFailed(res.Failed),
		attr.SlogConnectionProblemAlertsLeftOut(res.LeftOut),
		attr.SlogConnectionProblemAlertsTruncated(res.Truncated),
		attr.SlogConnectionProblemAlertsReported(res.Reported),
	)
	if res.Failed > 0 && res.Read == 0 {
		return res, fmt.Errorf("read suspected problems of %d projects: every read failed", res.Failed)
	}
	return res, nil
}

// project logs the problems the project lists at now.
func (s *Sweeper) project(ctx context.Context, c candidate, now time.Time) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, projectTimeout)
	defer cancel()
	g, err := problems.Read(ctx, s.ch, s.db, s.logsEnabled, problems.ReadScope{
		OrganizationID: c.organizationID, ProjectID: c.projectID, WholeOrganization: false,
		IssuerID: uuid.Nil, IssuerServerIDs: nil,
	}, c.logsOnSince, now)
	if err != nil {
		return 0, fmt.Errorf("read suspected problems: %w", err)
	}
	for _, p := range g.Problems {
		attrs := []any{
			attr.SlogOrganizationID(c.organizationID),
			attr.SlogProjectID(c.projectID.String()),
			attr.SlogOrganizationAccountType(c.accountType),
			attr.SlogConnectionProblemKey(Key(p)),
			attr.SlogConnectionProblemRule(string(p.Rule)),
			attr.SlogConnectionProblemScope(string(p.Scope.Kind)),
			attr.SlogConnectionProblemPart(string(p.Part)),
			attr.SlogConnectionWhoFixes(string(p.WhoFixes)),
			attr.SlogConnectionReason(latestReason(p)),
			attr.SlogConnectionProblemPeople(p.People),
		}
		if server := oneServer(p); server != "" {
			attrs = append(attrs, attr.SlogMcpServerID(server))
		}
		s.logger.InfoContext(ctx, Message, attrs...)
	}
	return len(g.Problems), nil
}

// Key identifies the problem across reads. A problem's id hashes its organization, scope
// and way of failing; a one-person problem's scope is the person, so it gets OnePersonKey.
func Key(p problems.Problem) string {
	if p.Scope.Kind == problems.ScopePerson {
		return OnePersonKey
	}
	return p.ID
}

// candidates are the projects to read: live, in an enabled organization with logs on,
// with a failed connection in the last day, enterprise first, then the latest failures.
func (s *Sweeper) candidates(ctx context.Context, now time.Time, res *Result) ([]candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, CandidatesTimeout)
	defer cancel()
	rows, err := s.ch.Query(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_execution_time": int(CandidatesTimeout / time.Second)})),
		`SELECT organization_id, project_id FROM mcp_connection_attempt_summaries
WHERE bucket >= toStartOfInterval(fromUnixTimestamp64Nano(?), INTERVAL 30 MINUTE, 'UTC') AND reason != ''
AND project_id != toUUID('00000000-0000-0000-0000-000000000000') AND NOT has(?, organization_id)
GROUP BY organization_id, project_id ORDER BY max(last_seen) DESC LIMIT ?`,
		now.Add(-candidateLookback).UnixNano(), mcpconnectionattempts.ExcludedOrganizations(), MaxCandidates+1)
	if err != nil {
		return nil, fmt.Errorf("list projects with failures: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return rows.Close() })
	type key struct {
		organizationID string
		projectID      uuid.UUID
	}
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.organizationID, &k.projectID); err != nil {
			return nil, fmt.Errorf("scan project with failures: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read projects with failures: %w", err)
	}
	res.Truncated = len(keys) > MaxCandidates
	keys = keys[:min(len(keys), MaxCandidates)]
	res.Candidates = len(keys)
	if len(keys) == 0 {
		return nil, nil
	}

	ids, orgs := make([]uuid.UUID, len(keys)), make([]string, len(keys))
	for i, k := range keys {
		ids[i], orgs[i] = k.projectID, k.organizationID
	}
	live, err := repo.New(s.db).ListLiveProjects(ctx, repo.ListLiveProjectsParams{LogsFeature: string(productfeatures.FeatureLogs), ProjectIds: ids, OrganizationIds: orgs})
	if err != nil {
		return nil, fmt.Errorf("list live projects: %w", err)
	}
	byID := make(map[uuid.UUID]repo.ListLiveProjectsRow, len(live))
	for _, row := range live {
		byID[row.ID] = row
	}
	out := make([]candidate, 0, len(keys))
	for _, k := range keys {
		// A project is read in the organization its attempts were recorded in, and only while it is that organization's.
		row, ok := byID[k.projectID]
		switch {
		case !ok || row.OrganizationID != k.organizationID:
			continue
		case !row.LogsOnSince.Valid:
			res.LogsOff++
			continue
		}
		out = append(out, candidate{organizationID: k.organizationID, projectID: k.projectID, accountType: row.GramAccountType, logsOnSince: row.LogsOnSince.Time})
	}
	slices.SortStableFunc(out, func(a, b candidate) int {
		return cmp.Compare(rank(a.accountType), rank(b.accountType))
	})
	if len(out) > MaxProjects {
		res.LeftOut = len(out) - MaxProjects
		out = out[:MaxProjects]
	}
	return out, nil
}

func rank(tier string) int {
	if tier == enterpriseTier {
		return 0
	}
	return 1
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

// oneServer is the MCP server every episode of the problem reached, empty when they reached several or none.
func oneServer(p problems.Problem) string {
	server := ""
	for _, e := range p.Episodes {
		id := e.BackingServerID()
		if id == "" || (server != "" && id != server) {
			return ""
		}
		server = id
	}
	return server
}
