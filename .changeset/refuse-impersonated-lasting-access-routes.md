---
"server": patch
---

Refuse support and impersonated sessions on routes that create access lasting beyond the session: every organization administration change authorized by `RequireOrgAdminMutation`, temporary grants and access request decisions, API key policy changes, invitation role changes, webhook enablement and the webhook portal, sign-in issuer and client create and update routes, server identity configuration and the client registration proxy, skill share links, device join tokens and workload issuer and subject trust, plugin credential issuance and publishing, and LiteLLM instance key issuance. Publish status omits the marketplace URL for those sessions, and chat session creation, user session minting, invitations and Slack directory connections refuse legacy impersonated sessions.
