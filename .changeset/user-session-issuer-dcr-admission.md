---
"server": minor
"admin": minor
---

Let operators turn off Dynamic Client Registration per MCP sign-in. `userSessionIssuers.updateUserSessionIssuer` and `organizationUserSessionIssuers.updateIssuer` accept `dynamic_client_registration_admission_mode` (`enabled` or `disabled`), and both issuer views report the effective mode, which is `enabled` when unset. A disabled issuer refuses `/register` on every authorization server route with HTTP 403 `access_denied`, records the refusal as `registration_disabled` in connection health and as `denied_disabled` on `dcr.registrations`, and omits `registration_endpoint` from its RFC 8414 metadata. Clients registered before the switch keep working. The Platform MCP `get_mcp_client_admission` and `set_mcp_client_admission` tools read and write the mode, the consolidation preflight reports a differing mode, assistants explain a refused registration, and admin MCP server health shows the mode read-only.
