---
"server": patch
---

The daily OpenRouter spend job now checks the usage ledger's federated traffic against OpenRouter's spend for the shared key it acts as, for the most recent final day, once `OPENROUTER_FEDERATION_INFERENCE_KEY_HASH` or `OPENROUTER_FEDERATION_INTERNAL_INFERENCE_KEY_HASH` names that key. Differences beyond the larger of one cent and one percent are logged and reported as metrics; the check changes no data and never fails the job.
