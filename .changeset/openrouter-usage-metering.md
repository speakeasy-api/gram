---
"server": patch
---

The server meters every OpenRouter generation billed to a platform key (completions, embeddings and Decisions) into a per-organization usage ledger, with a running daily total per key type. A generation recorded twice is counted once. Nothing reads the ledger yet: it accumulates alongside OpenRouter's own per-key spend so the two can be compared before limits and invoices move to it.
