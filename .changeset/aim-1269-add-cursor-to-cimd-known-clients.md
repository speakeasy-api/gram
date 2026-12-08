---
"server": patch
"dashboard": patch
---

Cursor and Grok join the known AI client catalog. MCP sign-in that admits only catalog clients, including Platform MCP, now accepts Cursor's client ID (`https://cursor.com/oauth/mcp-client.json`) and xAI's Grok client ID (`https://grok.com/oauth/mcp-client.json`), and attributes each to its product. An access decision about Cursor now applies to hosted MCP sign-ins that use its client ID; Platform MCP sign-ins and Cursor sign-ins that register a new client are unaffected, and the decision sheet and Security policy editor say so. A custom AI tool target can match Grok by its `xai` vendor key. Cursor, including its Grok Build app, only presents its client ID when its `mcp.json` sets it as `auth.CLIENT_ID`, so the Platform MCP install guide's Cursor configuration now includes it, along with the minimum Cursor versions that support it. The guide's Cursor marketplace steps also show that configuration as a fallback if plugin sign-in fails.
