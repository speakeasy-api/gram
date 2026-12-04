---
"server": patch
---

Upstream MCP tool listings enforce a 16 MiB per-response and 32 MiB aggregate decompressed response body limit, a 2,000-tool limit, a 1,000-page pagination limit with cursor cycle detection, a 1 MiB per-tool schema limit, and a 16 MiB aggregate schema limit; failed catalog refreshes hold the 1-minute cooldown alongside singleflight deduplication and report a refresh failure on catalog misses during the cooldown. OpenAPI deployments and evaluations enforce caps on documents per deployment (50), paths and operations per document (5,000), schema nesting depth (64), schema inlining cycles (50,000), per-operation and total inlined schema size (4 MiB / 64 MiB), a 30-second evaluation deadline, and panic recovery in extractor goroutines. External MCP OAuth metadata discovery responses are capped at 1 MiB.
