---
"server": patch
---

Limit how many OAuth clients one caller address can register through Dynamic Client Registration on hosted sign-in servers. A caller over the limit gets HTTP 429 with a `Retry-After` header.
