---
"dashboard": minor
"server": minor
---

A public MCP server can now serve its linked skills to everyone who connects, not only members of your organization. Turn on "Serve to everyone who connects" on the server's Skills tab, or call `mcpServers.setSkillsAudience`, so people who sign in through your own OAuth provider get the skills too. It's off by default, and only applies while the server is public.
