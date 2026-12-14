---
"server": patch
"dashboard": patch
---

Gate chat-derived content fields (`description`, `match_redacted`, `chat_title`, `reason`, `note`, challenge `message`) across Speakeasy risk endpoints on the shared content read rule (no impersonated session, enforced RBAC) plus a `chat:read` grant or, on finding listings, ownership of the session, returning `content_withheld: true` when withheld. Finding listings attribute a finding to a chat the way the reveal does. Tool-call blocks of another organization are readable only by their owner, and unowned blocks need organization admin with `chat:read`. Audit entries and webhooks for bypass requests omit the requester's note. The dashboard renders withheld states and checks reveals against the finding's own chat.
