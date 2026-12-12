package platformmcp

import (
	"context"
	"encoding/json"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	telemetryrepo "github.com/speakeasy-api/gram/server/internal/telemetry/repo"
)

// jsonKeys walks a decoded result and returns every key that appears anywhere
// in it, so a leak test asserts on the whole shape rather than the top level.
func jsonKeys(value any) []string {
	var keys []string
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			keys = append(keys, key)
			keys = append(keys, jsonKeys(nested)...)
		}
	case []any:
		for _, nested := range typed {
			keys = append(keys, jsonKeys(nested)...)
		}
	}
	sort.Strings(keys)
	return keys
}

func decodeKeys(t *testing.T, value any) []string {
	t.Helper()

	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	var decoded any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	return jsonKeys(decoded)
}

func TestDelegatedDiagnosticsToolsRequireProjectReadDiscovery(t *testing.T) {
	t.Parallel()

	registrars := []*Registrar{}
	_, unavailable := newServer(nil, nil, nil, "", nil, nil, nil, nil, nil, nil, nil, nil, nil, CatalogDescriptor{})
	registrars = append(registrars, unavailable)
	live := newRegistrar(newTestMCPServer())
	registerDiagnosticsTools(live, nil)
	registerToolUsageSummaryTool(live, nil)
	registerRecentToolCallTools(live, nil)
	registerToolCallSearchTools(live, nil)
	registrars = append(registrars, live)

	for _, registrar := range registrars {
		for _, name := range []string{"get_project_overview", "get_mcp_diagnostics", "get_tool_usage_summary", "list_attribute_keys"} {
			descriptor := descriptorByName(t, registrar, name)
			require.Equal(t, ExternalAuthorizationMember, descriptor.Meta.Authorization)
			require.Equal(t, ProjectScopeExplicit, descriptor.Meta.ProjectScope)
			require.Equal(t, discoveryProjectRead, descriptor.Meta.DiscoveryScopes)
			require.NotNil(t, descriptor.Annotations)
			require.True(t, descriptor.Annotations.ReadOnlyHint)
		}

		// Individual calls are the Tool Logs list: every member sees their own,
		// and log:read widens it at call time rather than at discovery.
		recent := descriptorByName(t, registrar, "list_recent_tool_calls")
		require.Equal(t, ExternalAuthorizationMember, recent.Meta.Authorization)
		require.Equal(t, ProjectScopeExplicit, recent.Meta.ProjectScope)
		require.Empty(t, recent.Meta.DiscoveryScopes)
		require.NotNil(t, recent.Annotations)
		require.True(t, recent.Annotations.ReadOnlyHint)
	}
}

// TestGetProjectOverviewOutput_ProjectsOnlyAllowlistedFields pins the overview's
// serialized shape. The projection is positive: a field that is not listed here
// is not served, so a future addition has to be made deliberately in this test
// before it can reach a caller.
func TestGetProjectOverviewOutput_ProjectsOnlyAllowlistedFields(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	window, err := resolveWindow("24h", now, overviewWindowSpec)
	require.NoError(t, err)

	output := GetProjectOverviewOutput{
		ProjectID:       "00000000-0000-0000-0000-000000000001",
		Envelope:        newDataEnvelope(now, now.Add(-time.Minute), window, true),
		MetricsMode:     "tool_call",
		ToolCalls:       120,
		FailedToolCalls: 4,
		ActiveServers:   3,
		ActiveUsers:     NewSubjectCount(11),
		TopServers:      []ProjectOverviewServer{{Name: "billing", MCPID: "00000000-0000-0000-0000-000000000002", ToolCalls: 40}},
	}

	require.ElementsMatch(t, []string{
		"project_id",
		"data", "queried_at", "data_through", "freshness", "no_observations", "resolved_window", "window", "from", "to",
		"metrics_mode",
		"tool_calls", "failed_tool_calls", "active_servers", "active_users",
		"top_servers", "name", "mcp_id", "tool_calls",
	}, decodeKeys(t, output))
}

// TestGetMCPDiagnosticsOutput_ProjectsOnlyAllowlistedFields does the same for
// the diagnosis. Nothing here carries a prompt, an argument, a result, a
// header, a URL, an email, an external user id, or a raw status code.
func TestGetMCPDiagnosticsOutput_ProjectsOnlyAllowlistedFields(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 21, 12, 0, 0, 0, time.UTC)
	window, err := resolveWindow("7d", now, overviewWindowSpec)
	require.NoError(t, err)

	output := GetMCPDiagnosticsOutput{
		ProjectID: "00000000-0000-0000-0000-000000000001",
		MCPID:     "00000000-0000-0000-0000-000000000002",
		Envelope:  newDataEnvelope(now, now.Add(-time.Minute), window, true),
		Readiness: MCPDiagnosticsReadiness{
			State:         string(ReadinessUnauthorized),
			EvidenceCode:  "provider_authorization_rejected",
			SetupCategory: SetupCategoryProviderAuthorizationRejected,
			Freshness:     "fresh",
			CheckedAt:     now.Format(time.RFC3339),
			Actions:       []RepairAction{{Kind: "continue_dashboard_setup", Label: "Finish this MCP server's source and sign-in setup in the dashboard"}},
		},
		Outcomes:                    MCPOutcomeSummary{Total: 10, Success: 4, Unauthorized: 6},
		OrganizationOutcomes:        MCPOutcomeSummary{Total: 100, Success: 98, ServerError: 2},
		OrganizationOutcomesPartial: false,
		Clients:                     []MCPClientEvidence{{Client: "claude-code", Calls: 6, Failures: 6}},
		ClientsTruncated:            false,
		Attribution: FaultAttribution{
			Fault:               FaultGramConfiguration,
			Reason:              reasonUnauthorizedDominant,
			ReadinessExonerates: false,
			Scope:               FaultScopeServerSpecific,
			Connections: MCPConnectionSide{
				Status: ConnectionSidePeopleFailing, PeopleFailing: 8, ProblemsTotal: 6, ProblemsTruncated: true, Message: "8 people cannot connect to this server now.",
				Problems: []MCPConnectionSideProblem{{ProblemID: "problem-1", Headline: "8 people can't connect", Part: "the app connecting to Speakeasy", PeopleOnServer: 8, Since: "2026-08-21T10:00:00Z", SinceStart: "first_failure"}},
			},
		},
	}

	require.ElementsMatch(t, []string{
		"project_id", "mcp_id",
		"data", "queried_at", "data_through", "freshness", "no_observations", "resolved_window", "window", "from", "to",
		"readiness", "state", "evidence_code", "setup_category", "freshness", "checked_at", "actions", "kind", "label",
		"outcomes", "total", "success", "unauthorized", "client_error", "server_error", "failed", "blocked", "unknown",
		"organization_outcomes", "total", "success", "unauthorized", "client_error", "server_error", "failed", "blocked", "unknown",
		"organization_outcomes_partial",
		"clients", "client", "calls", "failures",
		"clients_truncated",
		"attribution", "fault", "reason", "readiness_exonerates", "scope",
		"connections", "status", "people_failing", "problems_total", "problems_truncated", "message",
		"problems", "problem_id", "headline", "part", "people_on_server", "since", "since_start",
	}, decodeKeys(t, output))
}

type diagnosticsProjectReader struct {
	output ListProjectsOutput
}

func (r diagnosticsProjectReader) ListProjects(context.Context, Principal, ListProjectsInput) (ListProjectsOutput, error) {
	return r.output, nil
}

func (diagnosticsProjectReader) FindMCP(context.Context, Principal, FindMCPInput) (FindMCPOutput, error) {
	return FindMCPOutput{}, nil
}

func (diagnosticsProjectReader) GetMCP(context.Context, Principal, GetMCPInput) (MCP, error) {
	return MCP{}, nil
}

func (diagnosticsProjectReader) ResolveProjectRead(context.Context, Principal, FindMCPInput) (ResolvedProject, error) {
	return ResolvedProject{}, nil
}

func (diagnosticsProjectReader) ResolveProjectLogRead(context.Context, Principal, FindMCPInput) (ResolvedProject, error) {
	return ResolvedProject{}, nil
}

func (diagnosticsProjectReader) ResolveProjectLogScope(context.Context, Principal, FindMCPInput) (ResolvedProject, *telemetryrepo.OwnScope, error) {
	return ResolvedProject{}, nil, nil
}

func (diagnosticsProjectReader) GetMCPForDiagnostics(context.Context, Principal, GetMCPInput) (MCP, error) {
	return MCP{}, nil
}

func TestOrganizationProjectIDsReportsPermissionFilteredScopeAsPartial(t *testing.T) {
	t.Parallel()

	service := &DiagnosticsService{reader: diagnosticsProjectReader{output: ListProjectsOutput{
		Projects:              []Project{{ID: "visible-project"}},
		authorizationFiltered: true,
	}}}

	ids, partial, err := service.organizationProjectIDs(t.Context(), Principal{})
	require.NoError(t, err)
	require.Equal(t, []string{"visible-project"}, ids)
	require.True(t, partial)
}

func TestDiagnosticsReadinessKeepsUnmanagedMCPUnsupportedWithoutRetry(t *testing.T) {
	t.Parallel()

	readiness := diagnosticsReadiness(MCP{Registration: nil}, Readiness{}, false)
	category := setupCategoryFromReadiness(readiness)

	require.Equal(t, ReadinessUnsupported, readiness.State)
	require.Equal(t, "readiness_not_managed", readiness.EvidenceCode)
	require.Empty(t, category)
	require.Empty(t, setupRepairActions(category, readiness.State))
}

func TestDiagnosticsReadinessKeepsMissingRegisteredEvidenceRetryable(t *testing.T) {
	t.Parallel()

	readiness := diagnosticsReadiness(MCP{Registration: &MCPRegistration{ID: "registration"}}, Readiness{}, false)
	category := setupCategoryFromReadiness(readiness)

	require.Equal(t, ReadinessDegraded, readiness.State)
	require.Equal(t, SetupCategoryTemporarilyUnavailable, category)
	require.Equal(t, []RepairAction{{Kind: "retry_readiness", Label: "Check again whether this MCP server is working"}}, setupRepairActions(category, readiness.State))
}

func TestMetricsMode_NamesWhatTheCountsMeasure(t *testing.T) {
	t.Parallel()

	require.Equal(t, "session", metricsMode(true))
	require.Equal(t, "tool_call", metricsMode(false))
}

func TestTotalsFromRows_SumsPerOutcomeClass(t *testing.T) {
	t.Parallel()

	totals := totalsFromRows([]telemetryrepo.MCPOutcomeBreakdownRow{
		{Client: "claude-code", Outcome: telemetryrepo.MCPOutcomeSuccess, CallCount: 10},
		{Client: "claude-code", Outcome: telemetryrepo.MCPOutcomeUnauthorized, CallCount: 3},
		{Client: telemetryrepo.MCPClientUnattributed, Outcome: telemetryrepo.MCPOutcomeServerError, CallCount: 2},
		{Client: telemetryrepo.MCPClientUnattributed, Outcome: telemetryrepo.MCPOutcomeClientError, CallCount: 1},
		{Client: "cursor", Outcome: telemetryrepo.MCPOutcomeFailed, CallCount: 4},
		// An outcome this build does not know classifies as unknown rather
		// than being dropped, so the totals still add up.
		{Client: "cursor", Outcome: "something-new", CallCount: 5},
	})

	require.Equal(t, outcomeTotals{Total: 25, Success: 10, Unauthorized: 3, ClientError: 1, ServerError: 2, Failed: 4, Unknown: 5}, totals)
	require.Equal(t, int64(10), totals.failures())
}

func TestClientEvidence_OrdersSuspectsFirstAndReportsTruncation(t *testing.T) {
	t.Parallel()

	rows := []telemetryrepo.MCPOutcomeBreakdownRow{
		{Client: "quiet", Outcome: telemetryrepo.MCPOutcomeSuccess, CallCount: 50},
		{Client: "noisy", Outcome: telemetryrepo.MCPOutcomeSuccess, CallCount: 1},
		{Client: "noisy", Outcome: telemetryrepo.MCPOutcomeUnauthorized, CallCount: 9},
	}

	clients, truncated := clientEvidence(rows)
	require.False(t, truncated)
	require.Equal(t, []MCPClientEvidence{
		{Client: "noisy", Calls: 10, Failures: 9},
		{Client: "quiet", Calls: 50, Failures: 0},
	}, clients)

	// A cut list says it was cut: a silently truncated list reads as complete
	// coverage of the clients calling this server.
	var many []telemetryrepo.MCPOutcomeBreakdownRow
	for index := range maxDiagnosticClients + 3 {
		many = append(many, telemetryrepo.MCPOutcomeBreakdownRow{
			Client:    string(rune('a' + index)),
			Outcome:   telemetryrepo.MCPOutcomeUnauthorized,
			CallCount: uint64(index + 1),
		})
	}
	capped, truncated := clientEvidence(many)
	require.True(t, truncated)
	require.Len(t, capped, maxDiagnosticClients)
}

// TestClientEvidence_UnknownOutcomesAreNotFailures pins that an outcome the
// server could not classify is not counted against a client. Charging a client
// for a call nobody could classify would manufacture a suspect.
func TestClientEvidence_UnknownOutcomesAreNotFailures(t *testing.T) {
	t.Parallel()

	clients, _ := clientEvidence([]telemetryrepo.MCPOutcomeBreakdownRow{
		{Client: "claude-code", Outcome: telemetryrepo.MCPOutcomeUnknown, CallCount: 7},
	})
	require.Equal(t, []MCPClientEvidence{{Client: "claude-code", Calls: 7, Failures: 0}}, clients)
}

func TestMCPURLSuffixes_OnlyWhenSlugKnown(t *testing.T) {
	t.Parallel()

	require.Nil(t, mcpURLSuffixes(""))
	require.Equal(t, []string{"/mcp/billing"}, mcpURLSuffixes("billing"))
	require.Nil(t, nonEmpty(""))
	require.Equal(t, []string{"billing"}, nonEmpty("billing"))
}
