---
"server": patch
---

The Platform MCP tool-call reads now say which agent made a call. `list_recent_tool_calls` and `search_tool_calls` report whether an agent or a person made each call, and give an agent's name when you own the agent (and it is not awaiting owner reassignment) or hold `agent:read` on it; any other agent keeps its ID, as Tool Logs shows it. `search_tool_calls` also accepts an `agent_id` filter. The demo organization now includes tool calls a CI workload made as its assigned agent.
