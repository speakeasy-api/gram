---
"server": patch
---

MCP servers added to a plugin with the Platform MCP `distribute_mcp_to_plugin` tool now appear in the plugin under their own name instead of the project's name followed by "MCP". A server with no name or slug is refused until it is given a name. Servers already in a plugin keep their current name.
