---
"server": minor
"dashboard": patch
---

`POST /rpc/hooks.codex` returns 404, and the TypeScript SDK has no `hooks.codex` method. Codex hooks send their events to `POST /rpc/hooks.ingest`, which the generated Speakeasy hooks plugin already uses. `/rpc/hooks.claude` and `/rpc/hooks.cursor` are unchanged.
