---
"server": patch
---

The chat transcript backfill now seals at most 300 messages a second instead of 1,000, so its database writes no longer slow down user requests.
