//nolint:exhaustruct_v5 // Diagnostic projections intentionally omit documented optional fields.
package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

const (
	SensitiveDiagnosticsConnectionLimitName   = "platform-mcp-sensitive-diagnostics-connection"
	SensitiveDiagnosticsOrganizationLimitName = "platform-mcp-sensitive-diagnostics-organization"
	DrilldownRowsLimitName                    = "platform-mcp-drilldown-rows"
	DrilldownMetricQueriesLimitName           = "platform-mcp-drilldown-metric-queries"
)

const (
	// maxDrilldownTools bounds the per-tool event breakdown.
	maxDrilldownTools = 25
	// maxTraceReferences bounds one page of correlation references.
	maxTraceReferences = 20
	// maxTraceTraversal bounds how many occurrences one investigation may page
	// through in total. A page cap alone bounds a single response; without a
	// traversal cap a caller can still walk an entire window one page at a
	// time, which is the export this surface exists not to be.
	maxTraceTraversal = 300
	// maxDrilldownResponseBytes bounds a serialized drill-down result. Rows are
	// dropped until the projection fits rather than the response being refused,
	// so a caller always receives the leading rows it was ordered by.
	maxDrilldownResponseBytes = 256 * 1024
)

// DrilldownAuditor records the one drill-down that answers about a person.
// It is an interface so the diagnostics service depends on the recording, not
// on the audit logger's transaction handling.
type DrilldownAuditor interface {
	RecordUserMCPStatusRead(ctx context.Context, principal Principal, projectID, mcpID, maskedIdentity, window string) error
	RecordUsageAttributionRead(ctx context.Context, principal Principal, projectID, targetKind, target, maskedIdentity, window string) error
}

// DrilldownTelemetryReader is the additional telemetry the bounded drill-down
// tools read. It stays separate from DiagnosticsTelemetryReader so the
// overview-first entry points cannot accidentally acquire row-level reads.
type DrilldownTelemetryReader interface {
	GetMCPToolOutcomeBreakdown(ctx context.Context, arg telemetryrepo.GetMCPToolOutcomeBreakdownParams) ([]telemetryrepo.MCPToolOutcomeBreakdownRow, error)
	ListMCPTraceReferences(ctx context.Context, arg telemetryrepo.ListMCPTraceReferencesParams) ([]telemetryrepo.MCPTraceReferenceRow, error)
	ListMCPUsageUsers(ctx context.Context, arg telemetryrepo.GetMCPOutcomeBreakdownParams) ([]telemetryrepo.MCPUsageUserRow, error)
	ListMCPUsageUserTools(ctx context.Context, arg telemetryrepo.GetMCPOutcomeBreakdownParams, identityKind, identifier string) ([]telemetryrepo.MCPUsageUserToolRow, error)
}

// drilldownTarget is one resolved MCP plus the window to read it over. Every
// drill-down begins by resolving these together, because each of them is an
// authorization decision: the MCP must be one this principal can already see,
// and the window must be one of the named ones.
type drilldownTarget struct {
	identity  serverIdentity
	projectID string
	window    ResolvedWindow
	now       time.Time
}

func (s *DiagnosticsService) resolveDrilldown(ctx context.Context, principal Principal, projectID, mcpID, window string, budget OperationBudget, spec windowSpec) (drilldownTarget, error) {
	if !s.valid() || s.drilldown == nil || !budget.valid() {
		return drilldownTarget{}, ErrUnavailable
	}
	if projectID == "" || mcpID == "" {
		return drilldownTarget{}, fmt.Errorf("project_slug and mcp_id are required")
	}
	if err := budget.Allow(ctx, principal); err != nil {
		return drilldownTarget{}, err
	}
	now := s.now()
	resolved, err := resolveWindow(window, now, spec)
	if err != nil {
		return drilldownTarget{}, err
	}
	// GetMCP is the authorization boundary, exactly as it is for diagnostics:
	// it fails closed for an MCP this principal cannot see, and every read below
	// is scoped to what it returned.
	// Denied and absent answer alike, so neither says whether the server exists.
	if _, err := s.reader.GetMCP(ctx, principal, GetMCPInput{ProjectID: projectID, MCPID: mcpID}); err != nil {
		if errors.Is(err, ErrForbidden) {
			return drilldownTarget{}, ErrDiagnosticsTargetNotFound
		}
		return drilldownTarget{}, diagnosticsTargetError("resolve drilldown mcp", err)
	}
	identity, err := s.serverIdentity(ctx, principal.OrganizationID, projectID, mcpID)
	if err != nil {
		return drilldownTarget{}, err
	}
	return drilldownTarget{
		identity:  identity,
		projectID: projectID,
		window:    resolved,
		now:       now,
	}, nil
}

// outcomeParams narrows a call-level read to this target's server and window.
func (t drilldownTarget) outcomeParams() telemetryrepo.GetMCPOutcomeBreakdownParams {
	return t.identity.outcomeParams(t.projectID, t.window.start.UnixNano(), t.window.end.UnixNano())
}

func (s *DiagnosticsService) drilldownEnvelope(ctx context.Context, target drilldownTarget, observed bool) (DataEnvelope, error) {
	watermark, err := s.telemetry.GetTelemetryWatermark(ctx, telemetryrepo.GetTelemetryWatermarkParams{
		GramProjectIDs: []string{target.projectID},
	})
	if err != nil {
		return DataEnvelope{}, fmt.Errorf("read drilldown watermark: %w", err)
	}
	return newDataEnvelope(target.now, watermarkTime(watermark), target.window, observed), nil
}

// QueryMCPEventsInput drills into one MCP's calls by tool. It has no free-text
// filter and no attribute selector: the only axis is the MCP the overview
// already named.
type QueryMCPEventsInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"configured MCP server ID as returned by find_mcp, get_mcp, or get_project_overview, with no prefix. Never a gateway ID: a gateway is not an MCP server"`
	Window    string `json:"window,omitempty" jsonschema:"observation window: 1h or 24h (default); this tool looks back at most 24h"`
}

// MCPToolEvents is one tool's calls in the window, already summed per outcome.
type MCPToolEvents struct {
	ToolName string            `json:"tool_name"`
	Outcomes MCPOutcomeSummary `json:"outcomes"`
}

type QueryMCPEventsOutput struct {
	ProjectID string          `json:"project_id"`
	MCPID     string          `json:"mcp_id"`
	Envelope  DataEnvelope    `json:"data"`
	Tools     []MCPToolEvents `json:"tools"`
	Truncated bool            `json:"truncated"`
}

func (s *DiagnosticsService) QueryMCPEvents(ctx context.Context, principal Principal, input QueryMCPEventsInput) (QueryMCPEventsOutput, error) {
	target, err := s.resolveDrilldown(ctx, principal, input.ProjectID, input.MCPID, input.Window, s.sensitiveBudget, drilldownWindowSpec)
	if err != nil {
		return QueryMCPEventsOutput{}, err
	}
	// Charged for the page it may return, before the read rather than after:
	// a caller that cannot afford the rows should not spend the scan either.
	if err := s.volume.AllowRows(ctx, principal, maxDrilldownTools); err != nil {
		return QueryMCPEventsOutput{}, err
	}
	rows, err := s.drilldown.GetMCPToolOutcomeBreakdown(ctx, telemetryrepo.GetMCPToolOutcomeBreakdownParams{
		GetMCPOutcomeBreakdownParams: target.outcomeParams(),
	})
	if err != nil {
		return QueryMCPEventsOutput{}, fmt.Errorf("read mcp tool outcome breakdown: %w", err)
	}
	tools, truncated := toolEvents(rows)
	envelope, err := s.drilldownEnvelope(ctx, target, len(rows) > 0)
	if err != nil {
		return QueryMCPEventsOutput{}, err
	}
	output := QueryMCPEventsOutput{
		ProjectID: input.ProjectID,
		MCPID:     input.MCPID,
		Envelope:  envelope,
		Tools:     tools,
		Truncated: truncated,
	}
	fitted, dropped, err := fitRows(output.Tools, func(tools []MCPToolEvents) any {
		candidate := output
		candidate.Tools = tools
		return candidate
	})
	if err != nil {
		return QueryMCPEventsOutput{}, err
	}
	output.Tools = fitted
	output.Truncated = output.Truncated || dropped
	return output, nil
}

// toolEvents folds the breakdown to one row per tool, ordered by failures then
// calls so the broken tool leads, and caps the list with an explicit flag.
func toolEvents(rows []telemetryrepo.MCPToolOutcomeBreakdownRow) ([]MCPToolEvents, bool) {
	byTool := map[string]*outcomeTotals{}
	order := []string{}
	for _, row := range rows {
		totals, ok := byTool[row.ToolName]
		if !ok {
			totals = &outcomeTotals{}
			byTool[row.ToolName] = totals
			order = append(order, row.ToolName)
		}
		addOutcome(totals, row.Outcome, boundedCount(row.CallCount))
	}
	events := make([]MCPToolEvents, 0, len(order))
	for _, name := range order {
		events = append(events, MCPToolEvents{ToolName: name, Outcomes: summaryFromTotals(*byTool[name])})
	}
	sortToolEvents(events)
	if len(events) > maxDrilldownTools {
		return events[:maxDrilldownTools], true
	}
	return events, false
}

const maxUsageUsers = 25

// MCPUsageUser is one masked caller with categorical evidence. Exact individual
// call counts are deliberately absent; aggregate event counts live on the tool
// breakdown instead.
type MCPUsageUser struct {
	SubjectReference string `json:"subject_reference"`
	MaskedIdentity   string `json:"masked_identity"`
	Activity         string `json:"activity"`
	Errors           string `json:"errors"`
	Blocked          string `json:"blocked"`
	LastUsedAt       string `json:"last_used_at"`
}

type ListMCPUsageUsersInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"configured MCP server ID as returned by find_mcp, get_mcp, or get_project_overview, with no prefix. Never a gateway ID: a gateway is not an MCP server"`
	Window    string `json:"window,omitempty" jsonschema:"observation window: 1h or 24h (default); this tool looks back at most 24h"`
}

type ListMCPUsageUsersOutput struct {
	ProjectID string         `json:"project_id"`
	MCPID     string         `json:"mcp_id"`
	Envelope  DataEnvelope   `json:"data"`
	Users     []MCPUsageUser `json:"users"`
	Truncated bool           `json:"truncated"`
}

func (s *DiagnosticsService) ListMCPUsageUsers(ctx context.Context, principal Principal, input ListMCPUsageUsersInput) (ListMCPUsageUsersOutput, error) {
	target, err := s.resolveDrilldown(ctx, principal, input.ProjectID, input.MCPID, input.Window, s.sensitiveBudget, drilldownWindowSpec)
	if err != nil {
		return ListMCPUsageUsersOutput{}, err
	}
	if err := s.volume.AllowRows(ctx, principal, maxUsageUsers); err != nil {
		return ListMCPUsageUsersOutput{}, err
	}
	if err := s.auditor.RecordUsageAttributionRead(ctx, principal, input.ProjectID, "mcp", input.MCPID, "multiple", string(target.window.Window)); err != nil {
		return ListMCPUsageUsersOutput{}, fmt.Errorf("record mcp usage users read: %w", err)
	}
	params := target.outcomeParams()
	params.CanonicalIdentityOrg = s.canonicalIdentityOrg(ctx, principal.OrganizationID)
	params.Limit = maxUsageUsers + 1
	rows, err := s.drilldown.ListMCPUsageUsers(ctx, params)
	if err != nil {
		return ListMCPUsageUsersOutput{}, fmt.Errorf("read mcp usage users: %w", err)
	}
	envelope, err := s.drilldownEnvelope(ctx, target, len(rows) > 0)
	if err != nil {
		return ListMCPUsageUsersOutput{}, err
	}
	truncated := len(rows) > maxUsageUsers
	if truncated {
		rows = rows[:maxUsageUsers]
	}
	demoRule, err := loadDemoRule(ctx, s.demoRule, principal)
	if err != nil {
		return ListMCPUsageUsersOutput{}, err
	}
	users := make([]MCPUsageUser, 0, len(rows))
	for _, row := range rows {
		// In the demo organization a person other than the caller or a member
		// is left out.
		if demoRule.Hides(row.Identifier) {
			continue
		}
		reference, err := s.references.EncodeScoped(
			principal,
			subjectKindUser,
			mcpUsageUserScope(target),
			FormatSubjectIdentity(row.IdentityKind, row.Identifier),
			target.now,
		)
		if err != nil {
			return ListMCPUsageUsersOutput{}, fmt.Errorf("mint mcp usage user reference: %w", err)
		}
		users = append(users, MCPUsageUser{
			SubjectReference: reference,
			MaskedIdentity:   maskSubject(row.Identifier),
			Activity:         subjectActivity(row.HasSuccess, row.HasError),
			Errors:           subjectErrors(row.HasError),
			Blocked:          subjectBlocked(row.HasBlocked),
			LastUsedAt:       time.Unix(0, row.LastUsedAt).UTC().Format(time.RFC3339),
		})
	}
	return ListMCPUsageUsersOutput{
		ProjectID: input.ProjectID,
		MCPID:     input.MCPID,
		Envelope:  envelope,
		Users:     users,
		Truncated: truncated,
	}, nil
}

// QueryMCPTracesInput asks for individual occurrences of a failure class the
// overview or diagnostics already identified.
type QueryMCPTracesInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"configured MCP server ID as returned by find_mcp, get_mcp, or get_project_overview, with no prefix. Never a gateway ID: a gateway is not an MCP server"`
	Window    string `json:"window,omitempty" jsonschema:"observation window: 1h or 24h (default); this tool looks back at most 24h"`
	Outcome   string `json:"outcome,omitempty" jsonschema:"optional outcome class to narrow to: success, blocked, unauthorized, client_error, server_error, failed, or unknown"`
	Cursor    string `json:"cursor,omitempty" jsonschema:"opaque cursor returned by a previous query_mcp_traces result"`
}

// MCPTraceReference is one occurrence, reduced to what an investigation needs:
// when it happened, which tool, how it ended, and an opaque handle to quote.
// It carries no arguments, results, bodies, headers, URLs, or identities.
type MCPTraceReference struct {
	Reference  string `json:"reference"`
	OccurredAt string `json:"occurred_at"`
	ToolName   string `json:"tool_name,omitempty"`
	Outcome    string `json:"outcome"`
	Client     string `json:"client"`
}

type QueryMCPTracesOutput struct {
	ProjectID  string              `json:"project_id"`
	MCPID      string              `json:"mcp_id"`
	Envelope   DataEnvelope        `json:"data"`
	Traces     []MCPTraceReference `json:"traces"`
	NextCursor string              `json:"next_cursor,omitempty"`
}

func (s *DiagnosticsService) QueryMCPTraces(ctx context.Context, principal Principal, input QueryMCPTracesInput) (QueryMCPTracesOutput, error) {
	if s == nil || s.references == nil {
		return QueryMCPTracesOutput{}, ErrUnavailable
	}
	if input.Outcome != "" && !validOutcomeClass(input.Outcome) {
		return QueryMCPTracesOutput{}, fmt.Errorf("outcome must be one of success, blocked, unauthorized, client_error, server_error, failed, unknown")
	}
	if input.ProjectID == "" || input.MCPID == "" {
		return QueryMCPTracesOutput{}, fmt.Errorf("project_slug and mcp_id are required")
	}
	if s.reader == nil {
		return QueryMCPTracesOutput{}, ErrUnavailable
	}
	// Individual calls are the Tool Logs list, so log:read on the project is
	// required before any budget is spent or row is read.
	if _, err := s.reader.ResolveProjectLogRead(ctx, principal, FindMCPInput{ProjectID: input.ProjectID}); err != nil {
		return QueryMCPTracesOutput{}, fmt.Errorf("authorize mcp traces: %w", err)
	}
	target, err := s.resolveDrilldown(ctx, principal, input.ProjectID, input.MCPID, input.Window, s.sensitiveBudget, drilldownWindowSpec)
	if err != nil {
		return QueryMCPTracesOutput{}, err
	}
	if err := s.volume.AllowRows(ctx, principal, maxTraceReferences); err != nil {
		return QueryMCPTracesOutput{}, err
	}

	// The cursor resolves only against the query that minted it, so a position
	// cannot be replayed on a different MCP, outcome class, or window.
	scope := traceCursorScope(target, input.Outcome)
	before, beforeTraceID, beforeEventID, traversed, err := s.decodeTraceCursor(input.Cursor, principal, scope, target.now)
	if err != nil {
		return QueryMCPTracesOutput{}, err
	}

	params := telemetryrepo.ListMCPTraceReferencesParams{
		GetMCPOutcomeBreakdownParams: target.outcomeParams(),
		BeforeUnixNano:               before,
		BeforeTraceID:                beforeTraceID,
		BeforeEventID:                beforeEventID,
		// One extra row decides whether another page exists without a second
		// round trip, and is dropped before anything is projected.
		Limit: maxTraceReferences + 1,
	}
	if input.Outcome != "" {
		params.Outcomes = []string{input.Outcome}
	}
	rows, err := s.drilldown.ListMCPTraceReferences(ctx, params)
	if err != nil {
		return QueryMCPTracesOutput{}, fmt.Errorf("read mcp trace references: %w", err)
	}
	envelope, err := s.drilldownEnvelope(ctx, target, len(rows) > 0)
	if err != nil {
		return QueryMCPTracesOutput{}, err
	}

	more := len(rows) > maxTraceReferences
	if more {
		rows = rows[:maxTraceReferences]
	}
	// Trimmed to what the traversal budget still allows, so the cap bounds the
	// occurrences actually handed over rather than only the number of pages.
	if remaining := maxTraceTraversal - traversed; remaining < len(rows) {
		rows = rows[:max(remaining, 0)]
		more = false
	}
	traces := make([]MCPTraceReference, 0, len(rows))
	for _, row := range rows {
		reference, err := s.references.Encode(principal, subjectKindTrace, row.TraceID, target.now)
		if err != nil {
			return QueryMCPTracesOutput{}, fmt.Errorf("mint trace reference: %w", err)
		}
		traces = append(traces, MCPTraceReference{
			Reference:  reference,
			OccurredAt: time.Unix(0, row.OccurredAt).UTC().Format(time.RFC3339),
			ToolName:   row.ToolName,
			Outcome:    row.Outcome,
			Client:     row.ClientName,
		})
	}

	output := QueryMCPTracesOutput{
		ProjectID: input.ProjectID,
		MCPID:     input.MCPID,
		Envelope:  envelope,
		Traces:    traces,
	}
	fitted, dropped, err := fitRows(output.Traces, func(traces []MCPTraceReference) any {
		candidate := output
		candidate.Traces = traces
		return candidate
	})
	if err != nil {
		return QueryMCPTracesOutput{}, err
	}
	output.Traces = fitted
	rows, more = resumeAfterFit(rows, len(fitted), dropped, more)
	traversed += len(rows)
	if more && len(rows) > 0 && traversed < maxTraceTraversal {
		last := rows[len(rows)-1]
		cursor, err := s.references.EncodeScoped(principal, subjectKindCursor, scope, formatCursorPosition(last.OccurredAt, last.TraceID, last.EventID, traversed), target.now)
		if err != nil {
			return QueryMCPTracesOutput{}, fmt.Errorf("mint trace cursor: %w", err)
		}
		output.NextCursor = cursor
	}
	return output, nil
}

// traceCursorScope is the normalized query a trace cursor belongs to: the MCP,
// the outcome class, and the window it was read over.
func mcpUsageUserScope(target drilldownTarget) string {
	return queryScope(target.projectID, target.identity.mcpServerID, string(target.window.Window))
}

func traceCursorScope(target drilldownTarget, outcome string) string {
	return queryScope(
		target.projectID,
		target.identity.mcpServerID,
		outcome,
		string(target.window.Window),
	)
}

// summaryIdentityParams scopes the summary read to one configured server.
//
// Older hosted calls carry gram.toolset.slug and no mcp_server id, so ANDing
// both would drop them; the slug read instead leaves out rows stamped with
// another server's id. The mcp_server id is what scopes the models that carry
// no slug, where an empty slug would otherwise read as "no filter" and return
// the whole project under this MCP's name.
func summaryIdentityParams(target drilldownTarget, start, end int64) telemetryrepo.GetOverviewSummaryParams {
	params := telemetryrepo.GetOverviewSummaryParams{
		GramProjectIDs: []string{target.projectID},
		TimeStart:      start,
		TimeEnd:        end,
	}
	if slug := target.identity.toolsetSlug; slug != "" {
		params.ToolsetSlug = slug
		params.ToolsetSlugServerID = target.identity.mcpServerID
		return params
	}
	params.MCPServerID = target.identity.mcpServerID
	return params
}

// QueryMCPMetricsInput asks for one MCP's aggregate levels over a window.
type QueryMCPMetricsInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"configured MCP server ID as returned by find_mcp, get_mcp, or get_project_overview, with no prefix. Never a gateway ID: a gateway is not an MCP server"`
	Window    string `json:"window,omitempty" jsonschema:"observation window: 1h, 24h (default), or 7d"`
}

// QueryMCPMetricsOutput is aggregated to the window it names. There is
// deliberately no per-bucket series: an external MCP client has no scratch
// compute, and handing it buckets to sum would be a contract failure.
type QueryMCPMetricsOutput struct {
	ProjectID string       `json:"project_id"`
	MCPID     string       `json:"mcp_id"`
	Envelope  DataEnvelope `json:"data"`

	ToolCalls       int64 `json:"tool_calls"`
	FailedToolCalls int64 `json:"failed_tool_calls"`
	// FailureRate is computed server-side and rounded to four decimal places.
	// Zero calls yields zero rather than an undefined ratio.
	FailureRate  float64      `json:"failure_rate"`
	AvgLatencyMs float64      `json:"avg_latency_ms"`
	ActiveUsers  SubjectCount `json:"active_users"`
	// ActiveUsersUnavailable is retained for compatibility. The active-count
	// read scopes a hosted server by its toolset slug and every other model by
	// its configured id, so ActiveUsers is always an answer about this server.
	ActiveUsersUnavailable bool `json:"active_users_unavailable"`
}

func (s *DiagnosticsService) QueryMCPMetrics(ctx context.Context, principal Principal, input QueryMCPMetricsInput) (QueryMCPMetricsOutput, error) {
	target, err := s.resolveDrilldown(ctx, principal, input.ProjectID, input.MCPID, input.Window, s.sensitiveBudget, metricsWindowSpec)
	if err != nil {
		return QueryMCPMetricsOutput{}, err
	}
	// Metric queries meter on their own count rather than on rows: one call
	// returns a handful of numbers but scans the whole window.
	if err := s.volume.AllowMetricQuery(ctx, principal); err != nil {
		return QueryMCPMetricsOutput{}, err
	}
	start, end := target.window.start.UnixNano(), target.window.end.UnixNano()

	// Call volume comes from the same server-scoped trace source the rest of
	// the drill-down reads, which classifies each call's outcome. The summary
	// read narrows by the one identity the gateway stamps on every row and is
	// what latency comes from; the two are reconciled so a window the gateway
	// observed is never reported as zero calls beside a nonzero latency.
	outcomeRows, err := s.telemetry.GetMCPOutcomeBreakdown(ctx, target.outcomeParams())
	if err != nil {
		return QueryMCPMetricsOutput{}, fmt.Errorf("read mcp metrics outcomes: %w", err)
	}
	summary, err := s.telemetry.GetOverviewSummary(ctx, summaryIdentityParams(target, start, end))
	if err != nil {
		return QueryMCPMetricsOutput{}, fmt.Errorf("read mcp metrics summary: %w", err)
	}
	metrics := reconcileMetrics(totalsFromRows(outcomeRows), summary)
	envelope, err := s.drilldownEnvelope(ctx, target, metrics.observed)
	if err != nil {
		return QueryMCPMetricsOutput{}, err
	}
	output := QueryMCPMetricsOutput{
		ProjectID:       input.ProjectID,
		MCPID:           input.MCPID,
		Envelope:        envelope,
		ToolCalls:       metrics.toolCalls,
		FailedToolCalls: metrics.failedToolCalls,
		FailureRate:     failureRate(metrics.toolCalls, metrics.failedToolCalls),
		AvgLatencyMs:    metrics.avgLatencyMs,
	}
	// The active-count read carries the same identities the outcome tally
	// matched on, so a user whose calls the tally counted through a hook is
	// counted here too rather than reported as zero beside them.
	counts, err := s.telemetry.GetActiveCounts(ctx, target.identity.activeCountsParams(target.projectID, start, end))
	if err != nil {
		return QueryMCPMetricsOutput{}, fmt.Errorf("read mcp metrics active counts: %w", err)
	}
	if counts != nil {
		output.ActiveUsers = NewSubjectCount(boundedCount(counts.ActiveUsersCount))
	}
	return output, nil
}

// GetUserMCPStatusInput names one subject and one MCP. The subject is given as
// an opaque reference minted by a summary tool, never as an email, account id,
// or name: the caller asks about someone it was shown, not about someone it
// can describe.
type GetUserMCPStatusInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"configured MCP server ID as returned by find_mcp, get_mcp, or get_project_overview, with no prefix. Never a gateway ID: a gateway is not an MCP server"`
	// SubjectReference is an expiring, session-bound handle returned in the
	// optional rows of a summary tool. It cannot be searched, joined,
	// refreshed, or constructed.
	SubjectReference string `json:"subject_reference" jsonschema:"opaque subject reference returned by a summary tool; expires and is bound to this session"`
	Window           string `json:"window,omitempty" jsonschema:"observation window: 1h or 24h (default); this tool looks back at most 24h"`
}

// Subject state categories. Closed vocabulary, assigned server-side: a category
// is the whole answer, so there is no count to reconstruct an individual's
// activity pattern from.
const (
	SubjectStateActive         = "active"
	SubjectStateInactive       = "inactive"
	SubjectStateNoObservations = "no_observations"
)

type SubjectToolStatus struct {
	ToolName string `json:"tool_name"`
	Outcome  string `json:"outcome"`
	Errors   string `json:"errors"`
	Blocked  string `json:"blocked"`
}

type GetUserMCPStatusOutput struct {
	ProjectID string       `json:"project_id"`
	MCPID     string       `json:"mcp_id"`
	Envelope  DataEnvelope `json:"data"`

	// MaskedIdentity is enough to recognize a subject already known to the
	// administrator and not enough to learn one. It is never a raw identifier.
	MaskedIdentity string `json:"masked_identity"`
	// Activity is a state category rather than a count, so a caller cannot
	// assemble an activity profile from repeated calls.
	Activity       string              `json:"activity"`
	Tools          []SubjectToolStatus `json:"tools"`
	ToolsTruncated bool                `json:"tools_truncated"`
	// Unavailable is retained for compatibility. The call-level reader scopes
	// every MCP model by its configured id, so it is never set.
	Unavailable bool `json:"unavailable"`
}

func (s *DiagnosticsService) GetUserMCPStatus(ctx context.Context, principal Principal, input GetUserMCPStatusInput) (GetUserMCPStatusOutput, error) {
	if s == nil || s.references == nil {
		return GetUserMCPStatusOutput{}, ErrUnavailable
	}
	if input.SubjectReference == "" {
		return GetUserMCPStatusOutput{}, fmt.Errorf("subject_reference is required")
	}
	// Metered on its own allowance: this is the one drill-down that reaches
	// personal data, so exhausting it must not be possible by spending the
	// ordinary diagnostic budget.
	target, err := s.resolveDrilldown(ctx, principal, input.ProjectID, input.MCPID, input.Window, s.sensitiveBudget, drilldownWindowSpec)
	if err != nil {
		return GetUserMCPStatusOutput{}, err
	}
	// Resolved only within the bound organization and connection generation.
	// An unknown, expired, cross-generation, or cross-organization reference is
	// a single not-found: distinguishing them would confirm that a reference
	// once existed, which is itself information about another organization.
	subject, err := s.references.DecodeScoped(input.SubjectReference, principal, subjectKindUser, mcpUsageUserScope(target), target.now)
	if err != nil {
		return GetUserMCPStatusOutput{}, ErrSubjectReferenceNotFound
	}
	identityKind, identifier, err := parseSubjectIdentity(subject)
	if err != nil {
		return GetUserMCPStatusOutput{}, ErrSubjectReferenceNotFound
	}
	demoRule, err := loadDemoRule(ctx, s.demoRule, principal)
	if err != nil {
		return GetUserMCPStatusOutput{}, err
	}
	if demoRule.Hides(identifier) {
		return GetUserMCPStatusOutput{}, ErrSubjectReferenceNotFound
	}

	output := GetUserMCPStatusOutput{
		ProjectID:      input.ProjectID,
		MCPID:          input.MCPID,
		MaskedIdentity: maskSubject(identifier),
		Activity:       SubjectStateNoObservations,
		Tools:          []SubjectToolStatus{},
	}

	// Recorded before the answer is composed, and a failure to record refuses
	// the call. An exact user-MCP diagnosis that cannot be audited is one that
	// leaves no trace of who asked about whom, which is the whole reason this
	// read is audited separately from the aggregate ones.
	if err := s.auditor.RecordUserMCPStatusRead(ctx, principal, input.ProjectID, input.MCPID, output.MaskedIdentity, string(target.window.Window)); err != nil {
		return GetUserMCPStatusOutput{}, fmt.Errorf("record user mcp status read: %w", err)
	}
	if err := s.volume.AllowRows(ctx, principal, maxDrilldownTools); err != nil {
		return GetUserMCPStatusOutput{}, err
	}

	params := target.outcomeParams()
	params.CanonicalIdentityOrg = s.canonicalIdentityOrg(ctx, principal.OrganizationID)
	params.Limit = maxDrilldownTools + 1
	rows, err := s.drilldown.ListMCPUsageUserTools(ctx, params, identityKind, identifier)
	if err != nil {
		return GetUserMCPStatusOutput{}, fmt.Errorf("read mcp user activity: %w", err)
	}
	observed := len(rows) > 0
	output.ToolsTruncated = len(rows) > maxDrilldownTools
	if output.ToolsTruncated {
		rows = rows[:maxDrilldownTools]
	}
	envelope, err := s.drilldownEnvelope(ctx, target, observed)
	if err != nil {
		return GetUserMCPStatusOutput{}, err
	}
	output.Envelope = envelope
	if observed {
		output.Activity = SubjectStateActive
	} else {
		output.Activity = SubjectStateInactive
	}
	for _, row := range rows {
		output.Tools = append(output.Tools, SubjectToolStatus{
			ToolName: row.ToolName,
			Outcome:  subjectActivity(row.HasSuccess, row.HasError),
			Errors:   subjectErrors(row.HasError),
			Blocked:  subjectBlocked(row.HasBlocked),
		})
	}
	fitted, dropped, err := fitRows(output.Tools, func(tools []SubjectToolStatus) any {
		candidate := output
		candidate.Tools = tools
		return candidate
	})
	if err != nil {
		return GetUserMCPStatusOutput{}, err
	}
	output.Tools = fitted
	output.ToolsTruncated = output.ToolsTruncated || dropped
	return output, nil
}

func subjectActivity(hasSuccess, hasError bool) string {
	if hasSuccess && hasError {
		return "mixed"
	}
	if hasError {
		return "errors_only"
	}
	if hasSuccess {
		return "successful"
	}
	return "observed"
}

func subjectBlocked(hasBlocked bool) string {
	if hasBlocked {
		return "observed"
	}
	return "none_observed"
}

func subjectErrors(hasError bool) string {
	if hasError {
		return "observed"
	}
	return "none_observed"
}

// maskSubject reduces an identifier to something an administrator who already
// knows the person can recognize, and someone who does not cannot learn.
//
// The local part and the domain are masked separately for an email so the shape
// stays readable; anything else keeps only its first character.
func maskSubject(subject string) string {
	local, domain, isEmail := strings.Cut(subject, "@")
	if !isEmail || local == "" || domain == "" {
		return maskToken(subject)
	}
	return maskToken(local) + "@" + maskToken(domain)
}

func maskToken(value string) string {
	runes := []rune(value)
	if len(runes) == 0 {
		return ""
	}
	if len(runes) == 1 {
		return "*"
	}
	return string(runes[0]) + strings.Repeat("*", min(len(runes)-1, 3))
}

func (s *DiagnosticsService) decodeTraceCursor(cursor string, principal Principal, scope string, now time.Time) (int64, string, string, int, error) {
	if cursor == "" {
		return 0, "", "", 0, nil
	}
	value, err := s.references.DecodeScoped(cursor, principal, subjectKindCursor, scope, now)
	if err != nil {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	position, traceID, eventID, traversed, err := parseCursorPosition(value)
	if err != nil {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	return position, traceID, eventID, traversed, nil
}

// sortToolEvents puts the tool a caller should look at first at the top:
// most failures, then most calls, then name for a stable order.
func sortToolEvents(events []MCPToolEvents) {
	sort.Slice(events, func(i, j int) bool {
		left, right := events[i].Outcomes, events[j].Outcomes
		leftFailures := left.Unauthorized + left.ClientError + left.ServerError + left.Failed
		rightFailures := right.Unauthorized + right.ClientError + right.ServerError + right.Failed
		if leftFailures != rightFailures {
			return leftFailures > rightFailures
		}
		if left.Total != right.Total {
			return left.Total > right.Total
		}
		return events[i].ToolName < events[j].ToolName
	})
}

// A trace cursor carries a position and how far the traversal has already
// reached, minted through the same bound, expiring reference codec as
// everything else a caller holds between calls. The count travels inside the
// sealed token rather than beside it, so a caller cannot reset its own
// traversal budget by editing what it was handed.
func formatCursorPosition(unixNano int64, traceID, eventID string, traversed int) string {
	return "t:" + strconv.FormatInt(unixNano, 10) + ":" + strconv.Itoa(traversed) + ":" + traceID + ":" + eventID
}

// parseCursorPosition recovers the complete page key and traversal count. The
// repo orders by event time, trace id, and call event id, so omitting any part
// can skip occurrences sharing a boundary.
func parseCursorPosition(value string) (int64, string, string, int, error) {
	rest, ok := strings.CutPrefix(value, "t:")
	if !ok {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	timestamp, rest, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	count, rest, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	traceID, eventID, ok := strings.Cut(rest, ":")
	if !ok || traceID == "" || eventID == "" {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	position, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || position <= 0 {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	traversed, err := strconv.Atoi(count)
	if err != nil || traversed < 0 || traversed > maxTraceTraversal {
		return 0, "", "", 0, ErrSubjectReferenceNotFound
	}
	return position, traceID, eventID, traversed, nil
}

// fitRows drops trailing rows until the serialized result fits the response
// cap, and reports whether it had to. The rows are already ordered by what a
// caller should see first, so trimming the tail costs it the least useful rows.
//
// build re-forms the whole result around a candidate row slice, because what is
// measured has to be the response as it will actually be serialized rather than
// the rows alone.
// resumeAfterFit narrows the rows a cursor may resume from to the rows the
// response actually carried. A page cut to fit still has a next page — the
// suffix it dropped — so the cursor resumes at the last row handed over rather
// than being withheld, which would strand those occurrences. A page cut to
// nothing leaves no position to resume from.
func resumeAfterFit[R any](rows []R, fitted int, dropped, more bool) ([]R, bool) {
	if !dropped {
		return rows, more
	}
	rows = rows[:fitted]
	return rows, len(rows) > 0
}

func fitRows[R any](rows []R, build func([]R) any) ([]R, bool, error) {
	fits, err := responseFits(build(rows))
	if err != nil {
		return nil, false, err
	}
	if fits {
		return rows, false, nil
	}
	// Each row contributes at least one byte, so halving converges. Measuring
	// rather than estimating keeps the cap true for any row shape.
	fitted := rows
	for len(fitted) > 0 {
		fitted = fitted[:len(fitted)/2]
		fits, err := responseFits(build(fitted))
		if err != nil {
			return nil, false, err
		}
		if fits {
			return fitted, true, nil
		}
	}
	return fitted, true, nil
}

func responseFits(output any) (bool, error) {
	encoded, err := json.Marshal(output)
	if err != nil {
		return false, fmt.Errorf("measure drilldown response: %w", err)
	}
	return len(encoded) <= maxDrilldownResponseBytes, nil
}

func validOutcomeClass(outcome string) bool {
	switch outcome {
	case telemetryrepo.MCPOutcomeSuccess,
		telemetryrepo.MCPOutcomeBlocked,
		telemetryrepo.MCPOutcomeUnauthorized,
		telemetryrepo.MCPOutcomeClientError,
		telemetryrepo.MCPOutcomeServerError,
		telemetryrepo.MCPOutcomeFailed,
		telemetryrepo.MCPOutcomeUnknown:
		return true
	default:
		return false
	}
}

func failureRate(total, failed int64) float64 {
	if total <= 0 {
		return 0
	}
	rate := float64(failed) / float64(total)
	// Rounded server-side so the caller is never handed a ratio it would have
	// to format itself.
	return float64(int64(rate*10000+0.5)) / 10000
}
