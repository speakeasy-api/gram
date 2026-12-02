---
"server": patch
---

Organizations no longer have OpenRouter keys of their own. Inference authenticates only with federated access tokens; a process without a federation policy for the key type it needs fails with `ErrFederationRequired`. Nothing mints, stores, decrypts or updates an organization key upstream, and the provisioning key and `OPENROUTER_PROVISIONING_KEY` are gone. Limits and disable causes live only in each organization's row, invoice spend is collected only from the usage ledger, and organization encryption no longer seals OpenRouter key copies. Generated code no longer reads `key_encrypted`, `key_org_encrypted` or `key_hash`, ahead of the migration that drops them.
