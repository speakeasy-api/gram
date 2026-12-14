---
"server": minor
"dashboard": minor
---

Add the setting "Block public MCP servers that use stored secrets" to the organization's **Network Access** page (DNO-1697). Organization admins can turn the block on or off. Before turning it on, they see which public servers use stored secrets. People outside the organization can then no longer use those servers' tools that need the secrets. Before turning it off, they are warned that anyone with a public server's URL could use its stored secrets. A new endpoint, `mcpServers.listPublicSecretServers`, returns those servers and their projects, and requires organization admin. It takes the organization's ID and refuses a session whose active organization is different, so the confirmation always describes the organization being changed. It returns no secret names. The confirmation checks afresh each time it opens, and the block can be turned on only once that check succeeds.
