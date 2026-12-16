---
"server": patch
---

Every HTTP 429 a remote MCP server answers a proxied request with is now counted on a new metric, `gram.remote_mcp.proxy.rate_limited`, as soon as it arrives, including one a retry or timeout then replaces. It is tagged with the server, the request's MCP method (`none` when there was no JSON-RPC message, such as a redirect that turned the request into a GET) and whether a gateway sent it. Sign-in validation probes and keepalives are not counted. A burst of rate limits on one server can be graphed and alerted on without searching the logs. When a gateway member's request fails because the server rate limits it, refuses its credential, errors or does not answer, or answers `tools/list` with a listing that cannot be used, its connection log row now names that request (`initialize`, `tools_list`, …) with the labels rows for a server used directly use. A row for a tool call that failed on the call itself, or for a request that never left Speakeasy, names no method.
