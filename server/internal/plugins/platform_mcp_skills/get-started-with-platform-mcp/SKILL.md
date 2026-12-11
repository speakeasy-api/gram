---
name: get-started-with-platform-mcp
description: First-run guide for the Speakeasy AI Control Plane (AICP) Platform MCP. Use when the user is new to the Platform MCP, asks how to get started or set it up, or wants their first MCP server added, shared or installed. It confirms the connection, picks an exact project, hands off to the matching add workflow, and ends with install instructions.
---

# Get started with the Platform MCP

The first conversation with the Speakeasy AI Control Plane (AICP) Platform MCP: connect, add a server to a project, optionally share it, and install it. This workflow picks the route; the workflow it hands off to does the work and asks for every confirmation.

## Workflow

1. **Connect.** Call `list_projects`. If you are not signed in, follow the `platform-sign-in` workflow, then call it again. Call `get_platform_context` and tell the user which organization this session works in.
2. **Pick the project.** Ask the user to choose one exact project from what `list_projects` returned; never pick one for them. If none fits, the catalog and remote URL workflows can create one.
3. **Add a server, or use one that exists.**
   - To use an existing server, call `find_mcp` with the project, and the server's name as `query` if they have one, and ask the user to choose one exact match. A managed assistant searches only its own project: say which. For a plugin, call `list_plugins` for the project instead. Then go to step 4.
   - To add one, follow exactly one workflow with the chosen project and keep its stop conditions:
     - a server from the reviewed MCP Catalogue: follow `add-mcp-from-catalog`;
     - a remote MCP server URL: follow `add-mcp-from-remote-url`;
     - servers already configured in this client: follow `add-existing-mcp-servers`;
     - a server from the Shadow MCP review: follow `review-shadow-mcp`.
4. **Install.** A managed assistant cannot do this step: point the user to an external client or the AICP dashboard.
   - If the server was not reported ready, call `get_mcp_readiness` first and relay any setup it still needs. If you cannot check it, say it was not checked and go on.
   - Ask which app the user wants it in. Call `get_my_install_instructions` with the project and `mcp_id` (or the exact `plugin`), and the app as `client_family`: one of `claude_code`, `claude_cowork`, `codex`, `cursor`, `opencode` or `vibe`, or `other`. Relay `fallback` when `supported` is false; otherwise show each step's link and its snippet verbatim.
   - To reach every server through one URL instead, call `get_my_organization_gateway` and give the user its `url`, or relay its `next_action`.
5. **Recap** what the tools reported: the project, the server, the plugin if any, and the install steps.

## Undoing a share

Call `get_plugin` for the plugin, following `membership_next_cursor`, and find the membership for the server's `mcp_id`. Confirm that exact membership with the user, then call `remove_plugin_server` with the project slug, the plugin's ID, the membership's ID and `confirmed: true`. Without a membership ID (only administrators see them), send the user to the AICP dashboard. Removal leaves the server and its Shadow MCP approval in place.
