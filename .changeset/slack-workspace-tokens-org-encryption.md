---
"server": patch
"dashboard": patch
"admin": patch
---

Slack workspace tokens can move from the platform key to each organization's own encryption key. Until an organization is moved, nothing changes. Once it is, an organization key that cannot be used leaves the workspace connected: syncs retry and report `encryption_key_unavailable`, tokens are not refreshed until the key can store the new ones, and connecting a workspace asks you to try again later.
