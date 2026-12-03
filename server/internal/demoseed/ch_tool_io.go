package demoseed

import (
	"strings"
)

// chWithToolIO gives a tool call row its arguments, and a finished call its
// result, when the family that built it wrote neither. The demo org records
// tool I/O (the tool_io_logs feature is on), so a call row without a payload
// would read in the log detail sheet as withheld by a setting the logs
// settings page shows enabled. Both telemetry insert paths run every row
// through this; rows that already carry arguments, and rows that are not a
// named tool call, pass through untouched. salt varies the ids and numbers.
func chWithToolIO(attrs, salt string) string {
	name := chAttrString(attrs, "gram.tool.name")
	if name == "" || strings.Contains(attrs, `"gen_ai.tool.call.arguments"`) || !strings.HasSuffix(attrs, "}") {
		return attrs
	}
	ioID := md5Hex("toolio-" + salt)[:8]
	ioMag := hash64("toolio-mag", salt) % 900
	args, result := chAnyToolIO(name, ioID, ioMag)
	extra := `,"gen_ai.tool.call.arguments":"` + args + `"`
	// A blocked call never ran, and a failed hook carries its error instead.
	finished := !strings.Contains(attrs, `"gen_ai.tool.call.result"`) &&
		!strings.Contains(attrs, `"gram.hook.error"`) &&
		!strings.Contains(attrs, `"gram.hook.block_reason"`) &&
		!strings.Contains(attrs, `"gram.hook.event":"PreToolUse"`)
	if finished {
		if strings.Contains(attrs, `"http.response.status_code":5`) {
			result = chToolResult(name, true, ioID, ioMag)
		}
		extra += `,"gen_ai.tool.call.result":"` + result + `"`
	}
	return attrs[:len(attrs)-1] + extra + "}"
}

// chAttrString reads a string attribute out of a flat attributes document.
func chAttrString(attrs, key string) string {
	prefix := `"` + key + `":"`
	_, rest, ok := strings.Cut(attrs, prefix)
	if !ok {
		return ""
	}
	value, _, ok := strings.Cut(rest, `"`)
	if !ok {
		return ""
	}
	return value
}

// chAnyToolIO is the arguments and successful result of any tool the seed
// calls, escaped like chToolArgs. The payments tools reuse chToolArgs.
func chAnyToolIO(name, ioID string, ioMag uint64) (string, string) {
	n := chItoa(ioMag)
	issue := `ENG-` + chItoa(1000+ioMag)
	switch name {
	case "search_logs", "get_metrics", "query_db", "get_customer", "list_deploys",
		"process_refund", "fetch_traces", "check_health":
		return chToolArgs(name, ioID, ioMag), chToolResult(name, false, ioID, ioMag)
	case "create_charge":
		return `{\"customer_id\":\"cus_` + ioID + `\",\"amount_cents\":` + chItoa(1500+ioMag*5) + `,\"currency\":\"usd\"}`,
			`{\"charge_id\":\"ch_` + ioID + `\",\"status\":\"succeeded\"}`
	case "create_comment":
		return `{\"issue_id\":\"` + issue + `\",\"body\":\"Linked the failing deploy and the rollback plan.\"}`,
			`{\"comment_id\":\"cmt_` + ioID + `\"}`
	case "create_issue":
		return `{\"team\":\"Platform\",\"title\":\"Elevated 5xx on payments-api after deploy\",\"priority\":2}`,
			`{\"issue_id\":\"` + issue + `\",\"state\":\"Triage\"}`
	case "get_issue", "delete_issue":
		return `{\"issue_id\":\"` + issue + `\"}`,
			chIf(name == "get_issue", `{\"issue_id\":\"`+issue+`\",\"state\":\"In Progress\",\"assignee\":\"platform-oncall\"}`, `{\"deleted\":true}`)
	case "update_issue":
		return `{\"issue_id\":\"` + issue + `\",\"state\":\"Done\"}`,
			`{\"issue_id\":\"` + issue + `\",\"state\":\"Done\"}`
	case "list_issues", "search_issues":
		return chIf(name == "list_issues", `{\"team\":\"Platform\",\"state\":\"open\",\"limit\":25}`, `{\"query\":\"refund timeout\",\"limit\":20}`),
			`{\"issues\":` + chItoa(1+ioMag%25) + `}`
	case "list_teams":
		return `{}`, `{\"teams\":` + chItoa(3+ioMag%6) + `}`
	case "list_servers":
		return `{}`, `{\"servers\":` + chItoa(4+ioMag%6) + `}`
	case "describe_server", "describe_tools":
		return `{\"server\":\"linear\"}`, `{\"tools\":` + chItoa(6+ioMag%20) + `}`
	case "execute_tool":
		return `{\"server\":\"linear\",\"tool\":\"list_issues\",\"arguments\":{\"limit\":10}}`,
			`{\"issues\":` + chItoa(1+ioMag%10) + `}`
	case "echo":
		return `{\"message\":\"ping ` + ioID + `\"}`, `{\"message\":\"ping ` + ioID + `\"}`
	case "whoami":
		return `{}`, `{\"authenticated\":true}`
	case "get_file":
		return `{\"path\":\"services/payments/refunds.ts\"}`, `{\"bytes\":` + chItoa(2000+ioMag*11) + `}`
	case "list_errors":
		return `{\"project\":\"payments-api\",\"limit\":25}`, `{\"errors\":` + chItoa(ioMag%25) + `}`
	case "list_notes":
		return `{\"limit\":20}`, `{\"notes\":` + chItoa(1+ioMag%20) + `}`
	case "add_note":
		return `{\"title\":\"Incident follow-up\",\"body\":\"Raise the refund webhook retry window.\"}`,
			`{\"note_id\":\"note_` + ioID + `\"}`
	case "list_zones":
		return `{\"limit\":50}`, `{\"zones\":` + chItoa(2+ioMag%12) + `}`
	case "lookup_ticket":
		return `{\"ticket_id\":\"SUP-` + chItoa(4000+ioMag) + `\"}`, `{\"status\":\"open\",\"priority\":\"high\"}`
	case "notion-create-pages":
		return `{\"parent\":\"Runbooks\",\"title\":\"Refund escalation checklist\"}`, `{\"page_id\":\"` + ioID + `\"}`
	case "notion-delete-pages":
		return `{\"page_id\":\"` + ioID + `\"}`, `{\"deleted\":true}`
	case "notion-fetch":
		return `{\"id\":\"` + ioID + `\"}`, `{\"title\":\"Payments on-call runbook\",\"blocks\":` + chItoa(10+ioMag%60) + `}`
	case "notion-get-comments":
		return `{\"page_id\":\"` + ioID + `\"}`, `{\"comments\":` + chItoa(ioMag%12) + `}`
	case "notion-get-users":
		return `{}`, `{\"users\":` + chItoa(8+ioMag%30) + `}`
	case "notion-search", "search_pages":
		return `{\"query\":\"refund policy\"}`, `{\"results\":` + chItoa(1+ioMag%15) + `}`
	case "notion-update-page":
		return `{\"page_id\":\"` + ioID + `\",\"properties\":{\"Status\":\"Reviewed\"}}`, `{\"page_id\":\"` + ioID + `\",\"updated\":true}`
	case "page_oncall":
		return `{\"service\":\"payments-api\",\"severity\":\"high\"}`, `{\"incident_id\":\"INC-` + n + `\",\"status\":\"triggered\"}`
	case "post_message":
		return `{\"channel\":\"#payments-oncall\",\"text\":\"Rollback complete, error rate back to normal.\"}`, `{\"ok\":true}`
	case "query_metrics":
		return `{\"query\":\"avg:http.server.request.duration{service:payments-api}\",\"window\":\"1h\"}`, `{\"series\":` + chItoa(1+ioMag%4) + `}`
	case "restart_service":
		return `{\"service\":\"payments-worker\",\"environment\":\"staging\"}`, `{\"status\":\"restarting\"}`
	case "run_payroll":
		return `{\"period\":\"2026-11\",\"dry_run\":true}`, `{\"status\":\"queued\"}`
	case "run_query":
		return `{\"sql\":\"SELECT count(*) FROM orders WHERE status = 'failed'\"}`, `{\"rows\":1,\"count\":` + n + `}`
	case "run_report":
		return `{\"report\":\"weekly_refunds\"}`, `{\"report_id\":\"rpt_` + ioID + `\"}`
	default:
		return `{}`, `{\"ok\":true}`
	}
}
