---
"server": minor
"dashboard": minor
---

Removes the Event Feed. The dashboard no longer has the **Data → Event Feed** page, and the old `/data` link now opens **Data → Exports**. The `otel.listEventLog`, `otel.getEventVolume` and `otel.getEventFacets` endpoints are gone, and so is the Platform MCP `list_organization_events` tool. OTLP ingest, `agent_events`, Explore and data exports are unchanged.
