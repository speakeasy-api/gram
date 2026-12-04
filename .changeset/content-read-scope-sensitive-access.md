---
"server": patch
---

Apply sensitive-content session checks and require active RBAC enforcement in `authz.Engine.ResolveReadScope` when resolving `log:read` and `chat:read`. Support and impersonated sessions on non-demo organizations, as well as callers without enforced RBAC (including legacy API keys and sessionless contexts without an enforced acting surface), receive 403 Forbidden on content-scoped reads (`telemetry.searchLogs`, `telemetry.searchToolCalls`, `telemetry.searchChats`, `telemetry.listToolUsageTraces`, `telemetry.listHooksTraces`, and log-scoped `mcpConnectionHealth` endpoints). Signed-in member sessions, OAuth-authenticated Platform MCP sessions, and the demo organization follow their standard access rules.
