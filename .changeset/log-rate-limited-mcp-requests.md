---
"server": patch
---

Every request a remote MCP server answers with HTTP 429 now writes one log line, `remote mcp server rate limited a request`. It names the server, its organization and project by id and slug, the signed-in person, the JSON-RPC method and whether a gateway sent it. Direct upstream requests also name the upstream host; tunneled ones do not, so group those by server or tunnel id. Validation probes are neither counted nor logged. It replaces the line that covered only 429s without an MCP response.
