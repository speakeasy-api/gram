---
"server": patch
---

Prompt injection detection requests to OpenRouter's Decisions API now carry the organization id as `user`, as completion requests already do, so their usage is attributed to the organization when a shared federated key is used.
