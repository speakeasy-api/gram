---
"dashboard": minor
---

An MCP sign-in's Session length section now sets an inactivity timeout next to the maximum session length. An MCP session ends once its client goes longer than the inactivity timeout without refreshing it, or when it reaches the maximum session length, whichever comes first. Pick No timeout, 1 day, 1 week, 2 weeks or 30 days, or enter any length of at least 1 hour. A shorter inactivity timeout applies at the next refresh to MCP sessions that already have a timeout. Setting a timeout for the first time, lengthening or removing it, or changing the maximum session length affects only new sign-ins. The section also says how many MCP servers use the sign-in, and only org admins can change it.
