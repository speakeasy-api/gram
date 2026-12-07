---
"server": patch
---

The deprecated Claude Code hooks endpoint (`/rpc/hooks.claude`) now answers every request with HTTP 200 and an empty result. It no longer reads the request, checks credentials, records events, or enforces policies. Hooks sent through `/rpc/hooks.ingest` are unaffected.
