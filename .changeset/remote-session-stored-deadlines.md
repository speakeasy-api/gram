---
"server": patch
---

Upstream connections now record the deadlines their remote session client's limits set on them. The maximum-duration deadline is recorded when a connection is authorized. The inactivity deadline is recorded then too, and moves forward with use, never past the maximum. Changing a client's limits updates the recorded deadlines of its live connections. Enforcement is unchanged: connections are still checked against the client's limits as before, and a later release switches to the recorded deadlines once existing connections are backfilled (`remote-session-deadlines` in the migrations tool). A change to a client's limits now waits for any connection another request is using before deciding whether the old limits already ended it, so a connection that expires during that wait is revoked instead of kept.
