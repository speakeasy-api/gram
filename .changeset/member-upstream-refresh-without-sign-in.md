---
"server": minor
---

Background refresh can now keep an organization member's upstream connection alive after their MCP sign-in lapses, for up to the remote session client's inactivity timeout, or 90 days since last use when the client sets none. Removing someone from the organization, or an administrator revoking their sign-ins, ends this new path; a live sign-in or agent attachment still qualifies as before. This is off until the environment's `remote-session-member-refresh-dev` or `remote-session-member-refresh-prod` feature flag is on with a `rollout_at` time in its payload, and turning the flag off stops it from the next refresh pass, without a redeploy. A connection not used since it was authorized counts as used at the later of its authorization and that time.
