---
"server": patch
---

Stops writing to the `otel_logs` and `otel_traces` ClickHouse tables. The two Pub/Sub consumers that copied normalized OTel logs and spans into them are removed. Nothing reads these tables since the Event Feed was removed. The `agent_events` writers, data export relays and OTLP ingest are unchanged.
