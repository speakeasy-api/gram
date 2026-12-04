---
"server": patch
---

Enforce Bot Framework token audience and HTTPS `serviceurl` checks, a five-minute activity timestamp freshness window when `timestamp` is present, trigger-scoped canonical activity body deduplication (65-minute retention, with the dispatch workflow id derived from the canonical body), and per-conversation (30/min) and per-instance (120/min) dispatch rate limits on the Microsoft Teams trigger. Stale and replayed activities receive HTTP 200 without dispatching and are logged at info level; rate-limited activities receive HTTP 429 without dispatching; activities carrying a malformed `timestamp` receive HTTP 400.
