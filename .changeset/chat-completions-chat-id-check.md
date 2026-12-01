---
"server": patch
---

`/chat/completions` now checks the chat named by the `Gram-Chat-ID` header before it calls the model. A caller can continue a chat it owns or start a new one with a fresh id. A chat that belongs to another user is refused unless the caller could already change it (a project API key, or a member with `chat:write`), and a chat in another project returns 404, including when `Gram-Skip-Capture` is set. Before this, a member or an embedded chat end user could append to another user's chat, and a caller in another organization could push model output into a chat's live turn stream.
