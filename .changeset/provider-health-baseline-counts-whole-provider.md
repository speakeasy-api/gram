---
"server": patch
---

Daily connection outcomes name a provider when at least three organizations use it that day, however their attempts split by app and client, so provider health's usual rate counts all of that provider's attempts. Provider health reports `too_few_attempts` instead of `normal` below 10 attempts in the last hour, and Speakeasy's own organization no longer counts toward the live organization threshold, matching the daily rule.
