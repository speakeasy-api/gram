---
"server": minor
"dashboard": minor
---

New `agents.checkServerAccess` answers, for each MCP server, whether an agent's runs may connect to it now: whether the agent's own rules allow Connect, and whether its owner's live access allows it, is missing, or is blocked. An agent can only do what its owner can, so a run is refused when the owner lacks Connect even if the agent has it. The assistant panel uses it to warn about servers that check Connect (private ones, and public ones in front of a toolset whose own server is not public) that the agent cannot use because of its owner, and says to remove the block when a rule blocks the owner. Fully public servers admit runs without Connect and are not flagged. It is open to people who can change the agent's policy and writes nothing.
