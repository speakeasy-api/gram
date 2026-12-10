---
"server": minor
"admin": minor
---

MCP server health in the admin dashboard and the Admin MCP `describe_mcp_server_health` tool now show an MCP sign-in's inactivity timeout next to its configured maximum session length, and each Client's connection limits (inactivity timeout and maximum). The maximum is an upper bound: people may choose a shorter length when they sign in. Limits that are not set read as none. A stored limit that the server would not enforce as written, such as a zero or sub-hour value, makes the health read fail with an error naming the field rather than reading as unset.

The Platform MCP `get_my_mcp_connection_status` tool now returns `connection_inactivity_timeout` or `connection_maximum_reached` when a Client's connection limit currently prevents use of a person's connection, instead of a generic expiry. This includes servers that offer more than one way to connect, when the person had one earlier connection. Reconnecting restores access. The migrate-between-projects workflow now says that session limits are not carried to the target, whose MCP sign-in starts with a 1-week inactivity timeout and a 45-day maximum.
