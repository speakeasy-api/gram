package demoseed

import (
	"strconv"
	"time"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
)

// healthPeopleTools are the tools each connection health server's callers
// use, by healthServers key.
var healthPeopleTools = map[string][]string{
	"github":  {"search_issues", "get_issue", "create_comment", "get_file"},
	"linear":  {"list_issues", "get_issue", "update_issue", "create_issue"},
	"notion":  {"search_pages", "list_notes", "add_note"},
	"wiki":    {"search_pages", "whoami"},
	"support": {"lookup_ticket", "post_message"},
}

// healthHookSources maps a sign-in's client family to the gram.hook.source
// its coding agent's hooks report. Families missing here emit no hook rows.
var healthHookSources = map[string]string{
	mcpconnectionattempts.FamilyClaudeCode: "claude-code",
	mcpconnectionattempts.FamilyCursor:     "cursor",
	mcpconnectionattempts.FamilyCodexCLI:   "codex",
}

// healthPeopleCalls is how many tool calls each person made.
const healthPeopleCalls = 10

// chHealthPeopleRows are the tool calls the people signing in through the
// connection health sign-in made with that sign-in: each call is the
// server's own tool_call row (so GitHub, Jira, Confluence, Internal Wiki and
// Support Desk show traffic like the other servers) and, for coding agents
// with hooks, the agent's PostToolUse hook row (the agent-surface row People
// activity reads, keyed by the person's email). A person's latest call is when their current sign-in
// was last used, so their activity agrees with the sign-in's Connections tab.
func (s *seeder) chHealthPeopleRows() []chTelemetryRow {
	// A person who signed out everywhere holds no sign-in, so their latest ended one counts.
	lastUsed, lastEnded := map[string]time.Time{}, map[string]time.Time{}
	for _, sess := range s.healthSessions() {
		latest := lastUsed
		if sess.deleted != nil {
			latest = lastEnded
		}
		if sess.lastUsed.After(latest[sess.userID]) {
			latest[sess.userID] = sess.lastUsed
		}
	}
	for userID, t := range lastEnded {
		if _, ok := lastUsed[userID]; !ok {
			lastUsed[userID] = t
		}
	}
	rows := make([]chTelemetryRow, 0, 2*healthPeopleCalls*len(healthPeople))
	for _, p := range healthPeople {
		last, ok := lastUsed[s.userID(p.handle())]
		if !ok {
			continue
		}
		email := s.email(p.handle())
		// Only coding agents with hooks installed report a hook row; ChatGPT
		// and VS Code sign-ins send the server's tool_call row alone.
		hookSource, hasHooks := healthHookSources[p.family]
		// Calls through the gateway reach its members; the rest go straight
		// to the person's own servers.
		var targets []string
		viaGateway := map[string]bool{}
		for _, key := range p.servers {
			if key == healthGatewayKey {
				for _, m := range healthGatewayMembers {
					targets = append(targets, m)
					viaGateway[m] = true
				}
				continue
			}
			targets = append(targets, key)
		}
		ts := last
		for j := range healthPeopleCalls {
			if j > 0 {
				ts = ts.Add(-time.Duration(6+hash64("healthgap", p.key, j)%40) * time.Hour)
			}
			key := targets[hash64("healthsrv", p.key, j)%uint64(len(targets))]
			srv := healthServerByKey(key)
			tools := healthPeopleTools[key]
			tool := tools[hash64("healthtool", p.key, j)%uint64(len(tools))]
			remote := s.det("health-remote-" + key).String()
			server := s.healthServerID(key).String()
			toolURN := "tools:externalmcp:" + remote + ":" + tool
			status := chIf(hash64("healthstatus", p.key, j)%15 == 0, "502", "200")
			nano := ts.UnixNano()
			suffix := p.key + "-" + strconv.Itoa(j)

			attrs := `{"gram.tool.urn":"` + toolURN + `"` +
				`,"gram.tool.name":"` + tool + `"` +
				`,"gram.event.source":"tool_call"` +
				`,"gram.mcp_server.id":"` + server + `"` +
				`,"gram.remote_mcp_server.id":"` + remote + `"` +
				`,"gram.tool_call.source":"` + remote + `"`
			endpoint := s.spec.OrgSlug + "-" + srv.slug
			if viaGateway[key] {
				attrs += `,"gram.meta_mcp_server.id":"` + s.healthGateway().String() + `"`
				endpoint = s.spec.OrgSlug + "-engineering-tools"
			}
			attrs += `,"http.response.status_code":` + status +
				`,"http.server.request.duration":` + chfRound3(0.1+float64(hash64("healthdur", p.key, j)%150)/100) +
				`,"gram.project.id":"` + s.projectID().String() + `"` +
				`,"user.email":"` + email + `"` +
				`,"gram.external_user.id":"` + email + `"}`
			rows = append(rows, chTelemetryRow{
				timeNano:     nano,
				observedNano: nano,
				severity:     "INFO",
				body:         "Tool call: " + tool,
				traceID:      s.chTrace("healthcall-" + suffix),
				attributes:   attrs,
				resource:     s.chResource(),
				urn:          toolURN,
				service:      "gram-server",
				chatID:       nil,
			})

			if !hasHooks {
				continue
			}
			// The agent's hook fires once the call returns.
			hookNano := nano + int64(time.Second)
			endpointURL := s.serverURL.JoinPath("mcp", endpoint).String()
			failed := status != "200"
			rows = append(rows, chTelemetryRow{
				timeNano:     hookNano,
				observedNano: hookNano,
				severity:     "INFO",
				body:         "Hook: PostToolUse " + tool,
				traceID:      s.chTrace("healthhook-" + suffix),
				attributes: `{"gram.event.source":"hook"` +
					`,"gram.hook.source":"` + hookSource + `"` +
					`,"gram.hook.event":"` + chIf(failed, "PostToolUseFailure", "PostToolUse") + `"` +
					`,"gram.tool.name":"` + tool + `"` +
					`,"gram.mcp.match":"` + endpointURL + `"` +
					`,"gram.mcp.server_url":"` + endpointURL + `"` +
					chIf(failed, `,"gram.hook.error":"upstream returned 502"`, `,"gen_ai.tool.call.result":"ok"`) +
					`,"gen_ai.tool.call.id":"call_demo_health_` + suffix + `"` +
					`,"gram.project.id":"` + s.projectID().String() + `"` +
					`,"user.email":"` + email + `"}`,
				resource: s.chResource(),
				urn:      "",
				service:  "",
				chatID:   nil,
			})
		}
	}
	return rows
}
