---
"server": patch
---

Proxied remote and tunneled MCP servers without a user-session issuer now check that a project-bound API key matches the server's project, matching hosted MCP server behavior. Keys bound to the server's project and organization-wide keys continue to work as before.
