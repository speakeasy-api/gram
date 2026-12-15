---
"server": patch
---

Imported Gemini turns that have no request id, and Platform MCP feedback submissions, now store a per-organization keyed hash instead of a plain SHA-256 of their content, so a stored value can't confirm guessed content. Re-imports and feedback retries still match records stored before this change.
