---
"server": minor
---

Device agents can now receive Claude Code settings from device config profiles. When an organization has device config profiles turned on, agent.getPlugins fills tool_config with the user-layer settings resolved from the profiles whose rules match the polling person, and the policy etag covers them. Organizations without the rollout flag, or people no profile applies to, see no change.
