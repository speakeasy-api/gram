---
"server": patch
---

When an agent is refused an MCP server because its owner cannot connect to it, the refusal now says so, both for agent sessions on a workload and for agent credentials. Previously a workload was told only that its token was invalid or did not grant access, and a credential was told its permissions did not include mcp:connect with a link to request access for the agent, which could not help while the owner lacked access. Refusals at the MCP sign-in gate and on token refresh are recorded with their own reason, agent_owner_cannot_connect. Who can connect is unchanged.
