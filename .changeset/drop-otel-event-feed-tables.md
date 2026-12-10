---
"server": patch
---

Drops the `otel_logs` and `otel_traces` ClickHouse tables and deletes the `gram-otel-v1-log-event-ch-writer` and `gram-otel-v1-span-event-ch-writer` Pub/Sub subscriptions. This deletes the plaintext OTel log bodies, attributes and gen_ai messages they held. Nothing reads or writes these tables any more.
