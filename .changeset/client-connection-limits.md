---
"dashboard": minor
---

A Client's Overview tab on the Authorization Servers page now has an Advanced section with connection limits. An inactivity timeout ends a person's connection to the authorization server after it goes unused that long, and a maximum session length ends it that long after they connected. An ended connection is refused, and the person connects again; the authorization server's own session rules still apply and can end a connection sooner. Both are optional, at least 1 hour when set, and apply to existing connections too. Only org admins can change them.
