---
"server": minor
"dashboard": patch
"cli": patch
---

Remove the legacy packages feature. The `packages` and `integrations` services are gone, and `deployments.create` and `deployments.evolve` no longer accept `packages`, `upsert_packages`, or `exclude_packages`. Deployments still return `packages`, always empty, so older clients keep working. Tools from a package that an existing deployment installed no longer resolve. The dashboard drops the Integrations page and the assistant onboarding `list_integrations` tool.
