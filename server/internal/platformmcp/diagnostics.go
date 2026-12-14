//nolint:exhaustruct_v5 // Diagnostic projections intentionally omit documented optional fields.
package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/authz"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	telemetryservice "github.com/speakeasy-api/gram/server/internal/telemetry"
	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

const (
	DiagnosticsConnectionLimitName   = "platform-mcp-diagnostics-connection"
	DiagnosticsOrganizationLimitName = "platform-mcp-diagnostics-organization"
)

// maxDiagnosticClients bounds the per-client evidence list. Client evidence is
// self-reported and exists to point at a suspect, not to enumerate a fleet.
const maxDiagnosticClients = 10

// maxOverviewServers bounds the top-server list on a project overview.
const maxOverviewServers = 10

// maxOverviewProjects bounds the organization-wide scope comparison. When an
// organization has more projects than this, the comparison covers a subset and
// the diagnosis says so rather than asserting a scope from partial coverage.
const maxOverviewProjects = 100

var ErrDiagnosticsTargetNotFound = errors.New("platform mcp diagnostics target not found")

// diagnosticsTargetError keeps the answers a caller can act on, and otherwise the
// cause. A server the caller cannot see answers as one that is not there, so
// neither says whether it exists; a project the caller cannot read stays forbidden.
func diagnosticsTargetError(operation string, err error) error {
	switch {
	case errors.Is(err, ErrMCPIDInvalid), errors.Is(err, ErrDiagnosticsTargetNotFound):
		return err
	case errors.Is(err, ErrForbidden):
		return ErrForbidden
	}
	return fmt.Errorf("%s: %w", operation, err)
}

// ErrMCPIDInvalid is returned when an mcp_id is not an MCP server ID at all,
// such as a gateway ID with a kind prefix. It is the caller's to correct.
var ErrMCPIDInvalid = errors.New("mcp_id is not an MCP server ID")

// FeatureChecker answers whether an organization has a product feature enabled.
// It mirrors the telemetry service's checker so both surfaces resolve the
// organization's metrics mode from the same source.
type FeatureChecker func(ctx context.Context, organizationID string) (bool, error)

// ProjectOverviewSessionReader is the PostgreSQL side of a session-mode
// overview. In session mode the active-user count is a count of chat
// participants, which ClickHouse's tool-call lane cannot answer.
type ProjectOverviewSessionReader interface {
	GetActiveUserCountByMessages(ctx context.Context, arg chatrepo.GetActiveUserCountByMessagesParams) (int64, error)
}

// DiagnosticsTelemetryReader is the Speakeasy-owned telemetry this surface reads.
// It is deliberately two bounded aggregate queries: there is no query grammar
// here and no way to reach a raw row.
type DiagnosticsTelemetryReader interface {
	GetMCPOutcomeBreakdown(ctx context.Context, arg telemetryrepo.GetMCPOutcomeBreakdownParams) ([]telemetryrepo.MCPOutcomeBreakdownRow, error)
	GetTelemetryWatermark(ctx context.Context, arg telemetryrepo.GetTelemetryWatermarkParams) (int64, error)
	GetOverviewSummary(ctx context.Context, arg telemetryrepo.GetOverviewSummaryParams) (*telemetryrepo.OverviewSummary, error)
	GetActiveCounts(ctx context.Context, arg telemetryrepo.GetActiveCountsParams) (*telemetryrepo.ActiveCounts, error)
	GetUnifiedActiveServerCount(ctx context.Context, arg telemetryrepo.GetTopServersParams) (uint64, error)
	GetTopServers(ctx context.Context, arg telemetryrepo.GetTopServersParams) ([]telemetryrepo.TopServer, error)
	GetSkillsSummary(ctx context.Context, arg telemetryrepo.GetSkillsSummaryParams) ([]telemetryrepo.SkillSummaryRow, error)
	GetSkillBreakdown(ctx context.Context, arg telemetryrepo.GetSkillBreakdownParams) ([]telemetryrepo.SkillBreakdownRow, error)
}

// CanonicalIdentityGate keeps Platform MCP user grouping folded the same way as
// the dashboard telemetry APIs.
type CanonicalIdentityGate interface {
	CanonicalOrgFor(ctx context.Context, orgID string) string
}

// DiagnosticsProjectReader keeps delegated project authorization explicit
// without coupling diagnostics to one Reader implementation.
type DiagnosticsProjectReader interface {
	ResolveProjectRead(ctx context.Context, principal Principal, input FindMCPInput) (ResolvedProject, error)
	ResolveProjectLogRead(ctx context.Context, principal Principal, input FindMCPInput) (ResolvedProject, error)
	// ResolveProjectLogScope is ResolveProjectLogRead for list_recent_tool_calls
	// and search_tool_calls: a member without log:read gets their own scope
	// instead of a refusal. A nil scope means the whole project.
	ResolveProjectLogScope(ctx context.Context, principal Principal, input FindMCPInput) (ResolvedProject, *telemetryrepo.OwnScope, error)
	GetMCPForDiagnostics(ctx context.Context, principal Principal, input GetMCPInput) (MCP, error)
}

// DiagnosticsReader is the complete read contract diagnostics needs. Keeping the
// authorization seam explicit avoids silently accepting a Reader implementation
// that cannot enforce project:read.
type DiagnosticsReader interface {
	Reader
	DiagnosticsProjectReader
}

// DiagnosticsService answers the two overview-first questions: what is this
// project doing, and why is this one MCP not working.
type DiagnosticsService struct {
	db              *pgxpool.Pool
	telemetry       DiagnosticsTelemetryReader
	drilldown       DrilldownTelemetryReader
	toolUsage       ToolUsageBreakdownReader
	userSearch      UserSearchReader
	search          ToolCallSearchReader
	references      *subjectReferenceCodec
	sensitiveBudget OperationBudget
	volume          DrilldownVolumeBudget
	auditor         DrilldownAuditor
	sessions        ProjectOverviewSessionReader
	sessionCapture  FeatureChecker
	reader          DiagnosticsReader
	readiness       *ReadinessService
	budget          OperationBudget
	identityGate    CanonicalIdentityGate
	// connections reads who cannot connect to a server; nil reports the connection side as not checked.
	connections *ConnectionHealthService
	// authz decides which gateway names a caller's tool calls may carry; nil
	// gives project gateways and agents the caller does not own the neutral
	// name, while the organization gateway and owned agents keep theirs.
	authz *authz.Engine
	// demoRule hides other visitors' identities in the demo organization.
	demoRule demoRuleLoader
	now      func() time.Time
}

// NewDiagnosticsService composes the overview-first entry points. The bounded
// drill-down tools are attached separately by WithDrilldown, so a deployment
// that cannot mint subject references serves the overview and withholds the
// row-level reads rather than serving them unbound.
func NewDiagnosticsService(db *pgxpool.Pool, telemetry DiagnosticsTelemetryReader, sessionCapture FeatureChecker, reader DiagnosticsReader, readiness *ReadinessService, budget OperationBudget) *DiagnosticsService {
	var sessions ProjectOverviewSessionReader
	if db != nil {
		sessions = chatrepo.New(db)
	}
	return &DiagnosticsService{
		db:             db,
		telemetry:      telemetry,
		sessions:       sessions,
		sessionCapture: sessionCapture,
		reader:         reader,
		readiness:      readiness,
		budget:         budget,
		identityGate:   nil,
		authz:          nil,
		demoRule:       postgresDemoRule(db),
		now:            time.Now,
	}
}

// WithAuthorization lets gateway labels name the gateways the caller may read.
func (s *DiagnosticsService) WithAuthorization(engine *authz.Engine) *DiagnosticsService {
	if s != nil {
		s.authz = engine
	}
	return s
}

// WithConnectionHealth lets a diagnosis read who cannot connect to the server.
func (s *DiagnosticsService) WithConnectionHealth(connections *ConnectionHealthService) *DiagnosticsService {
	if s != nil {
		s.connections = connections
	}
	return s
}

// WithCanonicalIdentityGate applies the telemetry service's identity folding
// to user attribution.
func (s *DiagnosticsService) WithCanonicalIdentityGate(gate CanonicalIdentityGate) *DiagnosticsService {
	if s != nil {
		s.identityGate = gate
	}
	return s
}

func (s *DiagnosticsService) canonicalIdentityOrg(ctx context.Context, organizationID string) string {
	if s == nil || s.identityGate == nil {
		return ""
	}
	return s.identityGate.CanonicalOrgFor(ctx, organizationID)
}

// WithDrilldown attaches the bounded drill-down reads. Reference key material
// is required: without it a trace or subject handle could not be bound to the
// caller's organization and session, and the tools stay unavailable rather than
// returning unbound identifiers.
func (s *DiagnosticsService) WithDrilldown(drilldown DrilldownTelemetryReader, referenceKeyMaterial string, sensitiveBudget OperationBudget, volume DrilldownVolumeBudget, auditor DrilldownAuditor) *DiagnosticsService {
	if s == nil || drilldown == nil || !sensitiveBudget.valid() || !volume.valid() || auditor == nil {
		return s
	}
	codec, err := newSubjectReferenceCodec(referenceKeyMaterial)
	if err != nil {
		return s
	}
	s.drilldown = drilldown
	s.references = codec
	s.sensitiveBudget = sensitiveBudget
	s.volume = volume
	s.auditor = auditor
	return s
}

// drilldownValid reports whether the bounded drill-down tools are servable.
func (s *DiagnosticsService) drilldownValid() bool {
	return s.valid() && s.drilldown != nil && s.references != nil && s.sensitiveBudget.valid() && s.volume.valid() && s.auditor != nil
}

func (s *DiagnosticsService) valid() bool {
	return s != nil && s.db != nil && s.telemetry != nil && s.sessions != nil && s.sessionCapture != nil && s.reader != nil && s.budget.valid()
}

// GetProjectOverviewInput asks for one project's activity. It carries no
// filters: the overview is the entry point, and narrowing happens through the
// drill-down tools once it has identified something to look at.
type GetProjectOverviewInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	Window    string `json:"window,omitempty" jsonschema:"observation window: 1h, 24h (default), 7d, or 30d"`
}

// ProjectOverviewServer is one MCP server's share of the project's tool calls.
type ProjectOverviewServer struct {
	// Name is the configured MCP server's name when the reported name resolved
	// to one, and otherwise the name the calling agent used for the server.
	Name string `json:"name"`

	// MCPID is the configured MCP server the calls were attributed to, usable
	// with get_mcp and the diagnostics tools. Empty when no configured server
	// is known by the reported name.
	MCPID string `json:"mcp_id,omitempty"`

	ToolCalls int64 `json:"tool_calls"`
}

// GetProjectOverviewOutput is the Platform subset of the project overview: the
// activity and failure shape of a project, aggregated server-side.
//
// It carries no users, no clients, no tokens, and no cost. Those are either
// personal data this surface does not project or a billing concern that does
// not belong in a diagnostic.
type GetProjectOverviewOutput struct {
	ProjectID string       `json:"project_id"`
	Envelope  DataEnvelope `json:"data"`
	// MetricsMode is the organization's metrics mode, resolved server-side. It
	// is reported because it changes what ActiveUsers counts: chat participants
	// under "session", tool-call actors under "tool_call".
	MetricsMode     string                  `json:"metrics_mode"`
	ToolCalls       int64                   `json:"tool_calls"`
	FailedToolCalls int64                   `json:"failed_tool_calls"`
	ActiveServers   int64                   `json:"active_servers"`
	ActiveUsers     SubjectCount            `json:"active_users"`
	TopServers      []ProjectOverviewServer `json:"top_servers"`
}

func (s *DiagnosticsService) GetProjectOverview(ctx context.Context, principal Principal, input GetProjectOverviewInput) (GetProjectOverviewOutput, error) {
	if !s.valid() {
		return GetProjectOverviewOutput{}, ErrUnavailable
	}
	if input.ProjectID == "" {
		return GetProjectOverviewOutput{}, fmt.Errorf("project_slug is required")
	}
	now := s.now()
	window, err := resolveWindow(input.Window, now, overviewWindowSpec)
	if err != nil {
		return GetProjectOverviewOutput{}, err
	}
	projectUUID, err := uuid.Parse(input.ProjectID)
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("parse project id: %w", err)
	}
	if _, err := s.reader.ResolveProjectRead(ctx, principal, FindMCPInput{ProjectID: input.ProjectID}); err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("authorize project overview: %w", err)
	}
	if err := s.budget.Allow(ctx, principal); err != nil {
		return GetProjectOverviewOutput{}, err
	}

	sessionMode, err := s.sessionCapture(ctx, principal.OrganizationID)
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("resolve organization metrics mode: %w", err)
	}

	projectIDs := []string{input.ProjectID}
	start, end := window.start.UnixNano(), window.end.UnixNano()

	summary, err := s.telemetry.GetOverviewSummary(ctx, telemetryrepo.GetOverviewSummaryParams{
		GramProjectIDs: []string{input.ProjectID},
		TimeStart:      start,
		TimeEnd:        end,
	})
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("read project overview summary: %w", err)
	}
	hostedMCPMatchers, mcpServerMatchers, err := telemetryservice.LoadToolUsageMatchers(ctx, s.db, projectUUID)
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("list project overview MCP servers: %w", err)
	}
	metaMCPMatchers, err := telemetryservice.LoadMetaMCPMatchers(ctx, s.db, s.authz, principal.OrganizationID, projectUUID)
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("list project overview gateways: %w", err)
	}
	counts, err := s.telemetry.GetActiveCounts(ctx, telemetryrepo.GetActiveCountsParams{
		GramProjectID: input.ProjectID,
		TimeStart:     start,
		TimeEnd:       end,
		// SessionMode is deliberately left false. It switches only the
		// active-user expression, and under session capture that value is
		// replaced below by the PostgreSQL chat-participant count.
		SessionMode: false,
	})
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("read project overview active counts: %w", err)
	}
	activeServerCount, err := s.telemetry.GetUnifiedActiveServerCount(ctx, telemetryrepo.GetTopServersParams{
		GramProjectID:     input.ProjectID,
		TimeStart:         start,
		TimeEnd:           end,
		HostedMCPMatchers: hostedMCPMatchers,
		MCPServerMatchers: mcpServerMatchers,
		MetaMCPMatchers:   metaMCPMatchers,
		Limit:             0,
	})
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("read project overview active server count: %w", err)
	}
	servers, err := s.telemetry.GetTopServers(ctx, telemetryrepo.GetTopServersParams{
		GramProjectID:     input.ProjectID,
		TimeStart:         start,
		TimeEnd:           end,
		HostedMCPMatchers: hostedMCPMatchers,
		MCPServerMatchers: mcpServerMatchers,
		MetaMCPMatchers:   metaMCPMatchers,
		Limit:             maxOverviewServers * 5,
	})
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("read project overview top servers: %w", err)
	}
	// Hook telemetry names a server the way the calling agent did, so one
	// configured server arrives as a plugin-routed prefix, a bare slug, a
	// display name, or an id. Folding onto the configured server is what lets
	// the overview's names line up with the ids the other tools take.
	resolver, err := s.serverNameResolver(ctx, principal.OrganizationID, input.ProjectID)
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("resolve project overview server names: %w", err)
	}
	watermark, err := s.telemetry.GetTelemetryWatermark(ctx, telemetryrepo.GetTelemetryWatermarkParams{GramProjectIDs: projectIDs})
	if err != nil {
		return GetProjectOverviewOutput{}, fmt.Errorf("read project overview watermark: %w", err)
	}

	topServers := attributeTopServers(servers, resolver, maxOverviewServers)
	activeServers := boundedCount(activeServerCount)
	var activeUsers int64
	if counts != nil {
		activeUsers = boundedCount(counts.ActiveUsersCount)
	}
	if sessionMode {
		// Under session capture the active-user count is a count of chat
		// participants held in PostgreSQL. Reporting ClickHouse's tool-call
		// actors here would answer a different question than metrics_mode says
		// this number answers. It is read before the envelope is built so a
		// window with chat participants and no tool calls is observed.
		activeUsers, err = s.sessions.GetActiveUserCountByMessages(ctx, chatrepo.GetActiveUserCountByMessagesParams{
			ProjectID: projectUUID,
			TimeStart: conv.ToPGTimestamptz(window.start),
			TimeEnd:   conv.ToPGTimestamptz(window.end),
		})
		if err != nil {
			return GetProjectOverviewOutput{}, fmt.Errorf("read project overview active users: %w", err)
		}
	}
	output := GetProjectOverviewOutput{
		ProjectID: input.ProjectID,
		// A project overview is project-scoped, so the watermark and the result
		// answer for the same scope; observation is still taken from the
		// result rather than inferred from the watermark.
		Envelope:    newDataEnvelope(now, watermarkTime(watermark), window, overviewObserved(summary, activeServers, topServers, activeUsers)),
		MetricsMode: metricsMode(sessionMode),
		ActiveUsers: NewSubjectCount(activeUsers),
		TopServers:  topServers,
	}
	if summary != nil {
		output.ToolCalls = boundedCount(summary.TotalToolCalls)
		output.FailedToolCalls = boundedCount(summary.FailedToolCalls)
	}
	output.ActiveServers = activeServers
	return output, nil
}

// overviewObserved reports whether the window holds any observation the
// overview goes on to report. The gateway summary counts proxied and hosted
// calls; hook-observed servers reach the overview through the unified active
// server count and top-server list; under session capture the active-user count
// is chat participants, whom no tool-call read sees. The counts passed here are
// exactly those the overview reports, so no_observations is never asserted
// beside a nonzero metric.
func overviewObserved(summary *telemetryrepo.OverviewSummary, activeServers int64, topServers []ProjectOverviewServer, activeUsers int64) bool {
	if summary != nil && (summary.TotalToolCalls > 0 || summary.FailedToolCalls > 0) {
		return true
	}
	return activeServers > 0 || activeUsers > 0 || len(topServers) > 0
}

// GetMCPDiagnosticsInput names one configured MCP, using the same identity
// find_mcp and get_mcp return.
type GetMCPDiagnosticsInput struct {
	ProjectSlug string `json:"project_slug" jsonschema:"the project's slug, as list_projects returns it"`
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`
	MCPID     string `json:"mcp_id" jsonschema:"configured MCP server ID as returned by find_mcp, get_mcp, or get_project_overview, with no prefix. Never a gateway ID: a gateway is not an MCP server"`
	Window    string `json:"window,omitempty" jsonschema:"observation window: 1h (default) or 24h"`
}

// MCPOutcomeSummary is a server's calls in the window, already summed per
// outcome class. There is no per-bucket series: an external MCP client has no
// scratch compute to add one up with.
type MCPOutcomeSummary struct {
	Total        int64 `json:"total"`
	Success      int64 `json:"success"`
	Unauthorized int64 `json:"unauthorized"`
	ClientError  int64 `json:"client_error"`
	ServerError  int64 `json:"server_error"`
	Failed       int64 `json:"failed"`
	Blocked      int64 `json:"blocked"`
	Unknown      int64 `json:"unknown"`
}

// MCPClientEvidence is what one client reported about its own calls. The name
// is self-reported by that client and is evidence, not a dimension: nothing in
// this surface lets a caller filter or group by it.
type MCPClientEvidence struct {
	Client   string `json:"client"`
	Calls    int64  `json:"calls"`
	Failures int64  `json:"failures"`
}

// MCPDiagnosticsReadiness is the latest server-side readiness result, with the
// freshness that decides whether it can exonerate anything.
type MCPDiagnosticsReadiness struct {
	State         string         `json:"state"`
	EvidenceCode  string         `json:"evidence_code,omitempty"`
	SetupCategory SetupCategory  `json:"setup_category,omitempty"`
	Freshness     string         `json:"freshness"`
	CheckedAt     string         `json:"checked_at,omitempty"`
	Actions       []RepairAction `json:"actions"`
}

type GetMCPDiagnosticsOutput struct {
	ProjectID string       `json:"project_id"`
	MCPID     string       `json:"mcp_id"`
	Envelope  DataEnvelope `json:"data"`

	Readiness MCPDiagnosticsReadiness `json:"readiness"`
	Outcomes  MCPOutcomeSummary       `json:"outcomes"`
	// OrganizationOutcomes is the same summary across the organization's
	// projects. It is what makes the scope check answerable server-side.
	OrganizationOutcomes MCPOutcomeSummary `json:"organization_outcomes"`
	// OrganizationOutcomesPartial reports that the comparison did not cover every
	// organization project because RBAC filtered the list or maxOverviewProjects
	// truncated it. When true, attribution scope remains unknown.
	OrganizationOutcomesPartial bool                `json:"organization_outcomes_partial"`
	Clients                     []MCPClientEvidence `json:"clients"`
	ClientsTruncated            bool                `json:"clients_truncated"`
	Attribution                 FaultAttribution    `json:"attribution"`
}

func (s *DiagnosticsService) GetMCPDiagnostics(ctx context.Context, principal Principal, input GetMCPDiagnosticsInput) (GetMCPDiagnosticsOutput, error) {
	if !s.valid() {
		return GetMCPDiagnosticsOutput{}, ErrUnavailable
	}
	if input.ProjectID == "" || input.MCPID == "" {
		return GetMCPDiagnosticsOutput{}, fmt.Errorf("project_slug and mcp_id are required")
	}
	now := s.now()
	window, err := resolveWindow(input.Window, now, diagnosticsWindowSpec)
	if err != nil {
		return GetMCPDiagnosticsOutput{}, err
	}

	// Project read is the authorization boundary for delegated diagnostics. The
	// inventory row below proves the named MCP belongs to that authorized project
	// without requiring a separate mcp:read grant.
	mcp, err := s.reader.GetMCPForDiagnostics(ctx, principal, GetMCPInput{ProjectID: input.ProjectID, MCPID: input.MCPID})
	if err != nil {
		return GetMCPDiagnosticsOutput{}, diagnosticsTargetError("resolve diagnostics mcp", err)
	}
	if err := s.budget.Allow(ctx, principal); err != nil {
		return GetMCPDiagnosticsOutput{}, err
	}
	identity, err := s.serverIdentity(ctx, principal.OrganizationID, input.ProjectID, input.MCPID)
	if err != nil {
		return GetMCPDiagnosticsOutput{}, err
	}

	projectIDs, projectsTruncated, err := s.organizationProjectIDs(ctx, principal)
	if err != nil {
		return GetMCPDiagnosticsOutput{}, err
	}
	start, end := window.start.UnixNano(), window.end.UnixNano()

	serverRows, err := s.telemetry.GetMCPOutcomeBreakdown(ctx, identity.outcomeParams(input.ProjectID, start, end))
	if err != nil {
		return GetMCPDiagnosticsOutput{}, fmt.Errorf("read mcp outcome breakdown: %w", err)
	}
	organizationRows, err := s.telemetry.GetMCPOutcomeBreakdown(ctx, telemetryrepo.GetMCPOutcomeBreakdownParams{
		GramProjectIDs:       projectIDs,
		ToolsetSlugs:         nil,
		MCPServerURLSuffixes: nil,
		MCPServerIDs:         nil,
		ToolSources:          nil,
		CanonicalIdentityOrg: "",
		TimeStart:            start,
		TimeEnd:              end,
		Limit:                0,
	})
	if err != nil {
		return GetMCPDiagnosticsOutput{}, fmt.Errorf("read organization outcome breakdown: %w", err)
	}
	watermark, err := s.telemetry.GetTelemetryWatermark(ctx, telemetryrepo.GetTelemetryWatermarkParams{GramProjectIDs: projectIDs})
	if err != nil {
		return GetMCPDiagnosticsOutput{}, fmt.Errorf("read diagnostics watermark: %w", err)
	}

	serverTotals := totalsFromRows(serverRows)
	organizationTotals := totalsFromRows(organizationRows)
	readiness, readinessFound := s.currentReadiness(ctx, principal, mcp)
	normalized := diagnosticsReadiness(mcp, readiness, readinessFound)
	setupCategory := setupCategoryFromReadiness(normalized)
	clients, truncated := clientEvidence(serverRows)

	attribution := attributeFault(readiness, readinessFound, serverTotals, organizationTotals)
	if projectsTruncated {
		// The organization comparison covered a subset, so it cannot support a
		// claim either way about where the pattern lives.
		attribution.Scope = FaultScopeUnknown
	}
	attribution = withConnectionSide(attribution, s.connections.ServerConnectionSide(ctx, principal, input.ProjectID, identity.mcpServerID))

	return GetMCPDiagnosticsOutput{
		ProjectID: input.ProjectID,
		MCPID:     input.MCPID,
		Envelope:  newDataEnvelope(now, watermarkTime(watermark), window, serverTotals.Total > 0),
		Readiness: MCPDiagnosticsReadiness{
			State:         string(normalized.State),
			EvidenceCode:  normalized.EvidenceCode,
			SetupCategory: setupCategory,
			Freshness:     readinessFreshness(readiness, readinessFound),
			CheckedAt:     readinessTimestamp(readiness.CheckedAt),
			Actions:       setupRepairActions(setupCategory, normalized.State),
		},
		Outcomes:                    summaryFromTotals(serverTotals),
		OrganizationOutcomes:        summaryFromTotals(organizationTotals),
		OrganizationOutcomesPartial: projectsTruncated,
		Clients:                     clients,
		ClientsTruncated:            truncated,
		Attribution:                 attribution,
	}, nil
}

// organizationProjectIDs collects the projects the scope comparison spans, and
// reports whether that listing was cut short. It reuses the same listing the
// caller can already read, so the comparison never covers a project the
// principal cannot see.
//
// The truncation flag is returned rather than swallowed: a comparison over an
// unstated subset of an organization reads as a comparison over all of it, and
// would let a partial view assert a scope it cannot support.
func (s *DiagnosticsService) organizationProjectIDs(ctx context.Context, principal Principal) ([]string, bool, error) {
	projects, err := s.reader.ListProjects(ctx, principal, ListProjectsInput{Limit: maxOverviewProjects})
	if err != nil {
		return nil, false, fmt.Errorf("list organization projects: %w", err)
	}
	ids := make([]string, 0, len(projects.Projects))
	for _, project := range projects.Projects {
		ids = append(ids, project.ID)
	}
	return ids, projects.Truncated || projects.authorizationFiltered, nil
}

// currentReadiness loads the persisted readiness result without probing the
// provider or spending the repair budget. A missing registration or an
// unavailable readiness service is reported as "not found", which
// attributeFault treats as no evidence rather than as a healthy result.
func (s *DiagnosticsService) currentReadiness(ctx context.Context, principal Principal, mcp MCP) (Readiness, bool) {
	if s.readiness == nil || mcp.Registration == nil || mcp.Registration.ID == "" || mcp.ProjectSlug == "" {
		return Readiness{}, false
	}
	_, readiness, found, err := s.readiness.CurrentReadiness(ctx, principal, mcp.ProjectSlug, mcp.Registration.ID)
	if err != nil {
		return Readiness{}, false
	}
	return readiness, found
}

// diagnosticsReadiness preserves the inventory's unsupported state for MCPs
// that are not managed by a Platform registration while normalizing missing
// evidence for registered MCPs as a retryable gap.
func diagnosticsReadiness(mcp MCP, readiness Readiness, found bool) Readiness {
	if mcp.Registration == nil || mcp.Registration.ID == "" {
		return Readiness{State: ReadinessUnsupported, EvidenceCode: "readiness_not_managed"}
	}
	return normalizedReadiness(readiness, found)
}

func totalsFromRows(rows []telemetryrepo.MCPOutcomeBreakdownRow) outcomeTotals {
	var totals outcomeTotals
	for _, row := range rows {
		addOutcome(&totals, row.Outcome, boundedCount(row.CallCount))
	}
	return totals
}

// addOutcome accumulates one classified count. An outcome this build does not
// know is counted as unknown rather than dropped, so the totals always add up
// and a new class cannot silently shrink the denominator.
func addOutcome(totals *outcomeTotals, outcome string, count int64) {
	totals.Total += count
	switch outcome {
	case telemetryrepo.MCPOutcomeSuccess:
		totals.Success += count
	case telemetryrepo.MCPOutcomeBlocked:
		totals.Blocked += count
	case telemetryrepo.MCPOutcomeUnauthorized:
		totals.Unauthorized += count
	case telemetryrepo.MCPOutcomeClientError:
		totals.ClientError += count
	case telemetryrepo.MCPOutcomeServerError:
		totals.ServerError += count
	case telemetryrepo.MCPOutcomeFailed:
		totals.Failed += count
	default:
		totals.Unknown += count
	}
}

// summaryFromTotals converts the internal tally into the serialized summary.
// The two types are field-identical on purpose: outcomeTotals is what fault
// attribution reasons over, MCPOutcomeSummary is what a caller receives, and
// keeping them separate stops a JSON tag change from silently altering either.
func summaryFromTotals(totals outcomeTotals) MCPOutcomeSummary {
	return MCPOutcomeSummary(totals)
}

// clientEvidence folds the breakdown to one row per client, ordered by failures
// then calls so the suspect leads. The list is capped and says when it was cut,
// because a silently truncated list reads as complete coverage.
func clientEvidence(rows []telemetryrepo.MCPOutcomeBreakdownRow) ([]MCPClientEvidence, bool) {
	byClient := map[string]*MCPClientEvidence{}
	for _, row := range rows {
		evidence, ok := byClient[row.Client]
		if !ok {
			evidence = &MCPClientEvidence{Client: row.Client}
			byClient[row.Client] = evidence
		}
		count := boundedCount(row.CallCount)
		evidence.Calls += count
		if row.Outcome != telemetryrepo.MCPOutcomeSuccess && row.Outcome != telemetryrepo.MCPOutcomeUnknown && row.Outcome != telemetryrepo.MCPOutcomeBlocked {
			evidence.Failures += count
		}
	}
	clients := make([]MCPClientEvidence, 0, len(byClient))
	for _, evidence := range byClient {
		clients = append(clients, *evidence)
	}
	sort.Slice(clients, func(i, j int) bool {
		if clients[i].Failures != clients[j].Failures {
			return clients[i].Failures > clients[j].Failures
		}
		if clients[i].Calls != clients[j].Calls {
			return clients[i].Calls > clients[j].Calls
		}
		return clients[i].Client < clients[j].Client
	})
	if len(clients) > maxDiagnosticClients {
		return clients[:maxDiagnosticClients], true
	}
	return clients, false
}

// metricsMode names what the overview's counts measure.
func metricsMode(sessionMode bool) string {
	if sessionMode {
		return "session"
	}
	return "tool_call"
}

func nonEmpty(value string) []string {
	if value == "" {
		return nil
	}
	return []string{value}
}

// mcpURLSuffixes is how a hosted MCP appears in the URL a hook-observed client
// called.
func mcpURLSuffixes(mcpSlug string) []string {
	if mcpSlug == "" {
		return nil
	}
	return []string{"/mcp/" + mcpSlug}
}

// boundedCount narrows a ClickHouse unsigned count. Counts of observed events
// never approach the int64 ceiling, and a negative result would be a worse
// answer than a saturated one.
func boundedCount(value uint64) int64 {
	const maxInt64 = uint64(1)<<63 - 1
	if value > maxInt64 {
		return int64(maxInt64)
	}
	return int64(value)
}
