---
"server": minor
"dashboard": patch
"cli": patch
"admin": patch
---

Remove the legacy packages feature. The `packages` and `integrations` services are gone, and `deployments.create` and `deployments.evolve` no longer accept `packages`, `upsert_packages`, or `exclude_packages`. Older clients that still send them alongside OpenAPI or function changes get a normal response and the values are ignored, but a request that only changes packages is now rejected for having no OpenAPI or function asset. Evolve and redeploy no longer copy package installs, so deployments become package-free over time. Deployments still return `packages`, always empty, so older clients keep working. Tools from a package that an existing deployment installed no longer resolve, though an MCP server can keep listing them for up to an hour from its toolset cache after rollout. The dashboard drops the Integrations page and the assistant onboarding `list_integrations` tool, and redeploy previews no longer count packages.
