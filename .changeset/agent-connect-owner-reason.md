---
"dashboard": patch
---

On an agent-backed assistant's MCP servers list, a server the agent cannot be given is now disabled before anyone ticks it, with the reason under its name: the agent's owner, or the person editing, does not have full Connect access to it. While that check is loading, servers the agent does not have yet cannot be ticked. Previously the box could be ticked and the save failed with "Couldn't update the agent's Connect access." and no reason.
