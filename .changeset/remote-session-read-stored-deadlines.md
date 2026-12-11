---
"server": patch
---

Upstream connections are now checked against the deadlines recorded on them instead of recomputing those deadlines from their remote session client's limits on every request. Behavior is unchanged once existing connections have been backfilled: a connection past its client's inactivity timeout or maximum duration is still refused and shown as needing reconnection.
