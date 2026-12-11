---
"server": patch
---

OTLP log, trace, and metric ingest endpoints enforce per-export record caps (10,000 items), per-item serialized size caps (3,840 KiB for log records and spans, 448 KiB for metrics), and a 20 MiB ceiling on both decompressed payloads and summed serialized size with parent resource and scope attached. Exports exceeding a cap are refused whole with HTTP 400 (or HTTP 413 for bodies over 20 MiB) before publishing any records.
