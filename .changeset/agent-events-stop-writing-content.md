---
"server": patch
---

New `agent_events` rows no longer store conversation content. The writer leaves `text`, `attributes`, `outcome_message`, `input_content` and `output_content` at their defaults. Rows already stored keep their values until the 90-day TTL removes them or a follow-up migration drops the columns. Nothing reads these columns, so Explore and other reports do not change.
