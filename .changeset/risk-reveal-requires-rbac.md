---
"server": patch
---

Require an enforced RBAC grant to reveal risk result matches (`risk.unmaskResult`) and scanned MCP execution payloads (`risk.revealResultPayload`). Callers for whom RBAC is not enforced now receive 403 Forbidden. Signed-in users holding the required `chat:read` grant (or session ownership where applicable) are unchanged.
