---
"server": patch
---

The MCP catalogue seed now refuses to apply a catalogue from an older build than the last one synced. A seed run from an earlier deploy that runs late is logged and skipped, instead of reverting entries and handing entries only the newer catalogue has back to staff.
