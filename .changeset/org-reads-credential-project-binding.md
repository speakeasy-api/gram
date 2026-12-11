---
"server": patch
---

Limit organization-wide reads to the project a credential is bound to. For a project-bound API key, chat session token or principal credential, `keys.verify` lists only that project, `toolsets.listForOrg` lists only that project's toolsets, `projects.get` returns not found for any other project, the audit log list and facets, access challenge lists and gateway session lists return only that project's rows, and resource audience reads resolve only servers in that project. Requests from such a credential that name another project receive 403 (or 404 where the route already hides existence).
