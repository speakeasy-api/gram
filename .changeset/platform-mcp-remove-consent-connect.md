---
"server": minor
---

A Platform MCP server card's Connect button now always opens the server's dashboard setup page. The consent-page shortcut that attached a sign-in provider when an organization admin opened the card's link is removed, along with the `sign_in_url` field in `register_catalog_mcp` and `register_remote_mcp` results. Agents attach the provider with `attach_platform_mcp_identity_provider` after confirmation, or send the user to the dashboard setup page.
