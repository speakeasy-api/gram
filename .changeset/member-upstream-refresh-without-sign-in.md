---
"server": minor
---

Background refresh can now keep an organization member's upstream connection alive after their MCP sign-in lapses, for up to the remote session client's inactivity timeout, or 90 days since last use when the client sets none. Removing someone from the organization, or an administrator revoking their sign-ins, ends this new path; a live sign-in or agent attachment still qualifies as before. This is off until `GRAM_REMOTE_SESSION_REFRESH_ROLLOUT_AT` is set. A connection not used since it was authorized counts as used at the later of its authorization and that time.
