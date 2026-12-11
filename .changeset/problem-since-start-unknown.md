---
"server": patch
---

A suspected connection problem's "since" time now says whether it is when the failing started. The problem APIs and the Platform MCP connection tools add `since_start` (and `first_failed_start` per person, `failing_since_start` per failing connection): `first_failure` when the part was seen working just before the first failure, and `earliest_seen` when the failing may have started before the earliest failure recorded. Failures from before connection logs were last turned on no longer count toward a problem's start.
