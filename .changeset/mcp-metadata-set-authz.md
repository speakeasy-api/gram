---
"server": patch
"dashboard": patch
---

Saving MCP install page metadata (`mcpMetadata.set`) now requires `mcp:write` on the MCP server, the same permission as updating the server, for sessions and principal-backed API keys. Legacy API keys need the `producer` scope; legacy `consumer` keys can still read the metadata.

The dashboard enables name, icon, hosted instructions, and environment editing only when the caller can write the displayed MCP server in its project.
