---
"dashboard": minor
"server": minor
---

Organization admins can switch an MCP sign-in between one sign-in per MCP server and a shared sign-in from its Advanced section. Before the switch, a confirmation lists what changes: the new sign-in address, the sessions that must sign in again, the workload sessions that stop, whether Project Gateway assistants stop working, and whether the Enterprise Managed Auth identity provider needs updating. Adds `organizationUserSessionIssuers.getAuthorizationServerModeImpact` and `organizationUserSessionIssuers.setAuthorizationServerMode`.
