---
"server": minor
---

When GitHub secret scanning finds one of our API keys in public and the server revokes it, the organization's admins and the key's creator now get an email. It names the key by its name and display prefix, says where GitHub found it, says the key is already revoked, and lists what to do next. The email is sent in the background, so the alert never waits on it or fails because of it.
