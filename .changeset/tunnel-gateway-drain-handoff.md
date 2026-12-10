---
"tunnel": minor
---

A tunneled MCP server no longer stops answering for up to 10 seconds while Speakeasy restarts a tunnel gateway, which happens on every deploy. Before, a restarting gateway stopped routing traffic to its tunnels before their agents reconnected elsewhere, so every request in between failed with "This MCP server can't be reached right now".

Agents from this release move to another gateway when asked, so their tunnel keeps answering throughout, and requests already in flight get up to 10 seconds to finish. Older agents are disconnected as soon as their gateway starts restarting, so they reconnect in about a second; requests still in flight on them at that moment fail. Upgrade the tunnel agent to avoid both.

Anonymous MCP sessions that were started through the restarting gateway still need to initialize again, as before.
