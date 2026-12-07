---
"server": patch
---

API keys, agent principal credentials, and device agent tokens no longer authenticate for an organization that is not whitelisted. They are refused the same way as for a disabled organization, so turning off an organization's access cuts off its API access as well as its MCP servers.
