package analytics

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	agentsRepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	hooksRepo "github.com/speakeasy-api/gram/server/internal/hooks/repo"
	"github.com/speakeasy-api/gram/server/internal/risk"
	riskRepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	signalquery "github.com/speakeasy-api/gram/server/internal/telemetry/analytics/signals"
)

// Engine is the query path without its transport, shared by the analytics
// RPC and the Platform MCP: the catalog bound to its loaders and the
// connection plans run on.
type Engine struct {
	catalog *Catalog
	ch      Querier
	db      *pgxpool.Pool
}

// NewEngine binds the default catalog's lookups to their loaders over db and
// the AI catalog, and runs plans on ch; a lookup without a loader is a
// programming error.
func NewEngine(db *pgxpool.Pool, ch Querier, aiCatalog *aivendors.Store) (*Engine, error) {
	catalog, err := Default.WithLoaders(map[string]LookupLoader{
		MCPServerDisplayNamesLookup: mcpServerDisplayNames(hooksRepo.New(db)),
		AgentNamesLookup:            agentNames(agentsRepo.New(db)),
		ProductFamiliesLookup:       productFamilies(aiCatalog),
		ProductVendorsLookup:        productVendors(aiCatalog),
		RiskPolicyNamesLookup:       riskPolicyNames(riskRepo.New(db)),
		RiskPolicySeveritiesLookup:  riskPolicySeverities(riskRepo.New(db)),
	})
	if err != nil {
		return nil, fmt.Errorf("bind catalog lookups: %w", err)
	}
	return &Engine{catalog: catalog, ch: ch, db: db}, nil
}

// Catalog is the contract the engine answers: what describe serves.
func (e *Engine) Catalog() *Catalog {
	return e.catalog
}

// QueryResult is a run query: the plan that answered it and its rows.
type QueryResult struct {
	Dataset string
	// Plan is a stable diagnostic identifier, not a table name.
	Plan    string
	Columns []Column
	Rows    []Row
	// SignalResult preserves the semantic companions for a signal measurement.
	SignalResult *SignalResult
}

// Query loads the lookups the request reads, compiles it and runs it. A
// request the compiler rejects comes back as an *Error.
func (e *Engine) Query(ctx context.Context, tenant Tenant, req Request) (*QueryResult, error) {
	if req.Dataset == signalquery.Dataset && e.catalog.signalMetrics {
		if req.SignalQuery == nil || req.Ungrouped || len(req.Measures)+len(req.Dimensions)+len(req.Filters)+len(req.OrderBy) > 0 {
			return nil, newError(ErrUnsatisfiable, req.Dataset, "signal_query", "", "signals requires signal_query instead of composed measures, dimensions or filters")
		}
		step := string(req.Grain)
		result, err := e.SignalQuery(ctx, tenant, Window{FromUnixNano: req.FromUnixNano, ToUnixNano: req.ToUnixNano}, step, *req.SignalQuery)
		if err != nil {
			return nil, err
		}
		return &QueryResult{Dataset: signalquery.Dataset, Plan: "signals.canonical_final", Columns: signalColumns(), Rows: result.Rows, SignalResult: result}, nil
	}
	if req.SignalQuery != nil {
		return nil, newError(ErrUnknownDataset, req.Dataset, "signal_query", "", "signal_query is only supported by the signals dataset")
	}
	lookups, err := e.catalog.LoadLookups(ctx, tenant, req.Dataset, req.Reads())
	if err != nil {
		return nil, fmt.Errorf("load the dataset's lookups: %w", err)
	}
	plan, err := Compile(e.catalog, tenant, lookups, req)
	if err != nil {
		return nil, fmt.Errorf("compile analytics query: %w", err)
	}
	rows, err := plan.Run(ctx, e.ch)
	if err != nil {
		return nil, fmt.Errorf("run analytics query: %w", err)
	}
	return &QueryResult{Dataset: plan.Dataset, Plan: plan.Name, Columns: plan.Columns, Rows: rows, SignalResult: nil}, nil
}

// signalColumns describes every time-series field, including outcome and
// definition companions that explain the measured population.
func signalColumns() []Column {
	columns := []Column{{Name: "time_bucket", Kind: ColumnTime}, {Name: "bucket_end", Kind: ColumnTime}, {Name: "latest_inserted_at", Kind: ColumnTime}}
	for _, name := range []string{"series_id", "partial", "observed", "definition_hashes", "classifier_models", "classifier_providers", "evaluated_models", "compiler_versions", "input_strategies"} {
		columns = append(columns, Column{Name: name, Kind: ColumnDimension})
	}
	for _, name := range []string{"observed_outcomes", "answered", "unmeasured", "matched_messages", "failed", "not_applicable", "draft", "evaluated_sessions", "matched_sessions", "definition_count", "unknown_measured_definitions", "unknown_measured_models", "probability_bins", "match_share", "session_breadth"} {
		columns = append(columns, Column{Name: name, Kind: ColumnMeasure})
	}
	return columns
}

// Values lists a dimension's values inside a window, most frequent first,
// read through its lookup like a query. Errors are as for Query.
func (e *Engine) Values(ctx context.Context, tenant Tenant, req ValuesRequest) ([]DimensionValue, error) {
	if req.Dataset == signalquery.Dataset && e.catalog.signalMetrics {
		return e.signalValues(ctx, tenant, req)
	}
	if req.SignalScope != nil || req.Attribute != "" {
		return nil, newError(ErrUnsatisfiable, req.Dataset, "signal_scope", "", "signal scope and attributes require dataset signals")
	}
	lookups, err := e.catalog.LoadLookups(ctx, tenant, req.Dataset, []string{req.Dimension})
	if err != nil {
		return nil, fmt.Errorf("load the dataset's lookups: %w", err)
	}
	plan, err := CompileValues(e.catalog, tenant, lookups, req)
	if err != nil {
		return nil, fmt.Errorf("compile dimension values query: %w", err)
	}
	values, err := plan.RunValues(ctx, e.ch)
	if err != nil {
		return nil, fmt.Errorf("list dimension values: %w", err)
	}
	return values, nil
}

// mcpServerDisplayNames loads a project's hook server-name overrides, raw
// name to display name, on every request so a query speaks the names the
// page shows now.
func mcpServerDisplayNames(hooks *hooksRepo.Queries) LookupLoader {
	return func(ctx context.Context, tenant Tenant) (map[string]string, error) {
		projectID, err := uuid.Parse(tenant.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("parse project id: %w", err)
		}
		overrides, err := hooks.ListHooksServerNameOverrides(ctx, projectID)
		if err != nil {
			return nil, fmt.Errorf("list hook server name overrides: %w", err)
		}
		names := make(map[string]string, len(overrides))
		for _, override := range overrides {
			names[override.RawServerName] = override.DisplayName
		}
		return names, nil
	}
}

// agentNames loads the organization's agents, id to name.
func agentNames(agents *agentsRepo.Queries) LookupLoader {
	return func(ctx context.Context, tenant Tenant) (map[string]string, error) {
		rows, err := agents.ListAgentNamesIncludingDeleted(ctx, tenant.OrganizationID)
		if err != nil {
			return nil, fmt.Errorf("list agent names: %w", err)
		}
		pairs := make(map[string]string, len(rows))
		for _, row := range rows {
			pairs[row.ID.String()] = row.Name
		}
		return uniqueAgentNames(pairs), nil
	}
}

// productVendors maps every product id the served AI catalog or the built-in
// list knows to its vendor; the catalog is global, so the tenant is unused.
func productVendors(aiCatalog *aivendors.Store) LookupLoader {
	return func(ctx context.Context, _ Tenant) (map[string]string, error) {
		return aiCatalog.SnapshotFor(ctx).VendorKeys(), nil
	}
}

// productFamilies maps the same product ids to their families.
func productFamilies(aiCatalog *aivendors.Store) LookupLoader {
	return func(ctx context.Context, _ Tenant) (map[string]string, error) {
		vendors := aiCatalog.SnapshotFor(ctx).VendorKeys()
		families := make(map[string]string, len(vendors))
		for id := range vendors {
			families[id] = aivendors.FamilyOf(id)
		}
		return families, nil
	}
}

// uniqueAgentNames suffixes a shared name with each agent's short id, so reads never merge two agents.
func uniqueAgentNames(names map[string]string) map[string]string {
	shared := make(map[string]int, len(names))
	for _, name := range names {
		shared[name]++
	}
	unique := make(map[string]string, len(names))
	for id, name := range names {
		if shared[name] > 1 {
			name = name + " (" + id[:min(len(id), 8)] + ")"
		}
		unique[id] = name
	}
	return unique
}

// riskPolicyNames loads the project's risk policies, deleted ones included,
// id to name.
func riskPolicyNames(policies *riskRepo.Queries) LookupLoader {
	return func(ctx context.Context, tenant Tenant) (map[string]string, error) {
		rows, err := riskPolicyRows(ctx, policies, tenant)
		if err != nil {
			return nil, err
		}
		return namesByPolicy(rows), nil
	}
}

// namesByPolicy maps each policy id to its name, a deleted one marked as such.
func namesByPolicy(rows []riskRepo.ListRiskPolicyAnalyticsLabelsRow) map[string]string {
	names := make(map[string]string, len(rows))
	for _, row := range rows {
		name := row.Name
		if row.Deleted {
			name += " (deleted)"
		}
		names[row.ID.String()] = name
	}
	return names
}

// riskPolicySeverities loads the project's risk policies, deleted ones
// included, as severitiesByKey.
func riskPolicySeverities(policies *riskRepo.Queries) LookupLoader {
	return func(ctx context.Context, tenant Tenant) (map[string]string, error) {
		rows, err := riskPolicyRows(ctx, policies, tenant)
		if err != nil {
			return nil, err
		}
		return severitiesByKey(rows), nil
	}
}

// severitiesByKey maps every riskSeverityKeyExpr key the project's findings
// can have to the band the finding reads as: its policy's, when the policy is
// live and scored, as on the Watchdog page, or else the category band the key
// carries. Findings without a policy key on the empty id.
func severitiesByKey(rows []riskRepo.ListRiskPolicyAnalyticsLabelsRow) map[string]string {
	bands := riskCategoryBands()
	severities := make(map[string]string, (len(rows)+1)*len(bands))
	for _, band := range bands {
		severities[":"+band] = band
	}
	for _, row := range rows {
		for _, band := range bands {
			severity := band
			if !row.Deleted && row.Score > 0 {
				severity = risk.FindingSeverity(row.Score, "")
			}
			severities[row.ID.String()+":"+band] = severity
		}
	}
	return severities
}

// riskCategoryBands are the bands categorySeverityExpr can read a category as.
func riskCategoryBands() []string {
	fallbacks, unknown := risk.CategoryFallbackSeverities()
	bands := []string{unknown}
	for _, band := range fallbacks {
		if !slices.Contains(bands, band) {
			bands = append(bands, band)
		}
	}
	return bands
}

func riskPolicyRows(ctx context.Context, policies *riskRepo.Queries, tenant Tenant) ([]riskRepo.ListRiskPolicyAnalyticsLabelsRow, error) {
	projectID, err := uuid.Parse(tenant.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("parse project id: %w", err)
	}
	rows, err := policies.ListRiskPolicyAnalyticsLabels(ctx, riskRepo.ListRiskPolicyAnalyticsLabelsParams{
		ProjectID:      projectID,
		OrganizationID: tenant.OrganizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("list risk policy labels: %w", err)
	}
	return rows, nil
}

// UnixNano is undefined outside the years 1678 to 2262, so a bound is checked
// against the int64 range before the conversion.
var (
	minUnixNanoTime = time.Unix(0, math.MinInt64)
	maxUnixNanoTime = time.Unix(0, math.MaxInt64)
)

func representable(t time.Time) bool {
	return !t.Before(minUnixNanoTime) && !t.After(maxUnixNanoTime)
}

// ParseWindow turns a request's RFC 3339 bounds into Unix nanoseconds; a
// bound that does not parse or lies outside that range is an *Error naming it.
func ParseWindow(from, to string) (fromUnixNano, toUnixNano int64, err error) {
	start, err := parseBound("from", from)
	if err != nil {
		return 0, 0, err
	}
	end, err := parseBound("to", to)
	if err != nil {
		return 0, 0, err
	}
	return start.UnixNano(), end.UnixNano(), nil
}

func parseBound(name, value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, newError(ErrInvalidTimeRange, "", name, value, name+" is not an RFC 3339 time")
	}
	if !representable(t) {
		return time.Time{}, newError(ErrInvalidTimeRange, "", name, value, name+" is outside the years 1678 to 2262")
	}
	return t, nil
}
