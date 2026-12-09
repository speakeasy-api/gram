---
"server": minor
"dashboard": patch
---

People who manage MCP servers can now see MCP connection activity: every member's connection attempts and suspected connection problems. Manage MCP servers on every server of a project shows the whole project, so organization admins see it through the built-in Admin role. Manage MCP servers on one server shows that server's connection logs, and the details of attempts that ran only on servers the person manages, but not suspected problems, which can span servers. People who hold View tool logs keep seeing everything. Everyone else still sees only their own attempts, and the notice now says to ask an admin for Manage MCP servers on this project. API keys, agents and other non-human callers still need View tool logs. A role with an exception on one server sees only its own attempts on the project-wide pages. Manage MCP servers never opens tool logs.
