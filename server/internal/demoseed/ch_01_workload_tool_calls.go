package demoseed

import (
	"strconv"
	"time"
)

// workloadToolCallCount is how many gateway tool calls the payments CI
// workload makes in the demo window.
const workloadToolCallCount = 12

// chWorkloadToolCallRows are gateway tool calls the Acme CI payments pipeline
// made as the release agent it is assigned to (workload-assignment-1). They
// carry what the server records for a workload session
// (contextvalues.ActorTelemetryAttributes): the agent as actor, so Tool Logs
// and the agent's page count the call as the agent's, and the workload's own
// issuer and subject, so the call stays traceable to the pipeline. No person
// is involved: there is no user.email, no authorizer and no chat, and the
// call reaches the gateway directly rather than through a coding agent hook.
func (s *seeder) chWorkloadToolCallRows() []chTelemetryRow {
	agentID := s.det("managed-agent-1").String()
	issuerID := s.det("workload-issuer-1").String()
	tools := []string{"list_deploys", "check_health", "get_metrics", "fetch_traces"}
	rows := make([]chTelemetryRow, 0, workloadToolCallCount)
	for number := range workloadToolCallCount {
		i := number + 1
		toolName := tools[hash64("workloadtool", number)%uint64(len(tools))]
		// A pipeline run every few hours over the last week, the newest today.
		ts := s.now.UTC().Add(-time.Duration(1+number*13) * time.Hour).Add(-time.Duration(hash64("workloadgap", number)%1800) * time.Second).UnixNano()
		failed := hash64("workloaderr", number)%6 == 0
		rows = append(rows, chTelemetryRow{
			timeNano:     ts,
			observedNano: ts,
			severity:     "INFO",
			body:         "Tool call: " + toolName,
			traceID:      s.chTrace("workload-tooltrace-" + strconv.Itoa(i)),
			attributes: `{"gram.tool.urn":"` + toolURN(toolName) + `"` +
				`,"gram.tool.name":"` + toolName + `"` +
				`,"gram.event.source":"tool_call"` +
				`,"gram.authorization.actor.type":"agent"` +
				`,"gram.authorization.actor.id":"` + agentID + `"` +
				`,"gram.workload_issuer.id":"` + issuerID + `"` +
				`,"gram.workload.subject":"` + demoPaymentsSubject + `"` +
				`,"gram.toolset.slug":"openapi-server"` +
				`,"gram.mcp_server.id":"` + s.toolset1().String() + `"` +
				`,"http.response.status_code":` + chIf(failed, "500", "200") +
				`,"gram.outcome":"` + chIf(failed, "error", "ok") + `"` +
				`,"http.server.request.duration":` + chRound(0.08+float64(hash64("workloaddur", number)%120)/100, 3) +
				`,"gram.project.id":"` + s.projectID().String() + `"}`,
			resource: s.chResource(),
			urn:      toolURN(toolName),
			service:  "gram-mcp-gateway",
			chatID:   nil,
		})
	}
	return rows
}
