---
"server": minor
"dashboard": patch
---

`POST /rpc/projects.setOrganizationWhitelist` returns 404, and the TypeScript SDK has no `projects.setOrganizationWhitelist` method. Staff change an organization's whitelist status in the admin dashboard, which handles every organization, including ones with a trial record. Scripts call `POST /admin/organization.update` on the admin server with `id` and `whitelisted`, a `gram_admin` session cookie, and an `Origin` the admin server accepts. The Admin MCP `set_organization_whitelist` tool requires Admin MCP writes and `admin:write`, and refuses organizations with a trial record. Every path records an audit event in the same transaction as the change.
