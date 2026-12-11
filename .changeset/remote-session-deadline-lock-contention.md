---
"server": patch
---

Changing a remote session client's session limits, and the `remote-session-deadlines` backfill, no longer risk deadlocking with sign-in revocation, MCP sign-in consolidation or attachment provisioning. Both take a client's connections all at once or not at all, retrying for up to 10 seconds for a limit change and 30 seconds per client for the backfill. Raising or removing a limit does not revive a connection it had already ended before the change began; a connection still live then follows the new limits from the change on. A limit change that cannot take the connections, or that cannot tell whether a connection just past its old inactivity timeout was used, returns "Some connections are busy. Try again in a moment." without changing anything. The backfill skips such a client and lists it for a re-run. Recording a connection's use no longer locks its client, and gives up after 500 ms rather than hold up a request.
