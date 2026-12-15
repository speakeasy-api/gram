---
"server": patch
---

Every request authorization now refuses a disabled organization, including assistant runtime tokens and MCP serving. An API key refused for any reason (missing scopes, a disabled organization or a blocked user) no longer updates the key's last-used time, so a refused attempt is never shown as use.
