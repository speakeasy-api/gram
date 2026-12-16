---
"server": patch
---

The hourly Channels sealing sweep skips disabled organizations that have no Channels key instead of failing on them every tick, and the demo seed writes no Channels data for a disabled organization.
