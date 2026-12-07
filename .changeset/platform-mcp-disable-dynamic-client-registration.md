---
"server": minor
---

Platform MCP no longer accepts dynamic client registration. Its OAuth metadata no longer lists a `registration_endpoint`, and `POST /platform-mcp/register` returns HTTP 403 with `access_denied` without reading the request. New MCP clients connect with a client ID metadata document that Speakeasy recognizes, as Claude Code, Codex, OpenCode, and VS Code already do. MCP clients that registered earlier keep signing in and refreshing tokens. An MCP client without a recognized client ID metadata document, such as Cursor, cannot set up a new Platform MCP connection.
