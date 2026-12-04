---
"server": patch
---

Assistant memory management endpoints require per-assistant authorization within the caller's project: `assistantMemories.list` and `assistantMemories.get` require `assistant:read` on the owning assistant, and `assistantMemories.delete` requires `assistant:write` on the owning assistant. Get and delete requests for a memory with no owning assistant require project-wide `assistant:read` or `assistant:write`. Get and delete requests for a missing memory, or for a memory whose owning assistant the caller is refused, require the same project-wide grant and return `404 Not Found` when the caller holds it, so both cases return the same status, denial headers, body, and access challenge. Nil UUID identifiers return `400 Bad Request`.
