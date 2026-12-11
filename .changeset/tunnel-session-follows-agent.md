---
"tunnel": minor
"server": patch
---

Anonymous sessions on a public tunneled MCP server now survive a tunnel gateway restart. Before, every such session that went through the restarting gateway ended, and the MCP client had to start a new one. Now, once that gateway stops serving the tunnel, the session moves to the gateway its tunnel agent reconnected to. While the agent is still reconnecting, requests get a retryable 503 for up to 30 seconds instead of ending the session. This needs the tunnel agent from this release; sessions through older agents still end as before. A session still ends if its agent reconnects to the same gateway, as it did before.
