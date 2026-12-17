---
"server": minor
"dashboard": patch
---

Platform MCP no longer keeps its own record of setup or of which plugin it added a server to. Plugin membership is the only record, and it is governed by plugin permissions alone.

`distribute_mcp_to_plugin` now takes an exact server and an exact plugin, reports a server that is already in the plugin as success, and retries a failed publish when called again. `remove_mcp_from_plugin` is removed: use `get_plugin` and `remove_plugin_server`, which removes any membership you may change, however it was added. The dashboard-only onboarding write endpoints are removed.
