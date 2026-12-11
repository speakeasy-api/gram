---
"server": patch
---

A proxied MCP server that answers with something other than MCP, such as a web page or an empty body, is now recorded in Connection Logs with the new reason `not_mcp_response` on `initialize`, `tools/list` and tool calls, instead of an error inside Speakeasy or nothing. The admin fixes it, and the row says it came from the server. The app gets a JSON-RPC error with a plain message and the row's reference; the server's status is kept for a 404 or 405, and a short excerpt of the answer stays in the error data. A stream the server closes before replying is recorded as a server error. A 429 or 5xx answer to `initialize` and `tools/list` is now recorded as it is on tool calls.
