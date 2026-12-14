---
"server": patch
---

Attaching an environment across MCP install page metadata (`mcpMetadata.set`), trigger creation and updates, the `platform_configure_trigger` tool, toolset and MCP server settings, assistant attachments, and environment link endpoints requires enforced RBAC, write access to the target resource, and `environment:read` on the selected environment. Cloning a toolset clears any default environment slug that matches no live environment in the project. `mcpMetadata.set` rejects environment configs whose variable names differ only in case. It also requires `environment:read` on every environment that can supply variables to the server's tool calls when the default environment or a variable's provider changes; saving the stored default and providers again does not.
