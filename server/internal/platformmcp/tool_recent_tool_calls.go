//nolint:exhaustruct_v5 // MCP SDK manifests intentionally rely on documented zero-value optional fields.
package platformmcp

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentsrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	telemetrysvc "github.com/speakeasy-api/gram/server/internal/telemetry"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

const (
	defaultRecentToolCallLimit = 10
	maxRecentToolCallLimit     = 50
)

// recentToolCallsMeta is shared by the live tool and its stub. Every member
// is admitted because each one has their own activity to inspect; log:read
// decides at call time whether the listing covers the whole project.
var recentToolCallsMeta = ToolMeta{Authorization: ExternalAuthorizationMember, Audiences: bothAudiences, ProjectScope: ProjectScopeExplicit, DiscoveryScopes: nil}

// RecentToolCallReader is the bounded Tool Logs summary read used by Platform
// MCP. It intentionally cannot read raw log bodies or attributes.
type RecentToolCallReader interface {
	ListToolUsageTraces(ctx context.Context, arg telemetryrepo.ListToolUsageTracesParams) ([]telemetryrepo.ToolUsageTraceSummary, error)
}

// RecentToolCallReadService owns the summary reader and trusted dashboard URL.
type RecentToolCallReadService struct {
	telemetry    RecentToolCallReader
	dashboardURL *url.URL
	now          func() time.Time
}

// WithRecentToolCalls enables recent project-scoped Tool Logs summaries.
func (r *PostgresReader) WithRecentToolCalls(telemetry RecentToolCallReader, dashboardURL *url.URL) *PostgresReader {
	if telemetry != nil && validDashboardURL(dashboardURL) {
		copyURL := *dashboardURL
		r.recentToolCalls = &RecentToolCallReadService{telemetry: telemetry, dashboardURL: &copyURL, now: time.Now}
	}
	return r
}

type ListRecentToolCallsInput struct {
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID   string `json:"-"`
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	Window      string `json:"window,omitempty" jsonschema:"observation window: 1h (default) or 24h"`
	Outcome     string `json:"outcome,omitempty" jsonschema:"optional outcome filter: success, error, blocked, or pending; pending means no result was reported; a call still pending ten minutes after it started most likely ended without reporting one, and Tool logs show it as Unknown"`
	// AgentID selects only calls attributed to this authenticated agent.
	AgentID string `json:"agent_id,omitempty" jsonschema:"optional exact agent UUID; filters that agent's authenticated gateway, workload and hook calls without selecting user identities"`

	Limit int `json:"limit,omitempty" jsonschema:"maximum calls to return; defaults to 10 and is capped at 50"`
}

type RecentToolCall struct {
	OccurredAt string `json:"occurred_at"`
	ToolName   string `json:"tool_name,omitempty"`
	TargetType string `json:"target_type"`
	TargetKind string `json:"target_kind"`
	Target     string `json:"target,omitempty"`
	Outcome    string `json:"outcome" jsonschema:"success, error, blocked, or pending; pending means no result was reported; a call still pending ten minutes after it started most likely ended without reporting one, and Tool logs show it as Unknown"`
	Client     string `json:"client,omitempty"`
	// UserKind says what kind of principal made the call, agent or person,
	// without naming a person. It is absent when no actor was recorded.
	UserKind string `json:"user_kind,omitempty" jsonschema:"agent or person; absent when no actor was recorded. A person's identity is never returned"`
	// AgentID is present only for the trusted agent identity in Tool Logs.
	AgentID string `json:"agent_id,omitempty"`
	// AgentName is the agent's current name, present only when the caller may
	// read the agent: they own it and it is not awaiting owner reassignment, or
	// they hold agent:read on it. A deleted agent or
	// one the caller may not read reports its agent_id alone, as Tool Logs
	// shows it as agent:<id>.
	AgentName string `json:"agent_name,omitempty" jsonschema:"the agent's current name, present only when the caller owns the agent and it is not awaiting owner reassignment, or holds agent:read on it; absent for a deleted or unreadable agent, which Tool Logs shows as agent:<agent_id>"`
}

type ListRecentToolCallsOutput struct {
	ProjectID   string           `json:"project_id"`
	ProjectName string           `json:"project_name"`
	ProjectSlug string           `json:"project_slug"`
	Window      ResolvedWindow   `json:"window"`
	Calls       []RecentToolCall `json:"calls"`
	More        bool             `json:"more"`
	ToolLogsURL string           `json:"tool_logs_url"`
}

func (r *PostgresReader) ListRecentToolCalls(ctx context.Context, principal Principal, input ListRecentToolCallsInput) (ListRecentToolCallsOutput, error) {
	if r == nil || r.reader == nil || r.recentToolCalls == nil || r.recentToolCalls.telemetry == nil || r.recentToolCalls.now == nil {
		return ListRecentToolCallsOutput{}, ErrUnavailable
	}
	if (input.ProjectID == "") == (input.ProjectSlug == "") {
		return ListRecentToolCallsOutput{}, fmt.Errorf("exactly one of project_id or project_slug is required")
	}
	outcome := strings.ToLower(strings.TrimSpace(input.Outcome))
	if outcome != "" && !validRecentToolCallOutcome(outcome) {
		return ListRecentToolCallsOutput{}, fmt.Errorf("outcome must be one of success, error, blocked, pending")
	}
	var agentIDs []string
	agentID, ok := parseAgentFilter(input.AgentID)
	if !ok {
		return ListRecentToolCallsOutput{}, fmt.Errorf("agent_id must be exactly a nonzero agent UUID")
	}
	if agentID != "" {
		agentIDs = []string{agentID}
	}

	// A member without log:read lists their own sessions and their agents'
	// calls, as the dashboard Tool Logs page does; agent_id only narrows that.
	project, ownScope, err := r.ResolveProjectLogScope(ctx, principal, FindMCPInput{ProjectID: input.ProjectID, ProjectSlug: input.ProjectSlug})
	if err != nil {
		return ListRecentToolCallsOutput{}, err
	}
	now := r.recentToolCalls.now().UTC()
	window, err := resolveWindow(input.Window, now, windowSpec{Fallback: DiagnosticWindowLastHour, Max: DiagnosticWindowLastDay})
	if err != nil {
		return ListRecentToolCallsOutput{}, err
	}
	limit := input.Limit
	if limit <= 0 {
		limit = defaultRecentToolCallLimit
	}
	limit = min(limit, maxRecentToolCallLimit)
	statuses := []string(nil)
	if outcome != "" {
		statuses = []string{outcome}
	}

	hostedMCPMatchers, mcpServerMatchers, err := telemetrysvc.LoadToolUsageMatchers(ctx, r.db, project.ID)
	if err != nil {
		return ListRecentToolCallsOutput{}, fmt.Errorf("load recent tool call matchers: %w", err)
	}
	metaMCPMatchers, err := telemetrysvc.LoadMetaMCPMatchers(ctx, r.db, r.authz, principal.OrganizationID, project.ID)
	if err != nil {
		return ListRecentToolCallsOutput{}, fmt.Errorf("load recent tool call gateway matchers: %w", err)
	}

	rows, err := r.recentToolCalls.telemetry.ListToolUsageTraces(ctx, telemetryrepo.ListToolUsageTracesParams{
		OwnScope:           ownScope,
		GramProjectID:      project.ID.String(),
		TimeStart:          window.start.UnixNano(),
		TimeEnd:            window.end.UnixNano(),
		HostedMCPMatchers:  hostedMCPMatchers,
		MCPServerMatchers:  mcpServerMatchers,
		MetaMCPMatchers:    metaMCPMatchers,
		TargetTypes:        nil,
		HostedToolsetSlugs: nil,
		MCPServerIDs:       nil,
		MCPServerTargetIDs: nil,
		ShadowServerNames:  nil,
		MetaMCPServerIDs:   nil,
		UserFilters:        nil,
		AgentIDs:           agentIDs,
		HookSources:        nil,
		AccountType:        "",
		Statuses:           statuses,
		Query:              "",
		Filters:            nil,
		SortOrder:          "desc",
		CursorTimeUnixNano: 0,
		CursorID:           "",
		Limit:              limit + 1,
	})
	if err != nil {
		return ListRecentToolCallsOutput{}, fmt.Errorf("list recent tool calls: %w", err)
	}
	rows, more := boundedRows(rows, limit)
	agentIDsOnPage := make([]string, 0, len(rows))
	for _, row := range rows {
		if id := toolCallAgentID(row.UserKind, row.UserKey); id != "" {
			agentIDsOnPage = append(agentIDsOnPage, id)
		}
	}
	var agentLister agentNameLister
	if r.db != nil {
		agentLister = agentsrepo.New(r.db)
	}
	agentNames, err := readableAgentNames(ctx, agentLister, r.authz, principal, agentIDsOnPage)
	if err != nil {
		return ListRecentToolCallsOutput{}, fmt.Errorf("name recent tool call agents: %w", err)
	}
	calls := make([]RecentToolCall, 0, len(rows))
	for _, row := range rows {
		// UserKey is an identity union. Only its authenticated agent variant
		// can leave this summary; user and external subject IDs stay private.
		agentID := toolCallAgentID(row.UserKind, row.UserKey)
		calls = append(calls, RecentToolCall{
			OccurredAt: time.Unix(0, row.StartTimeUnixNano).UTC().Format(time.RFC3339Nano),
			ToolName:   row.ToolName,
			TargetType: row.TargetType,
			TargetKind: row.TargetKind,
			Target:     recentToolCallTarget(row),
			Outcome:    recentToolCallOutcome(row),
			Client:     dereferenceString(row.HookSource),
			UserKind:   toolCallActorKind(row.UserKind, row.UserKey),
			AgentID:    agentID,
			AgentName:  agentNames[agentID],
		})
	}
	organization, err := organizationsrepo.New(r.db).GetOrganizationMetadata(ctx, principal.OrganizationID)
	if err != nil {
		return ListRecentToolCallsOutput{}, fmt.Errorf("resolve recent tool calls organization: %w", err)
	}
	return ListRecentToolCallsOutput{
		ProjectID:   project.ID.String(),
		ProjectName: project.Name,
		ProjectSlug: project.Slug,
		Window:      window,
		Calls:       calls,
		More:        more,
		ToolLogsURL: r.recentToolCalls.dashboardURL.JoinPath(organization.Slug, "projects", project.Slug, "logs").String(),
	}, nil
}

func validRecentToolCallOutcome(outcome string) bool {
	switch outcome {
	case "success", "error", "blocked", "pending":
		return true
	default:
		return false
	}
}

func recentToolCallOutcome(row telemetryrepo.ToolUsageTraceSummary) string {
	if row.HookStatus != nil {
		if *row.HookStatus == "failure" {
			return "error"
		}
		return *row.HookStatus
	}
	if row.HTTPStatusCode == nil {
		return "unknown"
	}
	if *row.HTTPStatusCode >= 400 {
		return "error"
	}
	if *row.HTTPStatusCode >= 200 {
		return "success"
	}
	return "unknown"
}

func recentToolCallTarget(row telemetryrepo.ToolUsageTraceSummary) string {
	if row.TargetType == telemetryrepo.ToolUsageTargetTypeShadowMCP {
		return ""
	}
	return row.TargetLabel
}

func dereferenceString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func registerRecentToolCallTools(reg *Registrar, reader *PostgresReader) {
	addTool(reg, &mcp.Tool{
		Name:        "list_recent_tool_calls",
		Title:       "List Recent Tool Calls",
		Description: "List the newest Tool Logs summaries for one project, defaulting to 10 calls from the last hour. Every member sees the calls of their own sessions and of the agents they currently own; log:read on the project widens this to every call in the project. Optionally filter by an exact agent_id to inspect that agent's gateway, workload and hook calls; a workload's calls are recorded as the agent it is assigned to. Each call is reduced to when it happened, the tool and target, how it ended, the calling app, whether an agent or a person made it, and for an agent its ID and, when the caller owns the agent and it is not awaiting owner reassignment or the caller holds agent:read on it, its name. A deleted agent or one the caller may not read keeps its agent_id without a name, as Tool Logs shows it as agent:<agent_id>. Constraints: this uses the bounded Tool Logs summary path and never returns arguments, results, bodies, headers, URLs, attributes, or user identities; a filter never widens what the caller may see. The returned dashboard link opens the full Tool Logs page.",
		Annotations: readOnlyAnnotations(),
	}, recentToolCallsMeta, func(ctx context.Context, _ *mcp.CallToolRequest, input ListRecentToolCallsInput) (*mcp.CallToolResult, ListRecentToolCallsOutput, error) {
		principal, err := principalFromToolContext(ctx)
		if err != nil {
			return nil, ListRecentToolCallsOutput{}, err
		}
		output, err := reader.ListRecentToolCalls(ctx, principal, input)
		return nil, output, err
	})
}

func registerUnavailableRecentToolCallTools(reg *Registrar) {
	addTool(reg, &mcp.Tool{
		Name:        "list_recent_tool_calls",
		Title:       "List Recent Tool Calls",
		Description: "List recent Tool Logs summaries for one project, optionally filtered by an exact agent_id. This is not switched on for your organization yet.",
		Annotations: readOnlyAnnotations(),
	}, recentToolCallsMeta, func(ctx context.Context, request *mcp.CallToolRequest, _ ListRecentToolCallsInput) (*mcp.CallToolResult, ListRecentToolCallsOutput, error) {
		result, _, err := unavailableTool("recent_tool_calls")(ctx, request, nil)
		return result, ListRecentToolCallsOutput{}, err
	})
}
