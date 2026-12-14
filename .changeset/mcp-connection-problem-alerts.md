---
"server": patch
---

An hourly background job logs every suspected MCP connection problem listed now, for staff alerting. It reads the suspected problems of projects with a recent failed connection, as the dashboard shows them, and logs one line per problem with a stable problem key, the organization, project, MCP server, rule, reason and the organization's account tier. The alerting monitor groups by the key, so a problem still listed on the next run alerts nothing new. The log names no person. Customers see nothing new.
