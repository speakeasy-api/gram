---
"server": patch
"dashboard": patch
---

Require the `producer` API key scope for the `variations` service endpoints (`variations.upsertGlobal`, `variations.deleteGlobal`, `variations.createGlobal`, `variations.listGlobal`, and `variations.listGroups`). Align `variations.upsertGlobal` and `variations.deleteGlobal` RBAC checks with `variations.createGlobal` by requiring `mcp:write` on the project, and update the dashboard source tool editor permission gate to match.
