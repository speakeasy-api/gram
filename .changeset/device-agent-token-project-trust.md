---
"server": minor
---

The device-agent token endpoint accepts an optional `project` form parameter. When a request names a project, the workload's issuer is resolved as that project's MCP servers resolve it: the project's own issuer for the URL if it has one, otherwise the organization's. Access rules are then checked under that issuer only, so a GitHub Actions job admitted only in one project can sync its plugins and send hooks.
