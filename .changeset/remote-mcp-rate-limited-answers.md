---
"server": patch
---

When a remote MCP server answers a request with HTTP 429 and a body that is not an MCP message, such as plain text from a rate limiter, the proxy now answers that request with a JSON-RPC error on HTTP 200 instead of relaying the raw text. Apps built on the MCP SDKs now show "The server is rate limiting requests. Try again in N seconds." with the connection log row's reference, instead of the server's raw text. The answer keeps the server's Retry-After, RateLimit and Mcp-Session-Id headers. It also carries the wait in `retry_after_seconds` and, for a plain-text body, the first line of the server's text, cleaned and cut to 200 characters, in `upstream_reason`. Metrics, traces and the connection log still record the server's 429 as the server rate limiting. Apps still fail to connect while `initialize` is rate limited, and no app retries by itself. A 429 that is already a JSON-RPC message, a 429 to a notification, and every other status are relayed as before.
