---
"server": minor
"dashboard": minor
---

The Platform MCP setup checklist now reads what exists in the organization: whether your agent is connected, the newest MCP server you can see, whether its last check passed, and the plugin that carries it. Servers added in the dashboard or by another administrator count, and the checklist no longer depends on a guided workflow being started first. When a server's check fails, the checklist links to that server's settings.

`platformMcp.getOnboarding` returns this live progress. The agent you pick in the setup guide is remembered in your browser instead of on the server.
