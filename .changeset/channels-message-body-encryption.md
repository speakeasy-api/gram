---
"server": minor
---

New Channels message bodies are now encrypted with the organization's own key. Each organization's key is created on its first post. If the key is suspended or unavailable, posting fails instead of storing plaintext, and reading a message that needs decrypting fails instead of showing it. Messages stored before this change stay readable as they are until they are encrypted.
