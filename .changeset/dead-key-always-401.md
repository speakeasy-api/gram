---
"server": patch
---

An API key from a disabled or non-whitelisted organization, or one created by a blocked user, now answers 401 on every route. Before, calling a route the key lacked the scope for answered 403 first, which showed the key was still valid.
