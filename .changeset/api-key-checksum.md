---
"server": patch
---

New API keys end with an 8-character checksum, so secret scanners can tell a real key from a lookalike. A new key is the environment prefix, 64 hex characters, then the checksum. Keys created before this change keep working as they are. A key that has the new length but a wrong checksum is refused without a database lookup.
