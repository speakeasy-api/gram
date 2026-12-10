---
"server": patch
---

The Platform MCP connection tools (`list_connection_problems`, `explain_connection_problem`, `explain_mcp_connection`) now check the connection health rollout for the person they act for, from the external Platform MCP or the project assistant, the same way the dashboard does. They say connection health is not switched on only when the flag provider confirms it is off, say the rollout could not be checked and to try again later otherwise, and say a server or problem was not found when that is the case. The tools tell the AI to stop when a refusal says connection health is not switched on or a permission is missing, to follow any other refusal's message, and never to invent fix steps, settings paths, or advice to turn on logging.
