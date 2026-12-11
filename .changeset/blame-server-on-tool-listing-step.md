---
"server": patch
---

When a tool call has to list a proxied MCP server's tools first, the server's answer to that listing is now recorded in Connection Logs the way the same answer to the call itself is: `not_mcp_response` for a web page, an empty body or JSON that is not JSON-RPC, `provider_server_error` for a 5xx and `provider_rate_limited` for a 429, instead of an error inside Speakeasy. The app gets a plain JSON-RPC error with the row's reference. Gateway members are unchanged.
