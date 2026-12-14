---
"server": patch
---

The demo organization's OAuth client secrets and session tokens are now stored through organization encryption, so the demo follows the same encryption state as any other organization. The daily demo refresh only uses keys the demo organization already has, and decrypts with that organization's key alone.
