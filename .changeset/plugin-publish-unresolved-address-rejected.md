---
"server": patch
---

A plugin publish that fails because a plugin server has no usable address, such as a private-only server in an organization without a private network, is no longer retried. The publish is skipped with a warning naming the server and plugin, and the publish outcome metric counts it as `rejected` instead of `failed`.
