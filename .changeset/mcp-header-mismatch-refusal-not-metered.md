---
"server": patch
---

A tool call that an MCP server refuses because its `Mcp-Param-*` or `Mcp-Name` headers do not match the call (HTTP 400 with JSON-RPC `-32020`) no longer counts toward tool call usage or free-tier limits. The server refuses such a call before running the tool, and the client's retry with corrected headers is counted as the one call. The refusal is still recorded in tool call logs and still checked by risk policies. Code Mode programs now see such a refusal as a rejected call, which did not run, instead of one whose outcome is unknown.
