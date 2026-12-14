---
"dashboard": patch
"server": patch
---

Removes the `mcpRegistries.clearCache` and `mcpRegistries.listRegistries` endpoints and the registry cache controls from the project settings page. Nothing writes the registry cache any more, so clearing it had no effect.
