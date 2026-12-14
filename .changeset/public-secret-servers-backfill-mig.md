---
"server": patch
---

Data migration for DNO-1697. It records every existing organization as allowing public MCP servers that use stored secrets. This keeps their current behaviour when the new "block public MCP servers that use stored secrets" setting ships. Organizations created later start with the block on.
