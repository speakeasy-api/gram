---
"server": minor
"dashboard": patch
---

A daily job revokes API keys idle 30 days: never-used keys (tracking began 2026-01-29) on any plan; used keys only in free and internal organizations, including just-upgraded ones. It skips keys expiring within 30 days, LiteLLM keys (revoked with their instance) and plugin keys, which have their own rotation rules. Revocations are audit-logged. PostHog flag `idle-api-key-revocation-dry-run` pauses it per organization.
