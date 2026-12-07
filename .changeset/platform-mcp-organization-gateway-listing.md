---
"server": minor
---

Platform MCP's `get_mcp_connection_settings` now explains whether the Organization Gateway lists an MCP server. For an MCP server it reports whether the organization serves the gateway, whether the gateway's rules make the server eligible and, when they do not, which rule leaves it off (for example incomplete upstream setup, no usable auth client, Platform tools, or network access that does not allow the public network the gateway is served on), and the next step. Whether one person sees an eligible server still depends on them: their access (which `get_member_mcp_access` reports), whether they hid the server, and whether their connection approved it.
