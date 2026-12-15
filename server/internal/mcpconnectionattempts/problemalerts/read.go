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
	// candidateLookback covers the failures a listed problem needs: one known in the last
	// day, from an attempt that started up to its live window before, rounded to buckets.
	candidateLookback = 26 * time.Hour

	// MaxProjects bounds the projects one read covers: enterprise first, then the latest failures.
	MaxProjects = 500

	// MaxCandidates bounds the projects with failures that a read looks up before choosing
	// MaxProjects, so eligibility and tier decide which are read.
	MaxCandidates = 20000

	// CandidatesTimeout bounds finding the projects to read.
	CandidatesTimeout = time.Minute

	// EnterpriseTier is the account tier of enterprise organizations.
	EnterpriseTier = "enterprise"

	concurrency    = 4
	projectTimeout = 30 * time.Second
)

// Result counts what a read did.
type Result struct {
	// Candidates are the projects with a recent failure, up to MaxCandidates.
	Candidates int
	// Read are the projects whose problems were read.
	Read int
	// LogsOff are the projects skipped because their organization's logs are off.
	LogsOff int
	// Failed are the projects whose read failed.
	Failed int
	// LeftOut are the eligible projects not read: past MaxProjects, not started within the
	// scan's budget, or cut off when the caller's context ended.
	LeftOut int
	// Truncated reports more projects with failures than MaxCandidates.
	Truncated bool
	// Reported are the problems found.
	Reported int
}

// Scan picks the projects a read covers.
type Scan struct {
	// Tier keeps the organizations of one account tier; empty keeps every tier, enterprise first.
	Tier string
	// Budget bounds starting project reads, counted once the projects are found: projects not started by then are left out.
	Budget time.Duration
	// StartBy, when set, replaces Budget with a time: finding the projects counts against it too.
	StartBy time.Time
}

// Project is one project's problems listed at the read's time.
type Project struct {
	OrganizationID   string
	OrganizationSlug string
	ProjectID        uuid.UUID
	ProjectSlug      string
	AccountType      string
	Problems         []problems.Problem
	// Grouped is the read Problems came from.
	Grouped problems.Grouped
}

// Reader reads the listed suspected problems of the projects with recent failures.
type Reader struct {
	logger      *slog.Logger
	ch          driver.Conn
	db          repo.DBTX
	logsEnabled func(context.Context, string) (bool, error)
}

// NewReader reads with logger, which names the caller's component.
func NewReader(logger *slog.Logger, ch driver.Conn, db repo.DBTX, logsEnabled func(context.Context, string) (bool, error)) *Reader {
	return &Reader{logger: logger, ch: ch, db: db, logsEnabled: logsEnabled}
}

type candidate struct {
	organizationID   string
	organizationSlug string
	projectID        uuid.UUID
	projectSlug      string
	accountType      string
	logsOnSince      time.Time
}

// Read reads the problems listed at now in every project the scan picks, and calls found
// with each project read, concurrently. A failed project does not stop the others; a
// found error counts its project as failed. It fails only when no project can be picked.
func (r *Reader) Read(ctx context.Context, now time.Time, scan Scan, found func(context.Context, Project) error) (Result, error) {
	var res Result
	candidates, err := r.candidates(ctx, now, scan.Tier, &res)
	if err != nil {
		return res, err
	}
	startBy := scan.StartBy
	if startBy.IsZero() {
		startBy = time.Now().Add(scan.Budget)
	}
	budget, cancel := context.WithDeadline(ctx, startBy)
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
		wg.Go(func() {
			defer func() { <-slots }()
			reported, err := r.project(ctx, c, now, found)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, mcpconnectionattempts.ErrLogsOff):
				res.LogsOff++
			case err != nil && ctx.Err() != nil:
				res.LeftOut++
			case err != nil:
				res.Failed++
				r.logger.WarnContext(ctx, "read suspected problems of a project", attr.SlogError(err), attr.SlogOrganizationID(c.organizationID), attr.SlogProjectID(c.projectID.String()))
			default:
				res.Read++
				res.Reported += reported
			}
		})
	}
	wg.Wait()
	return res, nil
}

// project reads the problems the project lists at now and hands them to found.
func (r *Reader) project(ctx context.Context, c candidate, now time.Time, found func(context.Context, Project) error) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, projectTimeout)
	defer cancel()
	g, err := problems.Read(ctx, r.ch, r.db, r.logsEnabled, problems.ReadScope{
		OrganizationID: c.organizationID, ProjectID: c.projectID, WholeOrganization: false,
		IssuerID: uuid.Nil, IssuerServerIDs: nil,
	}, c.logsOnSince, now)
	if err != nil {
		return 0, fmt.Errorf("read suspected problems: %w", err)
	}
	if err := found(ctx, Project{OrganizationID: c.organizationID, OrganizationSlug: c.organizationSlug, ProjectID: c.projectID, ProjectSlug: c.projectSlug, AccountType: c.accountType, Problems: g.Problems, Grouped: g}); err != nil {
		return 0, err
	}
	return len(g.Problems), nil
}

// candidates are the projects to read: live, in an enabled organization of the tier with
// logs on, with a failed connection in the last day, enterprise first, then the latest failures.
func (r *Reader) candidates(ctx context.Context, now time.Time, tier string, res *Result) ([]candidate, error) {
	ctx, cancel := context.WithTimeout(ctx, CandidatesTimeout)
	defer cancel()
	rows, err := r.ch.Query(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{"max_execution_time": int(CandidatesTimeout / time.Second)})),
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
	live, err := repo.New(r.db).ListLiveProjects(ctx, repo.ListLiveProjectsParams{LogsFeature: string(productfeatures.FeatureLogs), ProjectIds: ids, OrganizationIds: orgs})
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
		case tier != "" && row.GramAccountType != tier:
			continue
		case !row.LogsOnSince.Valid:
			res.LogsOff++
			continue
		}
		out = append(out, candidate{organizationID: k.organizationID, organizationSlug: row.OrganizationSlug, projectID: k.projectID, projectSlug: row.ProjectSlug, accountType: row.GramAccountType, logsOnSince: row.LogsOnSince.Time})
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
	if tier == EnterpriseTier {
		return 0
	}
	return 1
}

// OneServer is the MCP server every episode of the problem reached, empty when they reached several or none.
func OneServer(p problems.Problem) string {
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
