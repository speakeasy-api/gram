---
"server": patch
---

Hook and telemetry ingestion (Claude Code, Cursor, Codex, `hooks.ingest`, skill uploads and feedback, OpenTelemetry logs, metrics and traces, and LiteLLM) now checks `org:hooks_ingest` on the project named in `Gram-Project` for every caller, in place of `project:read`. Agents and workloads were already checked this way. Ordinary API keys are not yet evaluated by RBAC, so nothing changes for them until they are; this prepares for hooks keys that hold only `org:hooks_ingest`.
