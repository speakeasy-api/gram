---
"server": minor
"dashboard": patch
---

Accept only dashboard sessions on `telemetry.searchLogs`, `telemetry.searchToolCalls`, `telemetry.searchChats`, `telemetry.listToolUsageTraces`, and `telemetry.listHooksTraces`; the API description no longer lists API-key auth for them. `auth.info` reports `content_readable`, and the dashboard uses it to hide Intent Workbench replay and the Scored sessions Retry in sessions that cannot read session content. The Costs Explorer session list states how many sessions exist when their details are withheld.
