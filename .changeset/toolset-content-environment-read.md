---
"server": patch
---

Adding tools or resources to a toolset (`toolsets.update` and the Platform MCP `add_tools_to_mcp` tool), and creating or cloning a toolset with tools or resources (`toolsets.create`, `toolsets.clone`, and `create_mcp_from_functions`), requires enforced RBAC and `environment:read` on every environment hosted calls to the added items load: the environment linked to each added item's source, the toolset's linked environment, its MCP metadata default environment, its default environment, the environment on each MCP server that serves it, and each environment an assistant binds to those servers. Removing tools, resubmitting the current list, or requesting tools a server already exposes requires no environment grant.
