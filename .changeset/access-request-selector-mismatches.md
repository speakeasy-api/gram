---
"server": patch
"dashboard": patch
---

Access requests refuse targets the checked routes do not accept: approving a concrete MCP management request needs a live server, toolset, gateway or project, and `skill:write` requests name a project or every resource. Decided and withdrawn requests store the target's server-resolved name, which each viewer sees only with read access to the target. Setting a hosted MCP server to need no upstream authentication accepts `mcp:write` on the server or on the toolset it serves, refuses a block on either, and the dashboard gates the action the same way.
