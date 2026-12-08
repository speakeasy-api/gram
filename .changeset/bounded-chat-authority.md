---
"server": patch
---

Speakeasy checks chat-session organization, project, and backing-key authority with a bounded per-service cache and a single database query on misses. Authority changes are enforced within ten seconds, while JWT expiry and individual token revocation remain checked on each request. Database failures do not grant access or become cached authorization decisions.
