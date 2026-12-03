---
"server": minor
---

agent.getPlugins now also fills managed_tool_config with the managed-layer settings resolved from device config profiles, behind the same rollout flag as tool_config. Agents write it to Claude Code's managed settings, which users cannot override; agents that predate it ignore the field. The policy etag covers it.
