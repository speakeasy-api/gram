---
"server": patch
---

People who manage an MCP server, without managing every server in the project, can now view and change its source, view and change its platform addresses, and run its sign-in discovery. Organization admins who manage a server or gateway can change its Platform MCP connection settings. A change to something several servers share, such as a source or an address, needs Manage on each server it reaches, and a block on any of them refuses it. Custom-domain addresses still need Manage on every server in the project, except that a canonical hosted server's own address keeps its existing server-level checks for create and update.
