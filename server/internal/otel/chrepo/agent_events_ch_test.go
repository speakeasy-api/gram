package chrepo

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestInsertAgentEvents(t *testing.T) {
	t.Parallel()

	conn := newTestClickhouse(t)
	queries := New(conn)
	orgID := "org-" + uuid.NewString()
	now := time.Now().UnixNano()

	row := func(recordID, eventID, eventType string, roles []string) AgentEventRow {
		return AgentEventRow{
			OrganizationID:     orgID,
			ProjectID:          "project-1",
			OccurredAtUnixNano: now,
			ObservedAtUnixNano: now,
			RecordID:           recordID,
			SessionID:          "session-1",
			TurnID:             "turn-1",
			EventID:            eventID,
			EventType:          eventType,
			RawEventName:       "api_request",
			Source:             "claude-code",
			Provider:           "anthropic",
			Surface:            "claude-code",
			Product:            "claude-code",
			Client:             "desktop",
			UserID:             "",
			UserEmail:          "dev@example.com",
			ExternalUserID:     "acct-1",
			AgentID:            "agent-1",
			AccountType:        "",
			BillingMode:        "",
			ExternalOrgID:      "",
			DeviceID:           "",
			DepartmentName:     "Platform",
			DivisionName:       "",
			JobTitle:           "",
			EmployeeType:       "",
			CostCenterName:     "",
			Roles:              roles,
			Groups:             nil,
			Model:              "claude-sonnet-4",
			QuerySource:        "",
			SkillName:          "",
			AgentName:          "",
			MCPServerName:      "",
			MCPToolName:        "",
			ToolName:           "",
			Outcome:            "ok",
			DurationNano:       1_500_000_000,
			InputTokens:        120,
			OutputTokens:       30,
			CacheReadTokens:    5,
			CacheWriteTokens:   7,
			CostUSD:            0.0125,
			ResourceAttributes: `{"service":{"name":"claude-code"}}`,
			ScopeAttributes:    `{}`,
		}
	}

	t.Run("it writes every column and reads them back", func(t *testing.T) {
		t.Parallel()
		err := queries.InsertAgentEvents(t.Context(), []AgentEventRow{
			row("record-1", "record-1", "api_request", []string{"admin", "member"}),
			row("record-2", "toolu_1", "tool_call_result", nil),
		})
		require.NoError(t, err)

		rows, err := conn.Query(t.Context(), `
			SELECT record_id, event_id, event_type, roles, cost_usd, input_tokens, department_name,
			       toString(resource_attributes.service.name), duration_nano, product, client, agent_id
			FROM agent_events
			WHERE organization_id = ? AND record_id IN ('record-1', 'record-2')
			ORDER BY record_id
		`, orgID)
		require.NoError(t, err)
		defer func() { require.NoError(t, rows.Close()) }()

		type got struct {
			recordID, eventID, eventType, department, nested string
			product, client, agentID                         string
			roles                                            []string
			cost                                             float64
			inputTokens, durationNano                        int64
		}
		var out []got
		for rows.Next() {
			var g got
			require.NoError(t, rows.Scan(&g.recordID, &g.eventID, &g.eventType, &g.roles, &g.cost, &g.inputTokens, &g.department, &g.nested, &g.durationNano, &g.product, &g.client, &g.agentID))
			out = append(out, g)
		}
		require.NoError(t, rows.Err())

		require.Len(t, out, 2)
		require.Equal(t, "record-1", out[0].recordID)
		require.Equal(t, "record-1", out[0].eventID)
		require.Equal(t, "api_request", out[0].eventType)
		require.Equal(t, []string{"admin", "member"}, out[0].roles)
		require.InDelta(t, 0.0125, out[0].cost, 1e-9)
		require.Equal(t, int64(120), out[0].inputTokens)
		require.Equal(t, "Platform", out[0].department)
		require.Equal(t, "claude-code", out[0].nested, "JSON resource attributes are queryable by path")
		require.Equal(t, int64(1_500_000_000), out[0].durationNano)
		require.Equal(t, "claude-code", out[0].product)
		require.Equal(t, "desktop", out[0].client)
		require.Equal(t, "agent-1", out[0].agentID)
		require.Equal(t, "toolu_1", out[1].eventID)
		require.Empty(t, out[1].roles, "a nil slice lands as an empty array")
	})

	t.Run("it leaves the content columns at their defaults", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, queries.InsertAgentEvents(t.Context(), []AgentEventRow{
			row("record-content", "record-content", "api_request", nil),
		}))

		var text, outcomeMessage, inputContent, outputContent, attributes string
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT text, outcome_message, input_content, output_content, toJSONString(attributes)
			FROM agent_events
			WHERE organization_id = ? AND record_id = 'record-content'
		`, orgID).Scan(&text, &outcomeMessage, &inputContent, &outputContent, &attributes))

		require.Empty(t, text)
		require.Empty(t, outcomeMessage)
		require.Empty(t, inputContent)
		require.Empty(t, outputContent)
		require.JSONEq(t, `{}`, attributes)
	})

	t.Run("it still folds tool calls into tool_calls", func(t *testing.T) {
		t.Parallel()
		call := row("record-tool", "toolu_fold", "tool_call_result", nil)
		call.ToolName = "Bash"
		call.MCPServerName = "github"
		call.MCPToolName = "create_issue"
		call.SkillName = "triage"
		require.NoError(t, queries.InsertAgentEvents(t.Context(), []AgentEventRow{call}))

		var toolName, mcpServer, mcpTool, skill, session, email, surface, product, client, agentID, status string
		var duration int64
		require.NoError(t, conn.QueryRow(t.Context(), `
			SELECT argMaxIfMerge(tool_name), argMaxIfMerge(mcp_server_name), argMaxIfMerge(mcp_tool_name),
			       argMaxIfMerge(skill_name), argMaxIfMerge(session_id), argMaxIfMerge(user_email),
			       argMaxIfMerge(surface), argMaxIfMerge(product), argMaxIfMerge(client),
			       argMaxIfMerge(agent_id), argMaxIfMerge(status), argMaxIfMerge(duration_nano)
			FROM tool_calls
			WHERE organization_id = ? AND project_id = 'project-1' AND event_id = 'toolu_fold'
			GROUP BY organization_id, project_id, event_id
		`, orgID).Scan(&toolName, &mcpServer, &mcpTool, &skill, &session, &email, &surface, &product, &client, &agentID, &status, &duration))

		require.Equal(t, "Bash", toolName)
		require.Equal(t, "github", mcpServer)
		require.Equal(t, "create_issue", mcpTool)
		require.Equal(t, "triage", skill)
		require.Equal(t, "session-1", session)
		require.Equal(t, "dev@example.com", email)
		require.Equal(t, "claude-code", surface)
		require.Equal(t, "claude-code", product)
		require.Equal(t, "desktop", client)
		require.Equal(t, "agent-1", agentID)
		require.Equal(t, "ok", status)
		require.Equal(t, int64(1_500_000_000), duration)
	})

	t.Run("it is a no-op for an empty batch", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, queries.InsertAgentEvents(t.Context(), nil))
	})
}
