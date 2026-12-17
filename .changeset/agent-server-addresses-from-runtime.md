---
"server": minor
"dashboard": patch
---

An agent's MCP sign-in tab now gets the addresses the agent can call each server at from the server, in one request, instead of working them out in the browser. A gateway is listed with its address only when it admits the agent; a gateway that serves the server but turns agent credentials away is named as such, alongside any gateway that admits it. For an agent tied to no project, a gateway that checks the credential's project is named as depending on the agent's credential. A server served only on the organization's private network shows that its address exists but is visible to organization admins only. Adds `agents.listServerAddresses` to the management API.
