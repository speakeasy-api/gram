---
"server": minor
"dashboard": patch
---

Removes the Platform MCP provider setup handoff and the local test provider it served. `get_setup_handoff` now needs only `project_slug` and `mcp_id` and returns the dashboard setup URL; callers that still send `provider_key` or `catalog_ref` keep working, as both are ignored, and `POST /platform-mcp/provider-setup` is gone. Readiness checks always use the generic MCP probe.
