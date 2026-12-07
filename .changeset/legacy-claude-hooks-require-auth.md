---
"server": patch
---

The legacy Claude hooks endpoint no longer processes requests that lack valid credentials. Such requests still get a 2xx: sessions start and native tools run, but MCP tool calls are denied and nothing is buffered, attributed, or recorded. A known session id no longer lends an unauthenticated caller that session's organization.
