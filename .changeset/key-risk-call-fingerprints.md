---
"server": patch
---

Warning acknowledgements and tool call approvals now store a per-organization keyed hash of the call instead of a plain SHA-256 of the prompt, command or tool arguments, so a stored value can't confirm a guessed input. Acknowledgements and approvals recorded before this change keep matching their retries.
