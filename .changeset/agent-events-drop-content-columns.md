---
"server": patch
---

The `agent_events` ClickHouse table drops `text`, `attributes`, `outcome_message`, `input_content` and `output_content`. This also deletes the conversation content those columns still held. Nothing reads them.
