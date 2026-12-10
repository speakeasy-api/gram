---
"server": patch
"admin": patch
---

Saved device integration credentials (MDM and GRC provider API keys and secrets) can move from the platform key to each organization's own encryption key. Until an organization is moved, nothing changes. Once it is, an organization key that cannot be used makes syncs back off and retry without pausing the integration or asking for the credentials again, and saving new or changed credentials or settings reports that the key is unavailable. Turning the integration on or off still works.
