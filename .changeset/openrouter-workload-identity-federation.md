---
"server": patch
---

The server can authenticate to OpenRouter with short-lived access tokens obtained through workload identity federation instead of stored keys. Each workload exchanges its own identity token for one of three identities: customer-facing inference, platform-initiated inference, and read-only management. Federation is off unless a policy id is configured, and each identity can be turned on separately.
